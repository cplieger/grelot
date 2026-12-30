//go:build linux

package main_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// tool is a session of a tool that somebody has written a file for by hand.
func (s *server) tool(session, file string) agent {
	s.t.Helper()
	a := s.on("", "")
	a.env = map[string]string{"MYTOOL_SESSION": session}
	a.file(file)
	return a
}

func (a agent) file(file string) {
	a.t.Helper()
	dir := filepath.Join(a.home, ".config", "grelot", "providers")
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "mytool.json"), []byte(`{"name": "mytool", "detect": {"env": ["MYTOOL_SESSION"]}, "session": {"env": "MYTOOL_SESSION", "stdin": "session"}, `+file+`}`), 0o600)
	}
	if err != nil {
		a.t.Fatal(err)
	}
}

// at has an agent speak to a server at another address.
func (a agent) at(server string) agent {
	a.t.Helper()
	a.settings(map[string]any{"server": server, "token": theKey, "machine": a.machine()})
	return a
}

func (a agent) hook(role string, more ...string) result {
	a.t.Helper()
	return a.run(`{"session": "`+a.env["MYTOOL_SESSION"]+`", "prompt": "go on"}`, append([]string{"hook", "mytool", role}, more...)...).ends(0)
}

const allHooks = `"hooks": {"session_start": {"event": "Start", "outputs": {"context": {"text": "{{.Context}}"}}}, "prompt": {"event": "Prompt", "outputs": {"context": {"text": "{{.Context}}"}}},
	"stop": {"event": "Stop", "outputs": {"block": {"text": "{{.Reason}}"}, "notice": {"text": "{{.Context}}"}}}, "session_end": {"event": "End"}}`

// "A hook file made by hand keeps its `once`": only an answer of the server uses it up.
func TestTool_once(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	for _, event := range []string{"Start", "Prompt", "Stop"} {
		t.Run(event, func(t *testing.T) {
			role := map[string]string{"Start": "session_start", "Prompt": "prompt", "Stop": "stop"}[event]
			a := s.tool("t-"+event, strings.Replace(allHooks, `"event": "`+event+`"`, `"event": "`+event+`", "once": true`, 1))
			a.at("http://127.0.0.1:1").hook(role).says("cannot be reached")
			a.at(a.server).hook(role).says("you have no name here yet")
			a.hook(role).nothing()
		})
	}
}

// "The number of a hook version is looked at before anything is written", and without settings nothing is.
func TestTool_leavesNothing(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	a := s.tool("t-1", allHooks)
	config := filepath.Join(a.home, ".config", "grelot")
	left := func(what string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(config, "state")); err == nil {
			t.Errorf("%s leaves something behind", what)
		}
	}
	for _, version := range []string{"--hooks=100", "--hooks=-1", "--hooks=x", "--hooks=99999999999999999999"} {
		if r := a.hook("prompt", version); r.out != "" {
			t.Errorf("%s prints %q", version, r.out)
		}
		left(version)
	}
	if strings.Contains(s.log.String(), "/api/lifecycle/report") {
		t.Error("a hook with a number that is none has asked the server")
	}
	if err := os.Remove(filepath.Join(config, "config.json")); err != nil {
		t.Fatal(err)
	}
	a.hook("prompt")
	left("a hook without settings")
}

// Each output goes where the file of the tool says, and ends with its code.
func TestTool_outputs(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	gus := s.tool("t-1", `"hooks": {"stop": {"event": "Stop", "outputs": {"block": {"text": "{{.Reason}}", "stream": "stderr", "exit": 2}}}}`).register("gus")
	ann.post("@gus", "for you", "text")
	r := gus.run(`{}`, "hook", "mytool", "stop").ends(2)
	if r.out != "" || !strings.Contains(r.err, "run `grelot inbox` before you stop") {
		t.Errorf("it prints %q and complains %q", r.out, r.err)
	}

	t.Run("a tool that holds no turn lets a wake go at its end", func(t *testing.T) {
		max := s.tool("t-2", `"doors": [{"name": "tray", "transport": "exit"}], "hooks": {"prompt": {"event": "P", "outputs": {"context": {"text": "{{.Context}}"}}}, "stop": {"event": "Stop", "outputs": {}}}`).register("max")
		max.hook("stop")
		w := max.awake()
		max.hook("prompt").says("grelot: @max · nothing new · you can be woken")
		ann.post("@max", "for you", "text")
		if w.out.String() != "" {
			t.Errorf("woken in the turn: %s", w.out)
		}
		max.hook("stop").nothing()
		wake := strings.TrimSpace(w.ends(0, oneWaking))
		max.ok("", "inbox")
		max.run(fmt.Sprintf(`{"session": "t-2", "prompt": %q}`, wake), "hook", "mytool", "prompt").ends(0).says("grelot: @max · nothing new") // it cannot end a turn there
	})
	t.Run("the manual is left out where the tool would cut it, its frame counted", func(t *testing.T) {
		one := s.tool("t-3", allHooks).register("one")
		size := len(strings.TrimSuffix(one.hook("session_start").says("## Commands").out, "\n"))
		for limit, whole := range map[int]bool{size: true, size - 1: false} {
			one.file(strings.Replace(allHooks, `"event": "Start"`, fmt.Sprintf(`"event": "Start", "context_limit": %d`, limit), 1))
			if got := strings.Contains(one.hook("session_start").says("grelot: @one").out, "## Commands"); got != whole {
				t.Errorf("with room for %d bytes of %d the manual is there: %t", limit, size, got)
			}
		}
	})
}

// A watcher that its tool opens again ends by itself, with the words that the file has for that, also when somebody stops it.
func TestTool_hold(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	const door = `"doors": [{"name": "poll", "transport": "exit", "hold": "%s", "idle": "nothing for {{.Session}}\n"}]`
	gus := s.tool("t-1", fmt.Sprintf(door, "1s")).register("gus")
	gus.watch().ends(0, "nothing for t-1")
	gus.file(fmt.Sprintf(door, "10m"))
	w := gus.awake()
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	w.ends(0, "nothing for t-1")
	w = gus.awake()
	ann.post("@gus", "for you", "text")
	w.ends(0, oneWaking)
}

// A hook never fails its tool, and never takes longer than it has, whatever the server does.
func TestTool_badServer(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	hangs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	t.Cleanup(hangs.Close)
	garbage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Wire-Version", "1.0")
		_, _ = io.WriteString(w, `{"hold": "yes", [`)
	}))
	t.Cleanup(garbage.Close)
	gus := s.tool("t-1", strings.ReplaceAll(allHooks, `"event":`, `"budget": "1s", "event":`))
	for name, server := range map[string]string{"never answers": hangs.URL, "answers with garbage": garbage.URL} {
		gus.at(server)
		for _, role := range []string{"session_start", "prompt", "stop", "session_end"} {
			began := time.Now()
			r := gus.hook(role)
			if took := time.Since(began); took > 8*time.Second {
				t.Errorf("a server that %s: %s took %v, and has a second", name, role, took)
			}
			if strings.Contains(r.out, "before you stop") || role == "session_end" && r.out != "" {
				t.Errorf("a server that %s: %s prints %q", name, role, r.out)
			}
		}
	}
	t.Run("a run with nobody at the terminal hears nothing of that", func(t *testing.T) {
		once := s.on("", "s-once").with("CLAUDE_CODE_ENTRYPOINT", "sdk-cli").at("http://127.0.0.1:1")
		once.claude("session_start", "session_start-startup-print").nothing()
		once.claude("prompt", "prompt-typed").nothing()
		once.claude("stop", "stop-first").nothing()
	})
}

// What others can read in the settings is said by a command, and never by a hook: its output is what the agent reads.
func TestSettings_readByOthers(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	if err := os.Chmod(filepath.Join(ann.home, ".config", "grelot", "config.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := ann.run("", "who").ends(0); !strings.Contains(r.err, "everybody on this machine can read it") {
		t.Errorf("who complains %q", r.err)
	}
	if r := ann.claude("prompt", "prompt-typed").says("grelot: @ann"); r.err != "" {
		t.Errorf("the hook complains %q", r.err)
	}
}

// Where a clone lies on its machine is nobody's business: a path goes out as all name it.
func TestPaths_stayAtHome(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var all strings.Builder
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		fmt.Fprintf(&all, "%s %v %s\n", r.URL, r.Header, b)
		mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		httputil.NewSingleHostReverseProxy(to).ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	home := t.TempDir()
	dir := clone(t, filepath.Join(home, "secret-place", "x"), "git@github.com:acme/x.git")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ann := s.on(home, "s-ann").in(dir).at(ts.URL).register("ann", ".")
	ann.ok("text", "post", "./a.go", "a file", "--desc", "no change").says("at /workspace/x/a.go")
	ann.ok("", "show", ".")
	ann.ok("", "follow", "./a.go")
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(all.String(), "/workspace/x/a.go") || strings.Contains(all.String(), "secret-place") {
		t.Errorf("the server was sent\n%s", &all)
	}
}

// Every command that an answer prints is for the same session, and only the line of a watcher as it stands is a wake.
func TestTool_sameSession(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	for i := range 3 {
		ann.post("/workspace/x", fmt.Sprint("number ", i), "text")
	}
	r := ann.ok("", "--provider", "claude-code", "show", "/workspace/x", "--limit=1")
	ann.shell(r.id("Older ones: `(grelot --provider=claude-code show [^`]+)`")).ends(0).says("number 1")

	w := eve.awake("--door", "background")
	ann.post("@eve", "once", "text")
	line := strings.TrimSpace(w.ends(0, oneWaking))
	eve.ok("", "inbox")
	event := "<task-notification>\n<task-id>b1</task-id>\n<summary>Monitor event: \"x\"</summary>\n<event>%s</event>\n</task-notification>"
	if got := eve.claude("prompt", "prompt-monitor-event", "prompt", fmt.Sprintf(event, line)).held(); !strings.Contains(got, "has been read, so this turn ends") {
		t.Errorf("the line of a watcher: %q", got)
	}
	for _, other := range []string{"I got " + line, line + " and more", strings.Replace(line, "[grelot:", "[other:", 1)} {
		eve.claude("prompt", "prompt-monitor-event", "prompt", fmt.Sprintf(event, other)).says("grelot: @eve · nothing new")
	}
}
