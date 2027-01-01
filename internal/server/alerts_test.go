//go:build linux

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/measure/v3"
)

// Every rule reads what the server serves, every condition has a rule or a reason, and no name of a released rule is lost.
func TestAlerts(t *testing.T) {
	const noService = "there is no login service in this version"
	const person, push = "it waits for the person, in what waits for them", "removed: the server sends to no tool's own API in this version"
	const ofItsOwn = "each condition of the level problem has a rule of its own"
	l := newLab(t)
	defer l.end()
	alertrules.CheckPromQL(t, "../../alerts", alertrules.PromQL{
		Build: func(_ testing.TB, look alertrules.ConditionRead) *measure.Registry {
			n := newNumbers(l.Server, "test", look, measure.NewErrorsLogged())
			n.called(httpserver.RequestMetric{Method: "POST", Path: "/api/items", Status: http.StatusInternalServerError}) // a fault makes its series
			return n.all
		},
		Read: l.look, Codes: codes,
		Released: map[string]string{
			"GrelotDown": "", "GrelotSweepStalled": "", "GrelotStoreNearlyFull": "", "GrelotStoreFull": "", "GrelotServerErrors": "",
			"GrelotStoreStartedEmpty": "GrelotStoreLost", "GrelotPushFailing": push, "GrelotPushDoorOff": push, "GrelotProviderInvalid": push,
			"GrelotStoreLost": "", "GrelotStoreFailing": "", "GrelotDiskLow": "", "GrelotBackupFailing": "", "GrelotCertificateFailing": "", "GrelotKeyFileMissing": "", "GrelotKeyFileGone": "", "GrelotNeedsYou": "", "GrelotErrorsLogged": "", "GrelotRestarting": "", "GrelotClockFailing": "", "GrelotSignInsRefused": "",
		},
		QuietErrors: map[string]string{
			"condition.state.began": ofItsOwn, "condition.state.changed": ofItsOwn, "condition.state.stands": ofItsOwn,
		},
		NoRule: map[string]string{
			"settings_unconfirmed": person, "login_service_silent": noService, "login_service_not_asked": noService, condReach: person,
			"host_list_refused": person, "host_setting_refused": person,
			condWords:                    "the night tries again, and store.rewrite.failed says why it could not",
			"store_log_long":             "the disk is slow and nothing is lost: GrelotDiskLow and GrelotStoreFailing come when it matters",
			"backup_old_stay":            "the backups are good, and GrelotDiskLow comes when they fill the disk",
			"tls_leaf_file_unwritten":    "the certificate is in use, and tls_reissue_failed comes when none can be made",
			"tls_candidate_root_invalid": "it is about a certificate that is not in use yet",
		},
	})
}

// The page for monitoring has every condition with its level, every figure and every alarm.
func TestAlerts_page(t *testing.T) {
	raw, err := os.ReadFile("../../docs/monitoring.md")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := os.ReadFile("../../alerts/promql.yaml")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	for _, c := range codes {
		if row := fmt.Sprintf("| `%s` | %s | ", c.Name, c.Level); strings.Count(page, row) != 1 {
			t.Errorf("no row %q", row)
		}
	}
	for _, m := range regexp.MustCompile(`alert: (\w+)`).FindAllStringSubmatch(string(rules), -1) {
		if !strings.Contains(page, "| `"+m[1]+"` | ") {
			t.Errorf("the alarm %s has no row", m[1])
		}
	}
	l := newLab(t)
	defer l.end()
	w := httptest.NewRecorder()
	l.Metrics().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
	served := regexp.MustCompile(`(?m)^# TYPE (grelot_\w+) `).FindAllStringSubmatch(w.Body.String(), -1)
	if len(served) < 15 {
		t.Fatalf("%d figures: %s", len(served), w.Body)
	}
	for _, m := range served {
		if !strings.Contains(page, "`"+m[1]) {
			t.Errorf("the figure %s is not on the page", m[1])
		}
	}
}
