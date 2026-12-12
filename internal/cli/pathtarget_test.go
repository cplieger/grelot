package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// countingServer answers every request 404 and counts them.
func countingServer(t *testing.T) (*testServer, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(envelope("not_found", "no such route")))
	}))
	t.Cleanup(srv.Close)
	return &testServer{URL: srv.URL}, &n
}

// Every command taking a thread or path target refuses a thread id, a
// relative path naming nothing in a clone and, as an argument, an empty
// one, before it sends anything, with the hint its argument calls for. An
// empty flag is no filter, so only an argument is tried empty.
func TestPathTargets_refuseWhatNamesNoPath(t *testing.T) {
	away := t.TempDir()
	if err := os.WriteFile(filepath.Join(away, "notes.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(away)
	const thread, file, post = "to see a thread's path", "run grelot path <local path>", "or post to '@name'"
	keep := []string{"--name", "no change", "--paths", "no change", "--desc", "no change"}
	commands := map[string]struct {
		args       func(target string) []string
		hint       string
		takesEmpty bool
	}{
		"post": {func(p string) []string {
			return append([]string{"post", p, "Question: shape", "--about=none"}, keep...)
		}, post, true},
		"follow":         {func(p string) []string { return []string{"follow", p} }, thread, true},
		"unfollow":       {func(p string) []string { return []string{"unfollow", p} }, thread, true},
		"reserve":        {func(p string) []string { return []string{"reserve", p, "--ttl=1h", "--reason", "x"} }, file, true},
		"work":           {func(p string) []string { return []string{"work", p} }, file, true},
		"work open":      {func(p string) []string { return []string{"work", "open", p, "a title"} }, file, true},
		"take --next":    {func(p string) []string { return []string{"work", "take", "--next", p} }, file, true},
		"history --path": {func(p string) []string { return []string{"history", "--path", p} }, thread, false},
		"who --path":     {func(p string) []string { return []string{"who", "--path", p} }, thread, false},
		"who --holds":    {func(p string) []string { return []string{"who", "--holds", p} }, file, false},
		"reservations":   {func(p string) []string { return []string{"reservations", p} }, file, true},
	}
	for name, c := range commands {
		for target, why := range map[string]string{
			"904":      "904 is an id, not a path",
			"notes.md": "notes.md is relative and names nothing in a clone here",
			"":         "an empty argument names no path",
		} {
			if target == "" && !c.takesEmpty {
				continue
			}
			t.Run(name+" "+target, func(t *testing.T) {
				ts, sent := countingServer(t)
				a := newAgent(t, ts, "s-1", "")
				a.env.Stdin = strings.NewReader("@bee-dev: body")
				code, out, errOut := a.run(c.args(target)...)
				if code != exitUsage || !strings.Contains(errOut, why) || !strings.Contains(errOut, c.hint) {
					t.Errorf("exit %d, stdout %q, stderr %q; want exit %d naming %q and %q", code, out, errOut, exitUsage, why, c.hint)
				}
				if n := sent.Load(); n != 0 {
					t.Errorf("%d requests sent, want none", n)
				}
			})
		}
	}
}
