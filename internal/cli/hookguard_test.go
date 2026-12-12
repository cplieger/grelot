package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// guardFile is alpha with the guard role on a Write tool's file_path.
const guardFile = hookAlphaFile + `  guard:
    event: PreToolUse
    when: {tool_name: [Write]}
    stdin: {agent_id: agent_id, paths: [tool_input.file_path]}
    outputs: {context: {text: "{{.Context}}"}}
`

// reservationsServer keeps reservations as the server does, by the
// Grelot-Session that made them, and answers GET /api/v1/holders with the
// ones another session holds over the paths asked.
type reservationsServer struct {
	mu   sync.Mutex
	held map[string]string
	URL  string
}

func newReservationsServer(t *testing.T) *reservationsServer {
	t.Helper()
	rs := &reservationsServer{held: map[string]string{}}
	srv := newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		who := strings.TrimPrefix(r.Header.Get("Grelot-Session"), "alpha:")
		rs.mu.Lock()
		defer rs.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/reservations":
			var b struct {
				Path string `json:"path"`
			}
			_ = json.NewDecoder(r.Body).Decode(&b)
			rs.held[b.Path] = who
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1,"path":"` + b.Path + `","reason":"refactor","holder":{"id":2,"name":"` + who + `","registered":true},"expires":"2030-01-01T00:00:00Z"}`))
		case "GET /api/v1/holders":
			var rows []string
			for _, p := range r.URL.Query()["path"] {
				for held, by := range rs.held {
					if by != who && (p == held || strings.HasPrefix(p, held+"/")) {
						rows = append(rows, `{"id":1,"path":"`+held+`","reason":"refactor","holder":{"id":2,"name":"`+by+`","registered":true},"expires":"2030-01-01T00:00:00Z"}`)
					}
				}
			}
			_, _ = w.Write([]byte(`{"holders":[` + strings.Join(rows, ",") + `]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(envelope("not_found", "no route")))
		}
	}))
	t.Cleanup(srv.Close)
	rs.URL = srv.URL
	return rs
}

// gitClone makes a clone of github.com/acme/lib with one file in it.
func gitClone(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/lib.git"}} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "retry.go"), []byte("package lib\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Two sessions on one server: the first reserves a file, and the second's
// guard, on a write of that file, names the holder and lets the write go
// ahead; the holder's own write hears nothing (TD-x14).
func TestGuard_twoSessions(t *testing.T) {
	clone := gitClone(t)
	rs := newReservationsServer(t)
	holder := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "ada", ""), "alpha", guardFile)
	holder.wd = clone
	if code, _, errOut := holder.run("reserve", filepath.Join(clone, "retry.go"), "--ttl=1h", "--reason", "refactor"); code != 0 {
		t.Fatalf("reserve: exit %d, stderr %q", code, errOut)
	}
	writer := hooked(t, newAgent(t, &testServer{URL: rs.URL}, "bob", ""), "alpha", guardFile)
	writer.wd = clone
	in, _ := json.Marshal(map[string]any{"session_id": "bob", "tool_name": "Write", "tool_input": map[string]string{"file_path": filepath.Join(clone, "retry.go")}})
	code, out := writer.hook("guard", string(in))
	want := "grelot: @ada holds /workspace/lib/retry.go until 2030-01-01 00:00 UTC (refactor); your write goes ahead. Coordinate with grelot post '@ada' --about=none or reserve it after them."
	if code != 0 || !strings.Contains(out, want) {
		t.Errorf("the second session's guard: exit %d, stdout %q, want %q", code, out, want)
	}
	in, _ = json.Marshal(map[string]any{"session_id": "ada", "tool_name": "Write", "tool_input": map[string]string{"file_path": filepath.Join(clone, "retry.go")}})
	if code, out := holder.hook("guard", string(in)); code != 0 || out != "" {
		t.Errorf("the holder's own guard: exit %d, stdout %q, want nothing", code, out)
	}
}
