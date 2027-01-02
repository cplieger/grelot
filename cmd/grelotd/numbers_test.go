//go:build linux

package main_test

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// faults are the lines of the log that a test without a fault does not have.
var faults = regexp.MustCompile(`"level":"ERROR"|"msg":"[a-z._]+\.failed"`)

// page is what /metrics says.
func (r *running) page() string {
	r.t.Helper()
	resp, err := http.Get(r.ops + "/metrics")
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(page)
}

// numbers are those of the server's own, but for the calls and what grows with the time. The store and the backups have those of
// their libraries.
func (r *running) numbers() map[string]float64 {
	r.t.Helper()
	all := map[string]float64{}
	var err error
	for line := range strings.Lines(r.page()) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		is, ours := strings.CutPrefix(name, "grelot_")
		if !ours || strings.HasPrefix(is, "http_") || strings.HasPrefix(is, "store_") || strings.HasPrefix(is, "backup_") || strings.Contains(is, "_seconds_") || strings.HasSuffix(is, "_seconds") {
			continue
		}
		if all[is], err = strconv.ParseFloat(value, 64); err != nil {
			r.t.Fatal(line)
		}
	}
	return all
}

// Each number rises by what it counts, and no other one does.
func TestNumbers(t *testing.T) {
	t.Parallel()
	r := start(t, "")
	for _, line := range []string{`store_saves_total{file="grelot",result="saved"} [1-9]`, `store_file_bytes{file="accounts"} [1-9]`, `store_max_bytes{file="grelot"} [1-9]`, `store_disk_free_bytes [1-9]`, `backup_enabled 1`, `condition{code="settings_invalid",id="keeping"} 0`, `condition{code="settings_invalid",id="reach"} 0`, `condition{code="settings_invalid",id="factors"} 0`, `condition{code="settings_invalid",id="address"} 0`, `condition{code="settings_invalid",id="stay"} 0`, `backup_deadline_timestamp_seconds [1-9]`} {
		if !regexp.MustCompile(`(?m)^grelot_` + line).MatchString(r.page()) {
			t.Errorf("a new server has no %s", line)
		}
	}
	before := r.numbers()
	for _, name := range []string{`items{kind="message",state="open"}`, `items{kind="work",state="taken"}`, `posts_total{kind="answer"}`, `posts_refused_total{reason="scope"}`, `nudges_total{attempt="repeat",via="hook"}`, "writes_replayed_total", "nudges_unanswered_total", "clock_failures_total", "questions_to_user", "unread_backlog", "identities_online"} {
		if v, there := before[name]; !there || v != 0 {
			t.Errorf("a new server says %v for %s, %t, want 0", v, name, there)
		}
	}
	changed := func(what string, want map[string]float64) {
		t.Helper()
		var got map[string]float64
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			now := r.numbers()
			got = map[string]float64{}
			for name, v := range now {
				if v != before[name] {
					got[name] = v - before[name]
				}
			}
			if maps.Equal(got, want) {
				before = now
				return
			}
		}
		t.Errorf("%s changes\n%v, want\n%v", what, got, want)
		before = r.numbers()
	}

	ann, eve := r.register("ann"), r.register("eve")
	changed("two agents", map[string]float64{`identities{state="dormant"}`: 2})
	watching := eve.watch(t.Context(), wire.Wait{StartedAt: time.Now(), WaitMS: 20_000})
	changed("a watcher", map[string]float64{`identities{state="dormant"}`: -1, `identities{state="live"}`: 1, "identities_online": 1})
	key := header{"Idempotency-Key", `"0123456789abcdef0123456789abcdef"`}
	m := ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{To: wire.Names{"eve"}, Title: "t"}, key).Item.ID
	eve.ends(watching, "")
	changed("a message that wakes", map[string]float64{`items{kind="message",state="open"}`: 1, `posts_total{kind="message"}`: 1, `nudges_total{attempt="first",via="watcher"}`: 1, "unread_backlog": 1})
	if got, err := ann.send(t.Context(), "POST", "/api/items", wire.NewItem{To: wire.Names{"eve"}, Title: "t"}, key); err != nil || got.status != http.StatusCreated {
		t.Fatalf("%d %s, %v", got.status, got.body, err)
	}
	changed("the same sent again", map[string]float64{"writes_replayed_total": 1})
	eve.reads()
	changed("it is read", map[string]float64{"unread_backlog": -1})
	ann.list("at", "/")
	changed("a list", map[string]float64{})
	ann.post(wire.NewItem{Answers: m, Text: "t"})
	changed("an answer", map[string]float64{`items{kind="message",state="open"}`: 1, `posts_total{kind="answer"}`: 1, "unread_backlog": 1})
	ann.refused("no_item", "POST", "/api/items", wire.NewItem{Answers: 99, Text: "t"})
	changed("an answer to nothing", map[string]float64{`posts_refused_total{reason="scope"}`: 1})

	w := ann.post(wire.NewItem{Path: "/workspace/x", Title: "t", Task: true}).Item.ID
	changed("work", map[string]float64{`items{kind="work",state="free"}`: 1, `posts_total{kind="work"}`: 1, "work_unowned": 1})
	ann.post(wire.NewItem{Path: "/workspace/x", Title: "t", Task: true, Needs: wire.Needs{{Item: w}}})
	changed("work that waits", map[string]float64{`items{kind="work",state="waiting"}`: 1, `posts_total{kind="work"}`: 1, "work_unowned": 1})
	ask[wire.Posted](ann, "POST", itemPath(w+1, "/take"), nil)
	changed("it is hers, and waits", map[string]float64{"work_unowned": -1})
	ann.post(wire.NewItem{Path: "/workspace/x", Title: "t", Idea: true})
	changed("an idea", map[string]float64{`items{kind="work",state="idea"}`: 1, `posts_total{kind="work"}`: 1})
	ask[wire.Posted](ann, "POST", itemPath(w, "/take"), nil)
	changed("it is taken", map[string]float64{`items{kind="work",state="free"}`: -1, `items{kind="work",state="taken"}`: 1, "work_unowned": -1})
	ask[wire.Posted](ann, "POST", itemPath(w, "/done"), wire.DoneItem{Result: "t"})
	changed("it is done", map[string]float64{`items{kind="work",state="taken"}`: -1, `items{kind="work",state="done"}`: 1, `items{kind="work",state="waiting"}`: -1, `items{kind="work",state="given"}`: 1})
	d := ann.post(wire.NewItem{Path: "/workspace/x", Title: "t", Text: "t", Document: true}).Item.ID
	changed("a document", map[string]float64{`items{kind="document",state="open"}`: 1, `posts_total{kind="document"}`: 1})
	ask[wire.Posted](ann, "POST", itemPath(d, "/drop"), wire.DropItem{Why: "t"})
	changed("it is dropped", map[string]float64{`items{kind="document",state="open"}`: -1, `items{kind="document",state="dropped"}`: 1})
	q := ann.post(wire.NewItem{Path: "/workspace/x", Title: "t", Ask: wire.Names{"user"}}).Item.ID
	changed("a question to the user", map[string]float64{`items{kind="question",state="open"}`: 1, `posts_total{kind="question"}`: 1, "questions_to_user": 1})
	ask[wire.Posted](ann, "POST", itemPath(q, "/done"), wire.DoneItem{Result: "t"})
	changed("it is closed", map[string]float64{`items{kind="question",state="open"}`: -1, `items{kind="question",state="closed"}`: 1, "questions_to_user": -1})
	for range 40 {
		if got, err := eve.send(t.Context(), "POST", "/api/items", json.RawMessage(`{"path":"/workspace/y","title":"t"}`)); err != nil || got.status == http.StatusTooManyRequests {
			break
		}
	}
	if now := r.numbers(); now[`posts_refused_total{reason="rate_limited"}`] != 1 {
		t.Errorf("one post too many, and it says %v", now[`posts_refused_total{reason="rate_limited"}`])
	}
	if names := slices.Sorted(maps.Keys(r.numbers())); slices.ContainsFunc(names, func(n string) bool { return strings.Contains(n, "ann") || strings.Contains(n, "workspace") }) {
		t.Errorf("a number names an agent or a path: %v", names)
	}
}
