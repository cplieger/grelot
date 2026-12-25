package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/hook"
)

func TestHookFileVersion(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want int
		ok   bool
	}{
		{[]string{"alpha", "prompt"}, 0, true},
		{[]string{"alpha", "prompt", "--hooks=0"}, 0, true},
		{[]string{"alpha", "prompt", "--hooks=12"}, 12, true},
		{[]string{"alpha", "prompt", "--hooks=99"}, 99, true},
		{[]string{"alpha", "prompt", "--hooks=100"}, 0, false},
		{[]string{"alpha"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks="}, 0, false},
		{[]string{"alpha", "prompt", "--hooks=-1"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks=+1"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks=01"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks", "1"}, 0, false},
		{[]string{"alpha", "prompt", "--hook=1"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks=99999999999999999999"}, 0, false},
		{[]string{"alpha", "prompt", "--hooks=1", "x"}, 0, false},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			got, ok := hookFileVersion(tc.args)
			if ok != tc.ok || (ok && got != tc.want) {
				t.Errorf("hookFileVersion(%q) = %d, %t; want %d, %t", tc.args, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// A hook run it cannot read prints the usage line on stderr, asks the
// server nothing and never fails the host.
func TestHook_refusesAnUnreadableHooksFlag(t *testing.T) {
	var asked atomic.Int32
	hs := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	t.Cleanup(hs.Close)
	a := hooked(t, newAgent(t, &testServer{URL: hs.URL}, "s-1", ""))
	a.env.Stdin = strings.NewReader(`{"session_id":"s-1"}`)
	code, out, errOut := a.run("hook", "alpha", "session_start", "--hooks=one")
	const want = "grelot hook: run it as grelot hook <provider> <role> [--hooks=<n>], as the provider's hook file says\n"
	if code != 0 || out != "" || errOut != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and the usage line", code, out, errOut)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

// A hook file older than the one its provider file asks for adds one note
// to the turn line, once per host and hook-file version on this machine;
// the current one adds none.
func TestHookPrompt_notesAnOlderHookFileOnce(t *testing.T) {
	versioned := strings.Replace(hookTurnFile, "hooks:\n", "hooks:\n  version: 2\n", 1)
	a := hooked(t, newAgent(t, meServer(t, `{"total":0}`, false), "s-1", ""), "alpha", versioned)
	turn := func(flags ...string) string {
		t.Helper()
		in, _ := json.Marshal(map[string]string{"session_id": "s-1", "prompt": "go on"})
		a.env.Stdin = strings.NewReader(string(in))
		code, out, errOut := a.run(append([]string{"hook", "alpha", "prompt"}, flags...)...)
		if code != 0 || errOut != "" || !strings.Contains(out, "@toolbelt-dev") {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the turn line", code, out, errOut)
		}
		return out
	}
	note := func(have int) string {
		return fmt.Sprintf("grelot: the alpha hook file on this machine is version %d and its provider file asks for version 2; ask the user to update the hook file as the provider's setup page shows (docs/hosts/alpha.md in the grelot repository for a provider grelot ships)\n", have)
	}
	for _, step := range []struct {
		name  string
		flags []string
		note  string
	}{
		{"a hook file with no version", nil, note(0)},
		{"the same hook file again", nil, ""},
		{"a hook file of version 1", []string{"--hooks=1"}, note(1)},
		{"version 1 again", []string{"--hooks=1"}, ""},
		{"the current hook file", []string{"--hooks=2"}, ""},
		{"a newer hook file", []string{"--hooks=3"}, ""},
	} {
		out := turn(step.flags...)
		if got := strings.Contains(out, "hook file on this machine"); got != (step.note != "") || !strings.HasPrefix(out, step.note) {
			t.Errorf("%s: stdout %q, want it to start with the note %q", step.name, out, step.note)
		}
	}
	seen := hook.ReadMarks(a.env.ConfigDir, time.Now)
	for v := range 5 {
		if got := seen.Has(markHookFile, hookFileKey("alpha", v)); got != (v != 4) {
			t.Errorf("hook file version %d marked %t, want only the versions that ran, current and newer included", v, got)
		}
	}
}
