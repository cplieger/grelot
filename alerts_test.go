//go:build !windows

package main

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// shippedAlerts holds every alert name alerts/promql.yaml has carried: ""
// for one still in the file, else the alert now covering its condition or
// "removed: <why>". Deleting or renaming a rule fails the test until its
// entry here records the decision.
var shippedAlerts = map[string]string{
	"GrelotDown":              "",
	"GrelotSweepStalled":      "",
	"GrelotStoreStartedEmpty": "",
	"GrelotStoreNearlyFull":   "",
	"GrelotStoreFull":         "",
	"GrelotServerErrors":      "",
	"GrelotPushFailing":       "",
	"GrelotPushDoorOff":       "",
	"GrelotProviderInvalid":   "",
}

type ruleFile struct {
	Groups []struct {
		Name  string `yaml:"name"`
		Rules []struct {
			Alert string `yaml:"alert"`
			Expr  string `yaml:"expr"`
		} `yaml:"rules"`
	} `yaml:"groups"`
}

func TestAlerts_aShippedAlertLeavesOnlyByARecordedDecision(t *testing.T) {
	rules := readRules(t)
	for alert := range rules {
		if _, ok := shippedAlerts[alert]; !ok {
			t.Errorf("%s is not in shippedAlerts", alert)
		}
	}
	for alert, now := range shippedAlerts {
		_, inFile := rules[alert]
		switch {
		case now == "" && !inFile:
			t.Errorf("%s left alerts/promql.yaml; record its successor or its removal in shippedAlerts", alert)
		case now != "" && inFile:
			t.Errorf("%s is in the file but recorded as %q", alert, now)
		case now != "" && !strings.HasPrefix(now, "removed: "):
			if _, ok := rules[now]; !ok {
				t.Errorf("%s's successor %s is not in the file", alert, now)
			}
		}
	}
}

// readRules returns alerts/promql.yaml's expressions by alert name.
func readRules(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile("alerts/promql.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var f ruleFile
	if err := yaml.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, g := range f.Groups {
		for _, r := range g.Rules {
			if _, dup := out[r.Alert]; dup {
				t.Errorf("alert %s twice", r.Alert)
			}
			out[r.Alert] = r.Expr
		}
	}
	if len(out) == 0 {
		t.Fatal("no rules in alerts/promql.yaml")
	}
	return out
}
