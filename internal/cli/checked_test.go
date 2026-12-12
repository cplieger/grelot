package cli

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// Each write a second send could repeat goes out once: when its send goes
// unanswered, the command says it may have run, names the command that
// reads its result, and sends nothing more.
func TestCheckedCommands_noAnswerSaysTheOutcomeIsUnknown(t *testing.T) {
	for _, c := range []struct {
		name  string
		check string
		args  []string
	}{
		{name: "post", check: "grelot history", args: []string{"post", "@bob", "hello", "--about=none", "--name", "no change", "--paths", "no change", "--desc", "no change"}},
		{name: "reserve", check: "grelot reservations", args: []string{"reserve", "/workspace/a", "--ttl=30m", "--reason", "editing"}},
		{name: "renew", check: "grelot reservations", args: []string{"renew", "5", "--ttl=30m"}},
		{name: "release", check: "grelot reservations", args: []string{"release", "5"}},
		{name: "take next", check: "grelot work --mine", args: []string{"work", "take", "--next", "/workspace/lib"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var sends atomic.Int64
			url := unreachableAfterHeaders(t, &sends)
			a := newAgent(t, &testServer{URL: url}, "s-1", "")
			a.env.Stdin = strings.NewReader("the body")
			code, _, errOut := a.run(c.args...)
			if code != exitFailed {
				t.Errorf("exit %d, want %d", code, exitFailed)
			}
			want := "grelot: the server did not answer, so the outcome is unknown: check " + c.check + " before you try again"
			if !strings.Contains(errOut, want) {
				t.Errorf("stderr %q, want %q", errOut, want)
			}
			if n := sends.Load(); n != 1 {
				t.Errorf("the server read %d sends, want 1", n)
			}
		})
	}
}

// unreachableAfterHeaders is a server that reads every request, counting
// it in sends, and closes its connection unanswered.
func unreachableAfterHeaders(t *testing.T, sends *atomic.Int64) string {
	t.Helper()
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
