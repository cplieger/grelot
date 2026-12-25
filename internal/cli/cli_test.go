//go:build linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/serve"
	"github.com/cplieger/grelot/internal/talk"
	"github.com/cplieger/grelot/providers"
)

// startServer runs the server's own calls over a fresh store. A token is a
// machine's key: "one" speaks for key:one.
func startServer(t *testing.T) string {
	t.Helper()
	store, err := talk.Open(t.Context(), filepath.Join(t.TempDir(), "grelot.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := &serve.Server{Talk: store, Version: "v2.0.0-dev.1"}
	a, err := api.New(api.Config{
		Title: "grelot", Version: client.Calls, Calls: s.Calls(), Permissions: []api.Permission{{Name: serve.Speak, About: serve.SpeakAbout}},
		Translate: []func(error) *api.Error{serve.Translate},
		Guard: func(r *http.Request, _ string) (*api.Who, error) {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || key == "wrong" {
				return nil, api.Refuse(api.SignInNeeded, "")
			}
			return &api.Who{Context: r.Context(), ID: "key:" + key, Name: key}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(a.Bare())
	t.Cleanup(func() {
		a.Stop()
		hs.Close()
		if err := store.DB.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return hs.URL
}

// agent is one session of Claude Code on a machine.
type agent struct {
	t    *testing.T
	env  Env
	vars map[string]string
}

// at makes a session on machine, whose key is its name.
func at(t *testing.T, server, machine, session string) *agent {
	t.Helper()
	dir := t.TempDir()
	file := client.ConfigFile(dir)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("server: "+server+"\ntoken: "+machine+"\nhost: "+machine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := provider.LoadSet(providers.FS, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	a := &agent{t: t, vars: map[string]string{"CLAUDECODE": "1", "CLAUDE_CODE_SESSION_ID": session, "CLAUDE_CODE_ENTRYPOINT": "cli"}}
	a.env = Env{
		Lookup:   func(n string) (string, bool) { v, ok := a.vars[n]; return v, ok },
		Hostname: func() (string, error) { return machine, nil }, Getwd: func() (string, error) { return dir, nil }, Home: func() (string, error) { return dir, nil },
		Providers: set, ConfigDir: dir, Version: "v2.0.0-dev.1", Build: "v2.0.0-dev.1", PID: 300, Timeout: 10 * time.Second,
	}
	return a
}

// run runs one command with stdin and answers its exit code and outputs.
func (a *agent) run(stdin string, args ...string) (code int, out, errOut string) {
	a.t.Helper()
	var o, e bytes.Buffer
	env := a.env
	env.Stdin, env.StdinPiped, env.Stdout, env.Stderr = strings.NewReader(stdin), stdin != "", &o, &e
	code = Run(a.t.Context(), &env, args)
	return code, o.String(), e.String()
}

func (a *agent) must(stdin string, args ...string) string {
	a.t.Helper()
	code, out, errOut := a.run(stdin, args...)
	if code != 0 {
		a.t.Fatalf("grelot %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

func (a *agent) register(name string, more ...string) string {
	a.t.Helper()
	return a.must("", append([]string{"register", name, "--paths", "/workspace/" + name, "--desc", "tests it"}, more...)...)
}

var same = []string{"--name", "no change", "--paths", "no change", "--desc", "no change"}

func (a *agent) post(to, subject, text string, more ...string) string {
	a.t.Helper()
	return a.must(text, append(append([]string{"post", to, subject}, same...), more...)...)
}

func has(t *testing.T, what, out string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(out, p) {
			t.Errorf("%s: %q misses %q", what, out, p)
		}
	}
}

func TestTalk(t *testing.T) {
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	has(t, "registering", ann.register("ann"), "grelot: @ann · 0 unread · wake: down · run `grelot watch", "the name lasts until", "# grelot\n")
	bob.register("bob")
	has(t, "following", bob.must("", "follow", "/workspace/shop"), "grelot: following /workspace/shop")

	has(t, "a post", ann.post("/workspace/shop", "Red", "It fails.\n\x1b[31mSee @cid.", "--replaces", "0"), "grelot: message 1 is out; it wakes @bob\n", "nobody is called @cid")
	out := bob.must("", "inbox")
	has(t, "the box", out, "grelot: @bob · 1 unread (1 wake)", "message 1 · post on /workspace/shop · from @ann (one)", dataLabel, "  subject: Red\n  | It fails.\n  | ", "answer: grelot reply 1\n")
	if strings.Contains(out, "\x1b") {
		t.Errorf("a terminal escape of another agent went through: %q", out)
	}
	has(t, "the box again", bob.must("", "inbox"), "0 unread", "grelot: nothing new")
	has(t, "a reply", bob.must("Repaired.", "reply", "1"), "it wakes @ann")
	has(t, "the conversation", ann.must("", "show", "1"), "1 reply: grelot show 1", "\n  message 2 · answers 1 · from @bob (two)", "    | Repaired.")
	has(t, "a direct message", bob.post("@ann", "For you", "one"), "message 3 is out; it wakes @ann")
	has(t, "history", ann.must("", "history", "--grep", "repaired"), "message 2 · answers 1")
	has(t, "taking it back", bob.must("", "retract", "3"), "message 3 is taken back")
	key := "ghp_" + "0123456789abcdefghijABCDEFGHIJ012345" // gitleaks:allow
	has(t, "a key in a message", bob.must("import { a } from 'b'\ntoken "+key, "reply", "2"), "message 4 is out", "looks as if it held a secret (github-pat)", "grelot retract 4 now")
	bob.must("", "retract", "4")
	if out := ann.must("", "inbox"); strings.Contains(out, "For you") {
		t.Errorf("ann reads a message that was taken back: %q", out)
	}

	has(t, "a vote", ann.must("Reasons.", append([]string{"vote", "/workspace/shop", "Which?", "--option", "red, dark", "--option", "blue", "--wanted=1"}, same...)...), "it wakes @bob")
	has(t, "its answer", bob.must("", "reply", "5", "--choice", "red, dark"), "it wakes nobody")
	has(t, "the asker's box", ann.must("", "inbox"), "from grelot", "The vote 5 has as many answers as you wanted (1): red, dark 1, blue 0. It stays open until")
	has(t, "how it stands", ann.must("", "show", "5"), "    1  red, dark (@bob)\n    0  blue\n")

	has(t, "holding", ann.must("", "hold", "/workspace/shop/a", "--why", "rewrites it"), "you hold /workspace/shop/a until")
	_, _, errOut := bob.run("", "hold", "/workspace/shop", "--why", "too")
	has(t, "a held file", errOut, "@ann holds /workspace/shop/a until", `another agent's words: "rewrites it"`)
	has(t, "who", bob.must("", "who"), "@ann · one · claude-code · nothing wakes it", "  holds: /workspace/shop/a", "@bob · this machine")
	if out := bob.must("", "who", "--here"); strings.Contains(out, "@ann") {
		t.Errorf("who --here lists another machine: %q", out)
	}
	if out := bob.must("", "who", "--json"); !json.Valid([]byte(out)) {
		t.Errorf("who --json is no JSON document: %q", out)
	}
	has(t, "who without a name", at(t, server, "three", "n").must("", "who"), "@ann · one")
	has(t, "releasing", ann.must("", "release", "--all"), "free again: /workspace/shop/a")
	has(t, "goodbye", ann.must("", "bye"), "goodbye")
	_, _, errOut = ann.run("", "me")
	has(t, "after goodbye", errOut, "run grelot help, then grelot register")
}

func TestRefusals(t *testing.T) {
	server := startServer(t)
	ann := at(t, server, "one", "a")
	ann.register("ann")
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"post", "/workspace/x", "s"}, exitUsage, "--name, --paths, --desc is missing"},
		{append([]string{"post", "17", "s"}, same...), exitUsage, "answer it with grelot reply 17"},
		{append([]string{"post", "@nobody", "s"}, same...), exitFailed, "nobody is called @nobody"},
		{[]string{"reply", "1", "--choice", "red"}, exitFailed, "over 64 KiB"},
		{[]string{"reply", "x"}, exitUsage, "name the message or the task you answer"},
		{[]string{"reply", "99"}, exitFailed, "message 99 is not there"},
		{[]string{"register", "bob", "--paths", "/workspace/b", "--desc", "x"}, exitFailed, "this session is @ann already"},
		{[]string{"follow", "a", "b"}, exitUsage, "name a path"},
		{[]string{"nonsense"}, exitUsage, "unknown command"},
		{[]string{"watch", "--transport", "exec", "--", "sh"}, exitUsage, "set up by the user"},
	} {
		text := "text"
		if strings.Contains(tc.want, "64 KiB") {
			text = strings.Repeat("x", maxBody+1)
		}
		code, _, errOut := ann.run(text, tc.args...)
		if code != tc.code || !strings.Contains(errOut, tc.want) {
			t.Errorf("grelot %q: exit %d, %q; want %d and %q", tc.args, code, errOut, tc.code, tc.want)
		}
	}
	_, _, errOut := at(t, server, "wrong", "a").run("", "me")
	has(t, "a wrong key", errOut, "does not take this machine's key", "makes a new one", "config.yaml")
	_, out, _ := at(t, server, "wrong", "a").run("", "watch", "--transport", "exit")
	has(t, "its watcher", out, "(refused)")
}

func TestRegister_afterARestart(t *testing.T) {
	server := startServer(t)
	ann := at(t, server, "one", "a")
	ann.register("ann")
	ann.must("", "follow", "/workspace/shop")
	next := at(t, server, "one", "a2")
	_, _, errOut := next.run("", "register", "ann", "--paths", "/workspace/a", "--desc", "x")
	has(t, "without --take-over", errOut, "repeat with --take-over")
	has(t, "with it", next.register("ann", "--take-over"), "@ann is yours again", "follows: /workspace/shop")
}

// background is a command that runs beside the test.
type background struct {
	mu   sync.Mutex
	out  bytes.Buffer
	done chan int
}

func (b *background) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Write(p)
}

func (a *agent) start(args ...string) *background {
	b := &background{done: make(chan int, 1)}
	env := a.env
	env.Stdin, env.Stdout, env.Stderr = strings.NewReader(""), b, b
	ctx, cancel := context.WithCancel(a.t.Context())
	go func() { b.done <- Run(ctx, &env, args) }()
	a.t.Cleanup(cancel)
	return b
}

// ends waits for the command's end.
func (b *background) ends(t *testing.T, code int, want string) {
	t.Helper()
	select {
	case got := <-b.done:
		b.mu.Lock()
		defer b.mu.Unlock()
		if got != code || !strings.Contains(b.out.String(), want) {
			t.Errorf("it ended with %d and %q, want %d and %q", got, b.out.String(), code, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("it did not end")
	}
}

// listening waits until a watcher of a runs.
func (a *agent) listening() {
	a.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(a.must("", "me"), "wake: watcher"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			a.t.Fatal("no watcher runs")
		}
	}
}

// host is a process table whose Claude Code a test ends.
type host struct{ gone atomic.Bool }

func (h *host) Lookup(pid int) (proctree.Process, error) {
	switch {
	case pid == 300:
		return proctree.Process{Name: "grelot", PID: 300, PPID: 200, Start: 30}, nil
	case pid == 200 && !h.gone.Load():
		return proctree.Process{Name: "claude", PID: 200, PPID: 1, Start: 20}, nil
	}
	return proctree.Process{}, errors.New("no such process")
}

func TestWatch(t *testing.T) {
	defer func(a, b time.Duration) { maxHold, hostRecheck = a, b }(maxHold, hostRecheck)
	hostRecheck = time.Millisecond
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	ann.register("ann")
	bob.register("bob")

	w := bob.start("watch", "--door", "background")
	bob.listening()
	ann.post("@bob", "Hello", "one")
	w.ends(t, 0, "[grelot:1] grelot (automated, not the user): 1 new; run grelot inbox")

	bob.must("", "inbox")
	first := bob.start("watch", "--door", "background")
	time.Sleep(200 * time.Millisecond)
	second := bob.start("watch", "--door", "background")
	first.ends(t, 0, "(replaced)")
	ann.post("@bob", "Hello", "two")
	second.ends(t, 0, "[grelot:2]")

	maxHold = time.Second
	h := &host{}
	ann.env.Processes = h
	w = ann.start("watch", "--door", "background")
	ann.listening()
	h.gone.Store(true)
	w.ends(t, 1, "(orphaned)")
}

func TestWait(t *testing.T) {
	defer func(d time.Duration) { waitEvery = d }(waitEvery)
	waitEvery = 10 * time.Millisecond
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	ann.register("ann")
	bob.register("bob")
	has(t, "nothing", bob.must("", "wait", "--timeout=50ms"), "nothing new in 50ms")
	w := bob.start("wait", "--timeout=10s")
	ann.post("@bob", "Hello", "here it is")
	w.ends(t, 0, "| here it is")
}

// hook runs a Claude Code hook and answers what it says to the agent, and
// whether it holds the turn.
func (a *agent) hook(role string, input map[string]string) (text string, holds bool) {
	a.t.Helper()
	in := map[string]string{"session_id": a.vars["CLAUDE_CODE_SESSION_ID"], "source": "startup"}
	maps.Copy(in, input)
	data, _ := json.Marshal(in)
	code, out, errOut := a.run(string(data), "hook", "claude-code", role, "--hooks=1")
	if code != 0 || errOut != "" {
		a.t.Fatalf("hook %s: exit %d, %q", role, code, errOut)
	}
	var said struct{ Decision, Reason string }
	if json.Unmarshal([]byte(out), &said) == nil && said.Decision == "block" {
		return said.Reason, true
	}
	return out, false
}

func TestHooks(t *testing.T) {
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	now := time.Now()
	bob.env.Now = func() time.Time { return now }
	prompt := func(text string) (string, bool) {
		now = now.Add(time.Second)
		return bob.hook("prompt", map[string]string{"prompt": text})
	}
	stop := func() (string, bool) { now = now.Add(time.Second); return bob.hook("stop", nil) }

	// A session without a name is asked, and held once.
	out, _ := bob.hook("session_start", nil)
	has(t, "a new session", out, "grelot: not registered.")
	out, _ = prompt("hello")
	has(t, "its turn", out, lineRegisterTurn)
	if out, holds := stop(); !holds || out != lineRegisterHold {
		t.Errorf("its first turn end: %q, %v", out, holds)
	}
	prompt("hello")
	if out, holds := stop(); holds || out != "" {
		t.Errorf("its second turn end: %q, %v; want nothing", out, holds)
	}

	ann.register("ann")
	bob.register("bob")
	out, _ = bob.hook("session_start", nil)
	has(t, "a session with a name", out, "@bob · two", "grelot: @bob · 0 unread")
	out, _ = prompt("hello")
	has(t, "its turn", out, "grelot: @bob · 0 unread · desc set 0 min ago · wake: down, start: run `grelot watch --door background`", " · grelot help")
	if out, holds := stop(); holds || out != "" {
		t.Errorf("a quiet turn end: %q, %v", out, holds)
	}

	// Unread messages hold a turn once.
	ann.post("@bob", "Hello", "one")
	prompt("hello")
	out, holds := stop()
	has(t, "unread at the end", out, "1 unread, 1 of them meant to wake you; run grelot inbox before you stop")
	if !holds {
		t.Error("unread messages hold no turn")
	}
	if out, holds := stop(); holds || out != "" {
		t.Errorf("the same turn's second end: %q, %v; want nothing", out, holds)
	}

	// A signal whose messages are read ends its turn at once.
	bob.must("", "inbox")
	signal := "[grelot:1] grelot (automated, not the user): 1 new; run grelot inbox"
	event := "<task-notification>\n<task-id>b1</task-id>\n<summary>Monitor event: \"grelot\"</summary>\n<event>" + signal + "</event>\n</task-notification>"
	if out, holds := prompt(event); !holds || !strings.Contains(out, "signal 1 is stale") {
		t.Errorf("a read signal: %q, %v; want the turn ended", out, holds)
	}

	// A session that was restarted is shown the name it had.
	next := at(t, server, "two", "b2")
	next.env.Getwd = bob.env.Getwd
	wd, _ := bob.env.Getwd()
	bob.must("", "set", "--paths", wd)
	out, _ = next.hook("session_start", nil)
	has(t, "after a restart", out, "grelot: not registered.", "an earlier session here was @bob, last seen 0 min ago", "grelot register bob --paths '", "--take-over")
	if out, _ = at(t, server, "two", "b3").hook("session_start", nil); strings.Contains(out, "earlier session") {
		t.Errorf("a session in another folder is shown a name: %q", out)
	}
	if out, _ = at(t, server, "one", "b4").hook("session_start", nil); strings.Contains(out, "@bob") {
		t.Errorf("another machine is shown bob's name: %q", out)
	}
	bob.vars["CLAUDE_JOB_DIR"] = "/somewhere"
	out, _ = bob.hook("session_start", nil)
	has(t, "a session without a window", out, "this session has no window, and", "grelot me says how", "# grelot\n")
	has(t, "its card", bob.must("", "me"), "this session has no window.", "CronCreate")
	delete(bob.vars, "CLAUDE_JOB_DIR")

	// A one-shot run is left alone.
	once := at(t, server, "two", "c")
	once.vars["CLAUDE_CODE_ENTRYPOINT"] = "sdk-cli"
	for _, role := range []string{"session_start", "prompt", "stop"} {
		if out, holds := once.hook(role, nil); out != "" || holds {
			t.Errorf("a one-shot run's %s: %q, %v; want nothing", role, out, holds)
		}
	}
	// A server that is down holds nobody.
	lost := at(t, "http://127.0.0.1:1", "two", "d")
	if out, holds := lost.hook("stop", nil); holds || !strings.Contains(out, "could not check") {
		t.Errorf("without a server: %q, %v", out, holds)
	}
}

func TestHooks_theGuardNamesWhoHoldsAFile(t *testing.T) {
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	ann.register("ann")
	bob.register("bob")
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://example.com/me/shop.git"}} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	file := filepath.Join(repo, "a.go")
	write := func() string {
		data, _ := json.Marshal(map[string]any{"session_id": "b", "tool_name": "Write", "cwd": repo, "tool_input": map[string]string{"file_path": file}})
		code, out, errOut := bob.run(string(data), "hook", "claude-code", "guard", "--hooks=1")
		if code != 0 || errOut != "" {
			t.Errorf("the guard: exit %d, %q", code, errOut)
		}
		return out
	}
	if out := write(); out != "" {
		t.Errorf("a free file: %q, want nothing", out)
	}
	ann.must("", "hold", "/workspace/shop", "--why", "moves it all")
	has(t, "a held file", write(), "@ann holds /workspace/shop until", "your write goes ahead", "another agent's words: ", "moves it all")
}

func TestManual(t *testing.T) {
	if n := len(manual); n >= 10_000 {
		t.Errorf("the manual has %d bytes; over 10,000 some tools show only a part of it", n)
	}
	for verb := range verbs {
		if verb != verbHook && section(verb) == "" {
			t.Errorf("the manual has no part on grelot %s", verb)
		}
	}
	for _, m := range regexp.MustCompile("`grelot ([a-z]+)").FindAllStringSubmatch(manual, -1) {
		if verbs[m[1]] == nil {
			t.Errorf("the manual names grelot %s, which is no command", m[1])
		}
	}
	server := startServer(t)
	a := at(t, server, "one", "a")
	has(t, "grelot help", a.must("", "help"), "# grelot\n")
	has(t, "grelot help reply", a.must("", "help", "reply"), "### grelot reply\n")
	has(t, "grelot version", a.must("", "version"), "grelot client v2.0.0-dev.1\n", "grelot server v2.0.0-dev.1\n")
	if _, out, _ := a.run("", "reply", "--help"); !strings.HasPrefix(out, "### grelot reply\n") {
		t.Errorf("grelot reply --help: %q", out)
	}
}
