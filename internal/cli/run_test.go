package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/providers"
)

// processes are the ones that run. The program is number 2 and its host number 1.
type processes map[int]string

func (p processes) Lookup(pid int) (proctree.Process, error) {
	name, runs := p[pid]
	if !runs {
		return proctree.Process{}, os.ErrNotExist
	}
	return proctree.Process{Name: name, PID: pid, PPID: pid - 1}, nil
}

// env is where a command runs: in a shell of a tool, with settings that name this server, and with no key.
func env(t *testing.T, server string) (e *Env, out, errs *bytes.Buffer) {
	t.Helper()
	set, err := provider.LoadSet(providers.FS, fstest.MapFS{"other.json": {Data: []byte(`{"name": "other", "detect": {"env": ["OTHER_ID"]}, "session": {"env": "OTHER_ID"}}`)}})
	if err != nil {
		t.Fatal(err)
	}
	out, errs = &bytes.Buffer{}, &bytes.Buffer{}
	vars := map[string]string{"CLAUDE_CODE_SESSION_ID": "s-1", "CLAUDECODE": "1"}
	e = &Env{
		Stdin: strings.NewReader(""), Stdout: out, Stderr: errs, Now: time.Now, ConfigDir: t.TempDir(), Version: "v1.3.0", PID: 2,
		Lookup:   func(name string) (string, bool) { v, ok := vars[name]; return v, ok },
		Hostname: func() (string, error) { return "box", nil }, Getwd: func() (string, error) { return t.TempDir(), nil },
		Home: func() (string, error) { return t.TempDir(), nil }, InContainer: func() bool { return false },
		Providers: set, Processes: processes{1: "claude", 2: "grelot"},
	}
	e.settings(t, `{"server": "`+server+`"}`)
	return e, out, errs
}

func (e *Env) settings(t *testing.T, text string) {
	t.Helper()
	dir := filepath.Join(e.ConfigDir, "grelot")
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "config.json"), []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

// fake is a server that says this of its version, and answers any other call so.
func fake(t *testing.T, version string, answer http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Wire-Version", wire.Version)
		if r.URL.Path == "/api/version" {
			_, _ = io.WriteString(w, `{"app": "`+version+`", "api": "`+wire.Version+`"}`)
			return
		}
		answer(w, r)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

// "`update --check` works without a key, and prints the notes on old hook files; `version` says when program and server are of
// different builds."
func TestVersions_withoutAKey(t *testing.T) {
	const note = "the hook file of claude-code on this machine is number 1"
	for name, c := range map[string]struct {
		server string
		args   []string
		want   []string
		not    string
	}{
		"check, in step":                      {"v1.3.0", []string{"update", "--check"}, []string{"there is nothing to do", note}, "installs"},
		"check, behind":                       {"v1.4.0", []string{"update", "--check"}, []string{"`grelot update` installs that", note}, "nothing to do"},
		"check, as JSON":                      {"v1.4.0", []string{"update", "--check", "--json"}, []string{`"installed":false`, note}, "is there in the place"},
		"version, in step":                    {"v1.3.0", []string{"version"}, []string{"grelot client v1.3.0\n", note, "grelot server v1.3.0\n"}, "different builds"},
		"version, behind":                     {"v1.4.0", []string{"--version"}, []string{"grelot server v1.4.0\n", "different builds: `grelot update --check`"}, "do not fit"},
		"version, ahead":                      {"v1.2.0", []string{"version"}, []string{"different builds: `grelot update --check`"}, "do not fit"},
		"version, built from the same source": {"dirty", []string{"version"}, []string{"grelot server dirty\n"}, "different builds"},
		"version, dev build":                  {"v1.3.0-dev.4", []string{"version"}, []string{"grelot server v1.3.0-dev.4\n"}, "different builds"},
	} {
		t.Run(name, func(t *testing.T) {
			e, out, errs := env(t, fake(t, c.server, nil))
			if c.server == "dirty" {
				e.Version = c.server
				c.want = c.want[:1]
			}
			r := &run{Env: e}
			r.marks().Set(markHookFile, hookFileKey("claude-code", 1))
			if code := Run(t.Context(), e, c.args); code != 0 || errs.Len() != 0 || strings.Contains(out.String(), c.not) {
				t.Errorf("it ended with %d and\n%s%s", code, out, errs)
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("it says\n%swithout %q", out, w)
				}
			}
		})
	}
}

// "An option that picks another session than the bare command would says so once."
func TestProvider_anotherSession(t *testing.T) {
	const says = "grelot: without --provider=other a command in this shell speaks as another session"
	try := func(settings, option string, want bool) {
		t.Helper()
		e, out, errs := env(t, "")
		server := fake(t, "v1.3.0", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"items": []}`) })
		e.settings(t, `{"server": "`+server+`", "token": "sentinel"`+settings+`}`)
		was := e.Lookup
		e.Lookup = func(name string) (string, bool) {
			if name == "OTHER_ID" && option != "--provider=claude-code" {
				return "o-1", true
			}
			return was(name)
		}
		for i := range 2 {
			errs.Reset()
			if code := Run(t.Context(), e, []string{option, "who"}); code != 0 || strings.Contains(errs.String(), says) != (want && i == 0) {
				t.Errorf("%s with %q, time %d: it ended with %d and\n%s%s", option, settings, i+1, code, out, errs)
			}
		}
	}
	try("", "--provider=other", true)
	try(`, "provider": "other"`, "--provider=other", false)
	try("", "--provider=claude-code", false)
}

// "`grelot help | head` ends without an error": only the inbox catches a closed pipe, and until its last word is out.
func TestRun_closedPipe(t *testing.T) {
	for command, want := range map[string]int{"help": 0, "who": 0, "version": 0, "inbox": 1} {
		e, _, _ := env(t, "http://127.0.0.1:1")
		caught, released := 0, 0
		e.CatchPipe = func() func() { caught++; return func() { released++ } }
		e.Stderr = writer(func(p []byte) (int, error) {
			if released != 0 {
				t.Errorf("%s lets the pipe go before it has said what is wrong", command)
			}
			return len(p), nil
		})
		Run(t.Context(), e, []string{command})
		if caught != want || released != want {
			t.Errorf("%s caught a closed pipe %d times and let it go %d times, want %d", command, caught, released, want)
		}
	}
}

type writer func([]byte) (int, error)

func (w writer) Write(p []byte) (int, error) { return w(p) }

func TestRun_words(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
		says string
	}{
		{[]string{"-h"}, 0, manual},
		{[]string{"who", "--help"}, 0, manual},
		{[]string{"serve"}, 1, "grelot: serve: the server is grelotd, in the image ghcr.io/cplieger/grelot. This is the program of the agents\n"},
		{[]string{"health"}, 1, "grelot: health: the server is grelotd"},
		{[]string{"no-such"}, 2, "there is no command no-such"},
	} {
		e, out, errs := env(t, "http://127.0.0.1:1")
		if code := Run(t.Context(), e, c.args); code != c.code || !strings.Contains(out.String()+errs.String(), c.says) {
			t.Errorf("grelot %q ended with %d and\n%s%s", c.args, code, out, errs)
		}
	}
}

// A wait that is longer than the server holds a call open is made in several.
func TestInbox_longWait(t *testing.T) {
	now := time.Now()
	var asked []string
	e, _, errs := env(t, "")
	e.settings(t, `{"token": "sentinel", "server": "`+fake(t, "v1.3.0", func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("wait_ms"))
		now = now.Add(55 * time.Second)
		_, _ = io.WriteString(w, `{}`)
	})+`"}`)
	e.Now = func() time.Time { return now }
	if code := Run(t.Context(), e, []string{"inbox", "--wait=2m"}); code != 0 || !slices.Equal(asked, []string{"55000", "55000", "10000"}) {
		t.Errorf("it ended with %d after calls of %q ms\n%s", code, asked, errs)
	}
}

// A watcher ends when its host is gone, but not for one look that failed, and never where a program is run for a wake.
func TestWatcher_orphaned(t *testing.T) {
	e, _, _ := env(t, "http://127.0.0.1:1")
	host := processes{1: "claude", 2: "grelot"}
	e.Processes = host
	watcherOf := func(transport provider.Transport) func() bool {
		w := &watcher{run: &run{Env: e}, door: &provider.Door{Transport: transport}}
		return w.orphaned(&provider.Provider{Session: provider.Session{Process: []string{"claude"}}})
	}
	prints, runs := watcherOf(provider.TransportExit), watcherOf(provider.TransportExec)
	if prints() {
		t.Error("its host runs")
	}
	delete(host, 1)
	if !prints() || runs() {
		t.Error("its host is gone: one that prints ends, and one that runs a program goes on")
	}
	looks := 0
	e.Processes = lookup(func(pid int) (proctree.Process, error) {
		if looks++; looks == 3 { // the first two find the host
			return proctree.Process{}, os.ErrPermission
		}
		return processes{1: "claude", 2: "grelot"}.Lookup(pid)
	})
	if watcherOf(provider.TransportExit)() {
		t.Error("one look that failed is no proof")
	}
}

type lookup func(int) (proctree.Process, error)

func (l lookup) Lookup(pid int) (proctree.Process, error) { return l(pid) }

// The program of a door has ten seconds. One that is not there, or takes longer, has not taken the wake.
func TestWatcher_exec(t *testing.T) {
	t.Parallel()
	for name, argv := range map[string][]string{"not there": {"no-such-program"}, "too slow": {"sleep", "60"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			set, err := provider.LoadSet(fstest.MapFS{"slow.json": {Data: []byte(`{"name": "slow", "doors": [{"name": "run", "transport": "exec", "argv": ["` + strings.Join(argv, `", "`) + `"]}]}`)}})
			if err != nil {
				t.Fatal(err)
			}
			p, err := set.Get("slow")
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			w := &watcher{run: newRun(t, "watch"), door: &p.Doors[0]}
			if err := w.exec(context.Background()); err == nil || !strings.Contains(err.Error(), "did not take the wake") || time.Since(began) > 30*time.Second {
				t.Errorf("exec() = %v after %v", err, time.Since(began))
			}
		})
	}
}
