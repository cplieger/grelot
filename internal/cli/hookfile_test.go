package cli

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hookFileNotice is the notice a hook file of version 1 gets from alpha
// needing version 2.
const hookFileNotice = noticeStart + " is version 1 and this client needs version 2; install the hook file again as docs/hosts/alpha.md in the grelot repository says"

// noticeStart opens every hook-file notice; the manual a start prints
// names hook files too.
const noticeStart = "grelot: this host's grelot hook file"

// liveServer answers GET /v1/version with v2.1.0 and every other request
// with a live identity's GET /v1/me body.
func liveServer(t *testing.T) *testServer {
	t.Helper()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/version" {
			_, _ = io.WriteString(w, `{"version":"v2.1.0"}`)
			return
		}
		_, _ = io.WriteString(w, `{"state":"live","identity":{"name":"toolbelt-dev","registered_at":"2026-11-05T09:00:00Z"},"unread":{"total":0}}`)
	}))
	t.Cleanup(hs.Close)
	return &testServer{URL: hs.URL}
}

// needing is file with hooks.version need.
func needing(file, need string) string {
	return strings.Replace(file, "\nhooks:\n", "\nhooks:\n  version: "+need+"\n", 1)
}

// hookWith runs grelot hook alpha <role> with stdin and the extra
// arguments, as a hook line passing --hooks does.
func (a *agent) hookWith(role, stdin string, extra ...string) (code int, stdout, stderr string) {
	a.env.Stdin = strings.NewReader(stdin)
	defer func() { a.env.Stdin = strings.NewReader("") }()
	return a.run(append([]string{"hook", "alpha", role}, extra...)...)
}

const promptIn = `{"session_id":"s-1","prompt":"x"}`

// tree is every file under dirs, by path, with its content.
func tree(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			files[path] = string(data)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// An older hook file gets the notice at the first turn start only, no file
// outside grelot's state changes, and grelot update prints the notice too.
func TestHookFile_anOlderFileGetsTheNoticeOnce(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "2"))
	home := t.TempDir()
	a.vars["HOME"] = home
	state := filepath.Join(a.env.ConfigDir, "grelot", "state") + string(filepath.Separator)
	before := tree(t, a.env.ConfigDir, home)
	code, out, _ := a.hookWith("prompt", promptIn, "--hooks=1")
	if code != 0 || !strings.HasPrefix(out, hookFileNotice+"\ngrelot: @toolbelt-dev · 0 unread") {
		t.Errorf("first turn: exit %d, stdout %q; want the notice before the turn's line", code, out)
	}
	if _, out, _ := a.hookWith("prompt", promptIn, "--hooks=1"); strings.Contains(out, noticeStart) || !strings.HasPrefix(out, "grelot: @toolbelt-dev") {
		t.Errorf("second turn: stdout %q; want the turn's line alone", out)
	}
	after := tree(t, a.env.ConfigDir, home)
	for path, data := range after {
		if before[path] != data && !strings.HasPrefix(path, state) {
			t.Errorf("the turn starts wrote %s, want only files under %s", path, state)
		}
	}
	for path := range before {
		if _, kept := after[path]; !kept && !strings.HasPrefix(path, state) {
			t.Errorf("the turn starts removed %s", path)
		}
	}
	code, out, errOut := a.run("update")
	if code != 0 || !strings.HasSuffix(out, "\n"+hookFileNotice+"\n") {
		t.Errorf("update: exit %d, stdout %q, stderr %q; want the notice last", code, out, errOut)
	}
}

// A hook line with no --hooks is a hook file from before the flag, version
// 0, so it gets the notice.
func TestHookFile_aLineWithoutTheFlagIsVersionZero(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "1"))
	_, out, _ := a.hookWith("prompt", promptIn)
	if want := "grelot: this host's grelot hook file is version 0 and this client needs version 1;"; !strings.HasPrefix(out, want) {
		t.Errorf("stdout %q, want it to start %q", out, want)
	}
}

// A current hook file gets no notice, and replaces the older file's record,
// so grelot update prints none.
func TestHookFile_aCurrentFileGetsNone(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "2"))
	if _, out, _ := a.hookWith("stop", promptIn, "--hooks=1"); strings.Contains(out, noticeStart) {
		t.Errorf("stop: stdout %q, want no notice outside a start", out)
	}
	if _, out, _ := a.hookWith("prompt", promptIn, "--hooks=2"); strings.Contains(out, noticeStart) {
		t.Errorf("prompt: stdout %q, want no notice", out)
	}
	if _, out, _ := a.run("update"); strings.Contains(out, noticeStart) {
		t.Errorf("update: stdout %q, want no notice", out)
	}
}

// A client that needs a newer version than the one it noticed notices
// again.
func TestHookFile_aNewerNeedNoticesAgain(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "2"))
	if _, out, _ := a.hookWith("prompt", promptIn, "--hooks=1"); !strings.HasPrefix(out, hookFileNotice) {
		t.Fatalf("stdout %q, want the notice", out)
	}
	a.env.Providers = providerSet(t, "alpha", needing(hookTurnFile, "3"), "beta", betaFile)
	if _, out, _ := a.hookWith("prompt", promptIn, "--hooks=1"); !strings.Contains(out, "version 1 and this client needs version 3;") {
		t.Errorf("stdout %q, want the notice naming version 3", out)
	}
}

// A host with no turn start gets the notice at session start.
func TestHookFile_aHostWithoutAPromptRoleNoticesAtStart(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookAlphaFile, "2"))
	in := `{"session_id":"s-1"}`
	if _, out, _ := a.hookWith("session_start", in, "--hooks=1"); !strings.HasPrefix(out, hookFileNotice+"\n") {
		t.Errorf("first start: stdout %q, want the notice first", out)
	}
	if _, out, _ := a.hookWith("session_start", in, "--hooks=1"); strings.Contains(out, hookFileNotice) {
		t.Errorf("second start: stdout %q, want no notice", out)
	}
}

// A host with a turn start gets the notice there, never at session start.
func TestHookFile_aHostWithAPromptRoleNoticesAtTurnStartOnly(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "2"))
	if _, out, _ := a.hookWith("session_start", `{"session_id":"s-1"}`, "--hooks=1"); strings.Contains(out, noticeStart) {
		t.Errorf("session start: stdout %q, want no notice", out)
	}
	if _, out, _ := a.hookWith("prompt", promptIn, "--hooks=1"); !strings.HasPrefix(out, hookFileNotice) {
		t.Errorf("turn start: stdout %q, want the notice", out)
	}
}

// A --hooks value that is no version prints the usage line and nothing for
// the host, and fails nothing.
func TestHookFile_aBadFlagFailsOpen(t *testing.T) {
	a := hooked(t, newAgent(t, liveServer(t), "s-1", ""), "alpha", needing(hookTurnFile, "2"))
	for _, v := range []string{"--hooks=-1", "--hooks=one", "--hook=1"} {
		t.Run(v, func(t *testing.T) {
			code, out, errOut := a.hookWith("prompt", promptIn, v)
			if code != 0 || out != "" || !strings.Contains(errOut, "--hooks=<n>") {
				t.Errorf("exit %d, stdout %q, stderr %q; want 0, nothing and the usage line", code, out, errOut)
			}
		})
	}
}
