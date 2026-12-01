//go:build !windows

package main

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The two shipped dashboards: the metrics one a Prometheus-only user can
// import, and the messages one, which reads only grelot's logs in Loki.
const (
	metricsDashboard  = "grafana-dashboard.json"
	messagesDashboard = "grafana-dashboard-messages.json"
)

// dashQuery is one query of a shipped dashboard: a panel's or a variable's.
type dashQuery struct {
	where, group, expr string
}

type dashboard struct {
	panels    map[string]map[string]any
	queries   []dashQuery
	sources   []string
	attention []any
	preload   bool
}

func readDashboard(t *testing.T, file string) dashboard {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Spec struct {
			Elements map[string]struct {
				Spec map[string]any `json:"spec"`
			} `json:"elements"`
			Variables []struct {
				Kind string         `json:"kind"`
				Spec map[string]any `json:"spec"`
			} `json:"variables"`
			Layout  map[string]any `json:"layout"`
			Preload bool           `json:"preload"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	d := dashboard{panels: map[string]map[string]any{}, preload: doc.Spec.Preload}
	for name, el := range doc.Spec.Elements {
		d.panels[name] = el.Spec
		for _, q := range list(dig(el.Spec, "data", "spec", "queries")) {
			query := dig(q, "spec", "query")
			d.queries = append(d.queries, dashQuery{
				where: name + " " + str(el.Spec["title"]),
				group: str(dig(query, "group")),
				expr:  str(dig(query, "spec", "expr")),
			})
		}
	}
	for _, v := range doc.Spec.Variables {
		if v.Kind == "DatasourceVariable" {
			d.sources = append(d.sources, str(v.Spec["pluginId"]))
		}
		if v.Kind == "QueryVariable" {
			d.queries = append(d.queries, dashQuery{
				where: "variable " + str(v.Spec["name"]),
				group: str(dig(v.Spec, "query", "group")),
				expr:  str(dig(v.Spec, "query", "spec", "query")),
			})
		}
	}
	for _, tab := range list(dig(doc.Spec.Layout, "spec", "tabs")) {
		for _, row := range list(dig(tab, "spec", "layout", "spec", "rows")) {
			if str(dig(row, "spec", "title")) == "Needs attention" {
				d.attention = list(dig(row, "spec", "layout", "spec", "items"))
			}
		}
	}
	return d
}

var (
	alertSelector = regexp.MustCompile(`ALERTS\{([^}]*)\}`)
	alertName     = regexp.MustCompile(`alertname="([^"]+)"`)
)

// firingAlerts returns the alert names expr reads, failing when a
// selector is not the firing state of one named alert.
func firingAlerts(t *testing.T, where, expr string) []string {
	t.Helper()
	var out []string
	for _, m := range alertSelector.FindAllStringSubmatch(expr, -1) {
		name := alertName.FindStringSubmatch(m[1])
		if name == nil || !strings.Contains(m[1], `alertstate="firing"`) {
			t.Errorf("%s: %s is not one alert's firing series", where, m[0])
			continue
		}
		out = append(out, name[1])
	}
	return out
}

func TestDashboard_attentionTilesMirrorEveryShippedAlert(t *testing.T) {
	rules := readRules(t)
	want := slices.Sorted(maps.Keys(rules))
	d := readDashboard(t, metricsDashboard)

	var tiles []string
	for _, item := range d.attention {
		name := str(dig(item, "spec", "element", "name"))
		p := d.panels[name]
		queries := list(dig(p, "data", "spec", "queries"))
		if len(queries) != 1 {
			t.Errorf("tile %s has %d queries, want 1", name, len(queries))
			continue
		}
		alerts := firingAlerts(t, name, str(dig(queries[0], "spec", "query", "spec", "expr")))
		if len(alerts) != 1 {
			t.Errorf("tile %s reads alerts %v, want exactly one", name, alerts)
		}
		tiles = append(tiles, alerts...)
	}
	slices.Sort(tiles)
	if !slices.Equal(tiles, want) {
		t.Errorf("attention tiles mirror %v, want one per rule in alerts/promql.yaml: %v", tiles, want)
	}

	for _, q := range d.queries {
		if q.where == "variable attention" {
			got := firingAlerts(t, q.where, q.expr)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("the attention count reads %v, want %v, so the row shows exactly when a tile does", got, want)
			}
			return
		}
	}
	t.Error("no attention variable")
}

// A has-data rule is undecided while its query loads, and an undecided
// group shows its item, so each tile also needs an always-false rule, a
// pinned maxDataPoints and the dashboard's preload (grafana/grafana#134713).
func TestDashboard_attentionTilesStartHidden(t *testing.T) {
	d := readDashboard(t, metricsDashboard)
	if !d.preload {
		t.Error("preload is off, so a tile below the fold never queries and never hides")
	}
	if len(d.attention) == 0 {
		t.Fatal("no Needs attention tiles")
	}
	for _, item := range d.attention {
		name := str(dig(item, "spec", "element", "name"))
		group := dig(item, "spec", "conditionalRendering", "spec")
		var data, never bool
		for _, rule := range list(dig(group, "items")) {
			switch str(dig(rule, "kind")) {
			case "ConditionalRenderingData":
				data = dig(rule, "spec", "value") == true
			case "ConditionalRenderingTimeRangeSize":
				never = str(dig(rule, "spec", "value")) == "0s"
			}
		}
		if str(dig(group, "condition")) != "or" || !data || !never {
			t.Errorf("tile %s: rules %v, want has-data or a 0s time range", name, group)
		}
		if dig(d.panels[name], "data", "spec", "queryOptions", "maxDataPoints") == nil {
			t.Errorf("tile %s pins no maxDataPoints", name)
		}
	}
}

// Each dashboard reads one kind of data source, so a user with Prometheus and
// no Loki imports the metrics one and gets no broken panel.
func TestDashboard_eachReadsOneKindOfDataSource(t *testing.T) {
	for file, want := range map[string]string{metricsDashboard: "prometheus", messagesDashboard: "loki"} {
		t.Run(file, func(t *testing.T) {
			d := readDashboard(t, file)
			if !slices.Equal(d.sources, []string{want}) {
				t.Errorf("data source variables %v, want one %s variable", d.sources, want)
			}
			if len(d.queries) == 0 {
				t.Fatal("no queries")
			}
			for _, q := range d.queries {
				if q.group != want {
					t.Errorf("%s queries %s, want only %s", q.where, q.group, want)
				}
			}
		})
	}
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
