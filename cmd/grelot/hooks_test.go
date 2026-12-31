//go:build linux

package main_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// payload is what a tool has once sent to a hook, with the session of this agent.
func (a agent) payload(tool, name string, more ...string) string {
	a.t.Helper()
	b, err := os.ReadFile("../../providers/testdata/golden/" + tool + "/" + name + ".json")
	if err != nil {
		a.t.Fatal(err)
	}
	var in map[string]any
	if err := json.Unmarshal(b, &in); err != nil {
		a.t.Fatal(err)
	}
	for _, session := range []string{"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "KIRO_SESSION_ID"} {
		if s := a.env[session]; s != "" {
			in["session_id"] = s
		}
	}
	for i := 0; i+1 < len(more); i += 2 {
		in[more[i]] = more[i+1]
	}
	if b, err = json.Marshal(in); err != nil {
		a.t.Fatal(err)
	}
	return string(b)
}

// claude runs a hook of Claude Code as its hook file does.
func (a agent) claude(role, payload string, more ...string) result {
	a.t.Helper()
	return a.run(a.payload("claude-code", payload, more...), "hook", "claude-code", role, "--hooks=2").ends(0)
}

// nothing fails when a hook has said something.
func (r result) nothing() {
	r.t.Helper()
	if r.out != "" || r.err != "" {
		r.t.Errorf("%s says\n%s%s, want nothing", r.what, r.out, r.err)
	}
}

// held is the reason why a hook holds a turn.
func (r result) held() string {
	r.t.Helper()
	var b struct {
		Decision, Reason string
	}
	if err := json.Unmarshal([]byte(r.out), &b); err != nil || b.Decision != "block" || b.Reason == "" {
		r.t.Fatalf("%s says %q, want a turn that is held: %v", r.what, r.out, err)
	}
	return b.Reason
}

const refusedAsk = "If that is refused, blocked or against the user's instructions, do the user's task and tell the user."

func TestHooks_withoutAName(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	ann := s.on("", "s-ann")
	for _, h := range [][2]string{{"session_start", "session_start-startup-tui"}, {"prompt", "prompt-typed"}} {
		ann.claude(h[0], h[1]).says("grelot: you have no name here yet: `grelot register ", refusedAsk)
	}
	if got := ann.claude("stop", "stop-first").held(); !strings.Contains(got, "`grelot register ") || !strings.Contains(got, "holds no other turn for it") {
		t.Errorf("its first turn is held with %q", got)
	}
	ann.claude("stop", "stop-active").nothing()
	ann.claude("stop", "stop-first").nothing()
	ann.claude("session_end", "session_end-other").nothing()

	t.Run("a run with nobody at the terminal is asked nothing", func(t *testing.T) {
		once := s.on("", "s-once").with("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
		once.claude("session_start", "session_start-startup-print").nothing()
		once.claude("prompt", "prompt-typed").nothing()
		once.claude("stop", "stop-first").nothing()
		once.ok("", "register", "once", "--desc", "x")
		ann.register("ann").post("@once", "for you", "text")
		once.claude("stop", "stop-first").nothing()
	})
	t.Run("another tool that reads these lines", func(t *testing.T) {
		s.on("", "s-x").with("CLAUDE_CODE_SESSION_ID", "").claude("prompt", "prompt-typed").nothing()
	})
	t.Run("a server that does not answer", func(t *testing.T) {
		off := s.on("", "s-off")
		off.settings(map[string]any{"server": "http://127.0.0.1:1", "token": theKey})
		off.claude("prompt", "prompt-typed").says("grelot: the server http://127.0.0.1:1 cannot be reached", "Go on without it")
		off.claude("session_end", "session_end-other").nothing()
	})
	t.Run("a line that nobody knows", func(t *testing.T) {
		ann.run("{}", "hook", "no-such-tool", "prompt").ends(0).nothing()
		ann.run("no JSON", "hook", "claude-code", "prompt").ends(0).nothing()
	})
}

// The hook of version 1 before each file write is still in the settings of whoever has added the new lines by hand. It ends well
// and prints nothing, or every write would show an error.
func TestHooks_ofVersion1(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	const write = `{"session_id":"s-ann","hook_event_name":"PreToolUse","tool_name":"Write","tool_input":{"file_path":"/x/a.go"}}`
	guards := func(a agent) {
		t.Helper()
		a.run(write, "hook", "claude-code", "guard", "--hooks=1").ends(0).nothing()
		a.with("CLAUDE_CODE_SESSION_ID", "").run(write, "hook", "codex", "guard").ends(0).nothing()
	}
	ann := s.on("", "s-ann")
	guards(ann)
	guards(ann.register("ann"))
	ann.settings(map[string]any{"server": "http://127.0.0.1:1", "token": theKey})
	guards(ann)
	ann.settings(map[string]any{"host": "of version 1"})
	guards(ann)
	config := filepath.Join(ann.home, ".config", "grelot")
	if err := errors.Join(os.Rename(filepath.Join(config, "config.json"), filepath.Join(config, "config.yaml")), os.MkdirAll(filepath.Join(config, "providers"), 0o700), os.WriteFile(filepath.Join(config, "providers", "claude-code.yaml"), []byte("name: claude-code\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	guards(ann)
}

// "One line for each prompt, a turn held once for unread wakes, the reminder when no watcher
// runs."
func TestHooks(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)

	t.Run("a session begins", func(t *testing.T) {
		for _, payload := range []string{"session_start-startup-tui", "session_start-resume", "session_start-compact"} {
			r := eve.claude("session_start", payload).says("grelot: @eve · nothing new · ", "# grelot\n", "## Commands")
			if n := len(r.out); n > 10_000 {
				t.Errorf("%s: %d bytes, and Claude Code shows 10,000", payload, n)
			}
		}
	})
	t.Run("a turn begins with one line", func(t *testing.T) {
		r := eve.claude("prompt", "prompt-typed").says("grelot: @eve · nothing new · you can be woken") // the end of the turn brings what is new
		if strings.Count(r.out, "\n") != 1 {
			t.Errorf("a turn begins with\n%s", r.out)
		}
	})
	w := eve.awake("--door", "background")
	eve.claude("stop", "stop-first").nothing() // from now on a turn holds a wake back
	t.Run("a turn is held once for what is unread", func(t *testing.T) {
		eve.claude("prompt", "prompt-typed")
		ann.post("@eve", "for you", "text")
		if got := eve.claude("stop", "stop-first").held(); got != "grelot (automated, not the user): 1 new, 1 of them wakes you: run `grelot inbox` before you stop" {
			t.Errorf("held with %q", got)
		}
		eve.ok("", "inbox")
		eve.claude("stop", "stop-first").nothing()
	})
	t.Run("a wake that has nothing left ends its turn", func(t *testing.T) {
		ann.post("@eve", "once", "text")
		line := strings.TrimSpace(w.ends(0, oneWaking))
		event := "<task-notification>\n<task-id>b1</task-id>\n<summary>Monitor event: \"x\"</summary>\n<event>" + line + "</event>\n</task-notification>"
		eve.claude("prompt", "prompt-monitor-event", "prompt", event).says("grelot: @eve · 1 new, 1 wakes you: `grelot inbox`")
		eve.ok("", "inbox")
		if got := eve.claude("prompt", "prompt-monitor-event", "prompt", event).held(); !strings.Contains(got, "has been read, so this turn ends") {
			t.Errorf("it ends with %q", got)
		}
	})
	t.Run("the watcher has stopped", func(t *testing.T) {
		if got := eve.claude("stop", "stop-first").held(); !strings.Contains(got, "no watcher runs") || !strings.Contains(got, "run `grelot watch --door background` with run_in_background") {
			t.Errorf("held with %q", got)
		}
		eve.claude("stop", "stop-active").nothing()
		eve.claude("stop", "stop-first").nothing()
	})
	t.Run("the watcher has stopped, and something is unread", func(t *testing.T) {
		w := eve.awake("--door", "background")
		ann.post("@eve", "first", "text")
		w.ends(0, oneWaking)
		if got := eve.claude("stop", "stop-first").held(); !strings.Contains(got, "run `grelot inbox` before you stop") || !strings.Contains(got, "run `grelot watch --door background` with run_in_background") {
			t.Errorf("held with %q, want both reasons", got)
		}
		eve.ok("", "inbox")
		eve.claude("stop", "stop-first").nothing()
	})
	t.Run("a helper's hooks say nothing", func(t *testing.T) {
		eve.claude("prompt", "prompt-typed", "agent_id", "a1").says("grelot: @eve") // Claude Code's file names no such field here
		ann.claude("subagent_stop", "subagent_stop").nothing()
	})
	t.Run("the session ends, and its watcher with it", func(t *testing.T) {
		w := eve.awake()
		eve.claude("session_end", "session_end-other").nothing()
		w.ends(0, `\[grelot:end\] `+automated+`this watcher stopped: this session has ended`)
		ann.ok("", "who", "@eve").says("no message can wake it since ")
	})
	t.Run("an old hook file is named once", func(t *testing.T) {
		in := eve.payload("claude-code", "prompt-typed")
		eve.run(in, "hook", "claude-code", "prompt", "--hooks=1").ends(0).says("grelot: @eve", "the hook file of claude-code on this machine is number 1, and this program comes with number 2", "docs/hosts/claude-code.md")
		eve.run(in, "hook", "claude-code", "prompt", "--hooks=1").ends(0).silent("hook file")
		eve.ok("", "version").says("grelot client v9.8.7", "the hook file of claude-code", "grelot server v9.8.7")
	})
}

// Codex leaves its session out of the hooks' environment, runs each helper as a session of
// its own, and stops running hooks that were changed.
func TestHooks_codex(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	cox := s.on("", "")
	cox.env = map[string]string{"CODEX_THREAD_ID": "root-1"}
	cox.register("cox")
	hook := func(a agent, role, payload string, more ...string) result {
		t.Helper()
		in := a.payload("codex", payload, append([]string{"session_id", "root-1"}, more...)...)
		return a.with("CODEX_THREAD_ID", "somebody-else").run(in, "hook", "codex", role).ends(0)
	}
	hook(cox, "session_start", "session_start-startup-tui").says("grelot: @cox · nothing new", "`grelot watch --door queue` in a background terminal")
	hook(cox, "prompt", "prompt-typed").says("grelot: @cox")
	cox.ok("", "who").silent("hooks did not run")
	hook(cox, "stop", "stop-first").nothing()

	t.Run("a helper speaks for the agent that started it", func(t *testing.T) {
		scout := cox.with("CODEX_THREAD_ID", "helper-1")
		hook(cox, "prompt", "prompt-subagent", "agent_id", "helper-1").nothing()
		scout.helper("scout").ok("text", "post", "/workspace/x", "found", "--desc", "x").says("grelot: @cox/scout")
		hook(cox, "subagent_stop", "subagent_stop", "agent_id", "helper-1").nothing()
	})
	t.Run("hooks that no longer run", func(t *testing.T) {
		other := cox.with("CODEX_THREAD_ID", "root-2").register("cox-two")
		other.ok("", "who").says("grelot's hooks did not run in this session. Ask the user to re-trust grelot's hooks in /hooks")
	})
}

// Antigravity runs its hook again when a turn that was held comes to its end, and says nothing of that: "it can never hold for
// ever, also in Antigravity, which holds again".
func TestHooks_antigravity(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	gus := s.on("", "")
	var file map[string]any
	b, err := os.ReadFile("../../providers/antigravity.json")
	if err == nil {
		err = json.Unmarshal(b, &file)
	}
	if err != nil {
		t.Fatal(err)
	}
	file["session"].(map[string]any)["env"] = "ANTIGRAVITY_SESSION" // as docs/hosts/antigravity.md says: nobody knows the name yet
	file["detect"] = map[string]any{"env": []string{"ANTIGRAVITY_SESSION"}}
	b, err = json.Marshal(file)
	folder := filepath.Join(gus.home, ".config", "grelot", "providers")
	if err = errors.Join(err, os.MkdirAll(folder, 0o700), os.WriteFile(filepath.Join(folder, "antigravity.json"), b, 0o600)); err != nil {
		t.Fatal(err)
	}
	gus.env = map[string]string{"ANTIGRAVITY_SESSION": "c-1"}
	gus.register("gus")
	stop := func() result {
		t.Helper()
		return gus.run(`{"conversationId": "c-1"}`, "hook", "antigravity", "stop").ends(0)
	}
	stop().nothing()
	for range 2 {
		ann.post("@gus", "for you", "text")
		stop().says(`{"decision":"continue"`, "run `grelot inbox` before you stop")
		stop().nothing()
	}
}

// Kiro runs its hooks at the end of a turn once, polls its watcher, and goes on after a
// rewind in another session.
func TestHooks_kiro(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	kim := s.on("", "")
	kim.env = map[string]string{"KIRO_SESSION_ID": "k-1"}
	kim.register("kim")
	hook := func(role, payload string) result {
		t.Helper()
		return kim.run(kim.payload("kiro-cli", payload), "hook", "kiro-cli", role).ends(0)
	}
	hook("session_start", "session_start").says("grelot: @kim", "## Commands")
	kim.ok("", "who", "@kim").says("start the grelot-watch workflow")
	hook("prompt", "prompt").says("grelot: @kim · nothing new")
	ann.post("@kim", "for you", "text")
	if got := hook("stop", "stop").held(); !strings.Contains(got, "run `grelot inbox` before you stop") {
		t.Errorf("held with %q", got)
	}
	kim.ok("", "inbox").says("# for you")
	hook("stop", "stop").nothing()
	hook("session_end", "session_end-shutdown").nothing()
	kim.ok("", "who", "@kim")
	w := kim.watch("--door", "workflow")
	ann.post("@kim", "again", "text")
	w.ends(0, `\{"outcome":"new-activity","cursor":null,"payload":"`+oneWaking+`"\}`)

	t.Run("a step of a workflow, and a fork", func(t *testing.T) {
		in := func(name string) string {
			b, err := os.ReadFile("../../providers/testdata/golden/kiro-cli/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		record := func(session string) {
			b := in("records/" + session)
			dir := kim.home + "/.kiro/sessions/x/" + session
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir+"/session.json", []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		record("sess_5be813c2-3090-4b45-8c90-9c592f946395")
		record("sess_f126e366-693d-43e1-81f8-7b5090d01b35")
		kim.run(in("session_start-step"), "hook", "kiro-cli", "session_start").ends(0).nothing()
		kim.run(in("prompt-tangent"), "hook", "kiro-cli", "prompt").ends(0).says("this chat is a fork of another one", "`grelot --as=<name> ...`")
		kim.run(in("prompt-tangent"), "hook", "kiro-cli", "prompt").ends(0).nothing()
		kim.run(in("stop-tangent"), "hook", "kiro-cli", "stop").ends(0).nothing()
		if r := kim.run(in("prompt-rewind"), "hook", "kiro-cli", "prompt").ends(0).says("grelot: @kim", "this chat is a rewind of an earlier session"); len(strings.Fields(r.first())) > 30 {
			t.Errorf("the first line of the turn is %q", r.first())
		}
		kim.run(in("prompt-rewind"), "hook", "kiro-cli", "prompt").ends(0).says("grelot: @kim").silent("rewind")
		kim.run(in("prompt-replaced"), "hook", "kiro-cli", "prompt").ends(0).nothing()
	})
}

// A tool gives a hook so much time, whatever the hook has to ask for in it.
func TestHooks_oneDeadline(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	kim := s.on("", "")
	kim.env = map[string]string{"KIRO_SESSION_ID": "k-1"}
	kim.register("kim")
	ann.post("@kim", "for you", "text")

	file, err := os.ReadFile("../../providers/kiro-cli.json")
	if err != nil {
		t.Fatal(err)
	}
	short := strings.Replace(string(file), `"event": "Stop",`, `"event": "Stop", "budget": "3s",`, 1)
	dir := filepath.Join(kim.home, ".config", "grelot", "providers")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kiro-cli.json"), []byte(short), 0o600); err != nil {
		t.Fatal(err)
	}
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	var first atomic.Int64 // when the first call came
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.CompareAndSwap(0, time.Now().UnixNano())
		if r.URL.Path != "/api/events/hold" {
			_, _ = io.Copy(io.Discard, r.Body) // only then its end is noticed
			<-r.Context().Done()
			return
		}
		time.Sleep(2 * time.Second)
		httputil.NewSingleHostReverseProxy(to).ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	kim.settings(map[string]any{"server": slow.URL, "token": theKey, "machine": kim.machine()})
	r := kim.run(kim.payload("kiro-cli", "stop"), "hook", "kiro-cli", "stop").ends(0)
	if took := time.Since(time.Unix(0, first.Load())); took > 4*time.Second {
		t.Errorf("the hook took %v, and has 3 seconds", took)
	}
	if got := r.held(); !strings.Contains(got, "run `grelot inbox` before you stop") {
		t.Errorf("held with %q", got)
	}
}
