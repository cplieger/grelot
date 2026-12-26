//go:build linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/providers"
)

// turnAgent is a registered agent of session s-1 with the turn roles.
func turnAgent(t *testing.T, ts *testServer, file string) *agent {
	t.Helper()
	a, _ := registerAgent(t, ts, "s-1")
	return hooked(t, a, "alpha", file)
}

// firstUnread is the seq of the first unread delivery of session, read
// without acking it.
func firstUnread(t *testing.T, ts *testServer, session string) uint64 {
	t.Helper()
	var page client.Inbox
	ts.call(t, session, true, &client.Request{Method: http.MethodGet, Path: "/v1/inbox"}, &page)
	if len(page.Entries) == 0 {
		t.Fatal("no unread delivery")
	}
	return page.Entries[0].Seq
}

func words(s string) int {
	n := 0
	for f := range strings.FieldsSeq(s) {
		if f != "·" {
			n++
		}
	}
	return n
}

func TestHookPrompt_theLineOfARegisteredSession(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	ts.clock.advance(5 * time.Minute)
	code, out := a.prompt("do the thing")
	want := "grelot: @toolbelt-dev · 0 unread · desc set 5 min ago · grelot help\n"
	if code != 0 || out != want {
		t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
	}
	t.Run("it opens the turn as its own identity", func(t *testing.T) {
		got := ts.last(t, http.MethodGet, "/v1/me")
		if !strings.Contains(got.URL, "turn=start") || strings.Contains(got.URL, "signal=") {
			t.Errorf("URL = %q, want turn=start and no signal", got.URL)
		}
		if got.Header.Get("Grelot-Self") != "1" || got.Header.Get("Grelot-Session") != "alpha:s-1" {
			t.Errorf("headers = %v, want Grelot-Self and the session", got.Header)
		}
	})
	t.Run("it counts unread messages", func(t *testing.T) {
		b, _ := registerAt(t, ts, "s-2", "bee-dev")
		b.postTo("@toolbelt-dev", "a question")
		if _, out := a.prompt("go on"); !strings.HasPrefix(out, "grelot: @toolbelt-dev · 1 unread · ") {
			t.Errorf("stdout %q, want 1 unread", out)
		}
	})
}

func TestHookPrompt_descriptionReminder(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	const reminder = "still true? `grelot set --desc` if not"

	ts.clock.advance(59 * time.Minute)
	if _, out := a.prompt("x"); strings.Contains(out, reminder) {
		t.Errorf("at 59 min: stdout %q, want no reminder", out)
	}
	ts.clock.advance(2 * time.Minute)
	if _, out := a.prompt("x"); out != "grelot: @toolbelt-dev · 0 unread · desc set 1 h ago · "+reminder+" · grelot help\n" {
		t.Errorf("at 61 min: stdout %q, want the reminder", out)
	}
	a.must("renew", "--ttl", "8h")
	ts.clock.advance(59 * time.Minute)
	if _, out := a.prompt("x"); strings.Contains(out, reminder) {
		t.Errorf("59 min after the reminder: stdout %q, want none", out)
	}
	ts.clock.advance(2 * time.Minute)
	if _, out := a.prompt("x"); !strings.Contains(out, reminder) {
		t.Errorf("61 min after the reminder: stdout %q, want it again", out)
	}
	t.Run("a new description resets the age", func(t *testing.T) {
		a.must("set", "--desc", "reviewing the client")
		ts.clock.advance(2 * time.Minute)
		if _, out := a.prompt("x"); out != "grelot: @toolbelt-dev · 0 unread · desc set 2 min ago · grelot help\n" {
			t.Errorf("stdout %q, want the age from the set", out)
		}
	})
	t.Run("a post with a new description resets it too", func(t *testing.T) {
		ts.clock.advance(3 * time.Hour)
		a.mustPost("news", "announce", "News", "--name", "no change", "--paths", "no change", "--desc", "posting news")
		if _, out := a.prompt("x"); !strings.Contains(out, "desc set 0 min ago") {
			t.Errorf("stdout %q, want the age from the post", out)
		}
	})
}

func TestHookPrompt_namesTheStartLineWhenTheWakeIsDown(t *testing.T) {
	ts := newServer(t)
	file := hookTurnFile + "doors:\n  - {name: tray, layer: 2, transport: stdout, start: grelot watch --door tray}\n"
	a := turnAgent(t, ts, file)
	_, out := a.prompt("x")
	want := "grelot: @toolbelt-dev · 0 unread · desc set 0 min ago · wake: down, start: grelot watch --door tray · grelot help\n"
	if out != want {
		t.Errorf("stdout %q, want %q", out, want)
	}
}

// The turn a signal wakes asks for the watcher again when the watcher exited
// with that signal, and not when its host polls it again.
func TestHookPrompt_aWatcherThatExitedWithItsSignalNamesTheStartLine(t *testing.T) {
	const start = " · wake: down, start: run the watcher · "
	for name, tc := range map[string]struct {
		hold  string
		asked bool
	}{
		"an exit door":                {asked: true},
		"an exit door its host polls": {hold: ", hold: 45s, idle: idle"},
	} {
		t.Run(name, func(t *testing.T) {
			ts := newServer(t)
			a := turnAgent(t, ts, hookTurnFile+"doors:\n  - {name: once, layer: 2, transport: exit, start: run the watcher"+tc.hold+"}\n")
			b, _ := registerAt(t, ts, "s-2", "bee-dev")
			w := a.start("watch")
			b.postTo("@toolbelt-dev", "a question")
			if code := w.exit(t); code != 0 || !strings.HasPrefix(w.stdout.String(), "[grelot:") {
				t.Fatalf("watch exited %d with %q, want its signal", code, w.stdout.String())
			}
			_, out := a.prompt("a signal")
			if got := strings.Contains(out, start); got != tc.asked {
				t.Errorf("turn line %q after the signal, want the start line in it: %v", out, tc.asked)
			}
			if got := strings.Contains(statusOf(a.must("inbox")), "wake: down"); got != tc.asked {
				t.Errorf("the inbox says wake: down: %v, want %v", got, tc.asked)
			}
			if !strings.Contains(a.must("me"), "online: yes") {
				t.Error("offline to others while it works on the message")
			}
			if !tc.asked {
				return
			}
			a.start("watch")
			for deadline := time.Now().Add(10 * time.Second); !strings.Contains(a.must("me"), "wake: watcher"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("wake: down while the watcher runs again")
				}
			}
		})
	}
}

func TestHookPrompt_unregisteredAndDormant(t *testing.T) {
	ts := newServer(t)
	t.Run("unregistered", func(t *testing.T) {
		a := hooked(t, newAgent(t, ts, "s-9", ""), "alpha", hookTurnFile)
		in := `{"session_id":"s-9","prompt":"x"}`
		if code, out, _ := a.hook("prompt", in); code != 0 || out != registerPrompt+"\n" {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, registerPrompt)
		}
	})
	t.Run("dormant", func(t *testing.T) {
		a := turnAgent(t, ts, hookTurnFile)
		ts.clock.advance(3 * time.Hour)
		want := "grelot: not registered: @toolbelt-dev is dormant; run `grelot revive --ttl=<d>` (see `grelot help`). If refused, blocked or against the user's instructions, finish the task and tell the user.\n"
		if _, out := a.prompt("x"); out != want {
			t.Errorf("stdout %q, want %q", out, want)
		}
	})
}

// longestStart is the wordiest layer-2 start line a shipped provider
// prints when the watcher is down.
func longestStart(t *testing.T) string {
	t.Helper()
	set, err := provider.LoadSet(providers.FS)
	if err != nil {
		t.Fatal(err)
	}
	var longest string
	for _, name := range set.Names() {
		p, err := set.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		if start := client.FirstStart(p); words(start) > words(longest) {
			longest = start
		}
	}
	if longest == "" {
		t.Fatal("no shipped provider has a layer-2 start line")
	}
	return longest
}

// The turn-start line stays under 30 words in every state.
func TestHookPrompt_underThirtyWords(t *testing.T) {
	ts := newServer(t)
	start := longestStart(t)
	file := hookTurnFile + "doors:\n  - {name: tray, layer: 2, transport: stdout, start: " + strconv.Quote(start) + "}\n"
	a := turnAgent(t, ts, file)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	for range 12 {
		b.postTo("@toolbelt-dev", "x")
	}
	lines := map[string]string{}
	ts.clock.advance(31 * time.Minute)
	_, lines["live, with the thread ask and the start line"] = a.prompt("x")
	ts.clock.advance(59 * time.Minute)
	_, lines["live, with the reminder and the start line"] = a.prompt("x")
	ts.clock.advance(time.Hour)
	_, lines["dormant"] = a.prompt("x")
	u := hooked(t, newAgent(t, ts, "s-9", ""), "alpha", hookTurnFile)
	_, lines["unregistered"], _ = u.hook("prompt", `{"session_id":"s-9"}`)
	down := hooked(t, newAgent(t, &testServer{URL: unreachableURL(t)}, "s-1", ""), "alpha", hookTurnFile)
	_, lines["the server unreachable"], _ = down.hook("prompt", `{"session_id":"s-1"}`)
	old := hooked(t, newAgent(t, ts, "s-9", ""), "alpha", hookTurnFile)
	old.env.Version = "v0.0.1"
	_, lines["a client too old"], _ = old.hook("prompt", `{"session_id":"s-9"}`)
	for state, line := range lines {
		t.Run(strings.ReplaceAll(state, " ", "_"), func(t *testing.T) {
			if line == "" || strings.Count(line, "\n") != 1 || words(line) >= 30 {
				t.Errorf("line %q: %d words, want one line under 30", line, words(line))
			}
		})
	}
	if !strings.Contains(lines["live, with the reminder and the start line"], "still true?") {
		t.Errorf("live line %q lacks the reminder it was meant to measure", lines["live, with the reminder and the start line"])
	}
	for _, state := range []string{"live, with the reminder and the start line", "live, with the thread ask and the start line"} {
		if !strings.Contains(lines[state], "wake: down, start: "+start) {
			t.Errorf("%s: line %q lacks the start line %q it was meant to measure", state, lines[state], start)
		}
	}
	if !strings.Contains(lines["live, with the thread ask and the start line"], segThread) {
		t.Errorf("live line %q lacks the thread ask it was meant to measure", lines["live, with the thread ask and the start line"])
	}
}

// The prompt line asks an identity that follows no thread and has posted
// in none, once per session and only after the registering turn, never in
// a one-shot run.
func TestHookPrompt_asksOnceToFollowOrStartAThread(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	at := func(session, name, file string) *agent {
		b, _ := registerAt(t, ts, session, name)
		return hooked(t, b, "alpha", file)
	}
	follower := at("s-2", "bee-dev", hookTurnFile)
	follower.must("follow", "/workspace/arrapi")
	poster := at("s-3", "cee-dev", hookTurnFile)
	poster.mustPost("x", "/workspace/cee", "Start: cee", "--name", "no change", "--paths", "no change", "--desc", "no change")
	poster.must("unfollow", "/workspace/cee")
	oneShotFile := strings.Replace(hookTurnFile, "hooks:\n", "one_shot: {env: {ALPHA_MODE: [print]}}\nhooks:\n", 1)
	oneShot := at("s-4", "dee-dev", oneShotFile)
	oneShot.vars["ALPHA_MODE"] = "print"
	interactive := at("s-5", "eee-dev", oneShotFile)
	late := at("s-6", "fff-dev", hookTurnFile)
	revived := at("s-7", "ggg-dev", hookTurnFile)

	ts.clock.advance(29 * time.Minute)
	if _, out := a.prompt("x"); strings.Contains(out, segThread) {
		t.Errorf("at 29 min: stdout %q, want no ask yet", out)
	}
	ts.clock.advance(2 * time.Minute)
	if _, out := a.prompt("x"); out != "grelot: @toolbelt-dev · 0 unread · desc set 31 min ago · "+segThread+" · grelot help\n" {
		t.Errorf("at 31 min: stdout %q, want the ask", out)
	}
	if _, out := a.prompt("x"); strings.Contains(out, segThread) {
		t.Errorf("the next turn: stdout %q, want the ask spent", out)
	}
	prompt := func(b *agent, session string) string {
		_, out, _ := b.hook("prompt", `{"session_id":"`+session+`","prompt":"x"}`)
		return out
	}
	for name, who := range map[string]struct {
		a       *agent
		session string
	}{"a follower": {follower, "s-2"}, "a path poster that unfollowed": {poster, "s-3"}, "a one-shot run": {oneShot, "s-4"}} {
		if out := prompt(who.a, who.session); out == "" || strings.Contains(out, segThread) {
			t.Errorf("%s: stdout %q, want the line without the ask", name, out)
		}
	}
	if out := prompt(interactive, "s-5"); !strings.Contains(out, segThread) {
		t.Errorf("the one-shot file's interactive run: stdout %q, want the ask", out)
	}
	t.Run("the description reminder goes first, and the ask the turn after", func(t *testing.T) {
		ts.clock.advance(30 * time.Minute)
		if out := prompt(late, "s-6"); !strings.Contains(out, "still true?") || strings.Contains(out, segThread) {
			t.Errorf("first turn at 61 min: stdout %q, want the description reminder alone", out)
		}
		if out := prompt(late, "s-6"); !strings.Contains(out, segThread) {
			t.Errorf("the next turn: stdout %q, want the ask", out)
		}
	})
	t.Run("a revive's ask waits threadAge again", func(t *testing.T) {
		ts.clock.advance(3 * time.Hour)
		if out := revived.must("revive", "--ttl", "1h"); !strings.Contains(out, lineFollowAThread) {
			t.Fatalf("revive: output %q, want the ask", out)
		}
		for _, turn := range []string{"first", "second"} {
			if out := prompt(revived, "s-7"); out == "" || strings.Contains(out, segThread) {
				t.Errorf("%s turn after the revive: stdout %q, want the line without the ask", turn, out)
			}
		}
		ts.clock.advance(threadAge + time.Minute)
		if out := prompt(revived, "s-7"); !strings.Contains(out, segThread) {
			t.Errorf("threadAge after the revive: stdout %q, want the ask", out)
		}
	})
}

func TestHookPrompt_sendsTheSignalItCarries(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	b.postTo("@toolbelt-dev", "a question")
	seq := firstUnread(t, ts, "alpha:s-1")
	line := signal(int(seq), 1)

	t.Run("an unread signal runs the turn", func(t *testing.T) {
		if code, out := a.prompt(line); code != 0 || !strings.HasPrefix(out, "grelot: @toolbelt-dev · 1 unread") {
			t.Errorf("exit %d, stdout %q; want the turn's line", code, out)
		}
		if got := ts.last(t, http.MethodGet, "/v1/me"); !strings.Contains(got.URL, "turn=start") || !strings.Contains(got.URL, "signal="+strconv.FormatUint(seq, 10)) {
			t.Errorf("URL = %q, want turn=start and signal=%d", got.URL, seq)
		}
	})
	near := map[string]string{
		"text after the line":  line + " please",
		"another count format": strings.Replace(line, ": 1 new", ": 01 new", 1),
		"a typed lookalike":    "[grelot:" + strconv.FormatUint(seq, 10) + "] run grelot inbox",
	}
	for name, p := range near {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			if _, out := a.prompt(p); !strings.HasPrefix(out, "grelot: @toolbelt-dev · 1 unread") {
				t.Errorf("stdout %q, want the turn's line", out)
			}
			if got := ts.last(t, http.MethodGet, "/v1/me"); strings.Contains(got.URL, "signal=") {
				t.Errorf("URL = %q, want no signal for a prompt that is not one", got.URL)
			}
		})
	}
}

// End to end against the server: the signal is blocked from the moment
// read reaches its seq, and runs its turn while that seq is unread.
func TestHookPrompt_staleSignalBlockAgainstTheServer(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	a.must("inbox")
	for i := range 3 {
		b.postTo("@toolbelt-dev", fmt.Sprintf("question %d", i+1))
	}
	var page client.Inbox
	ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodGet, Path: "/v1/inbox"}, &page)
	if len(page.Entries) != 3 {
		t.Fatalf("inbox holds %d entries, want the 3 questions", len(page.Entries))
	}
	sig := page.Entries[1].Seq
	line := signal(int(sig), 1)
	stale := fmt.Sprintf("signal %d is stale", sig)
	ackUpto := func(seq uint64) {
		var left client.Acked
		ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodPost, Path: "/v1/inbox/ack", Body: map[string]uint64{"upto": seq}}, &left)
	}

	ackUpto(page.Entries[0].Seq)
	t.Run("read one below the signal runs the turn", func(t *testing.T) {
		if code, out := a.prompt(line); code != 0 || !strings.HasPrefix(out, "grelot: @toolbelt-dev · 2 unread") {
			t.Errorf("exit %d, stdout %q; want the turn's line", code, out)
		}
	})
	ackUpto(sig)
	t.Run("read at the signal with newer messages unread blocks it", func(t *testing.T) {
		if code, out := a.prompt(line); code != 0 || !strings.Contains(blockReason(t, out), stale) {
			t.Errorf("exit %d, stdout %q; want the block naming %q", code, out, stale)
		}
	})
}

func TestHookPrompt_signalPattern(t *testing.T) {
	ts := newServer(t)
	file := strings.Replace(hookTurnFile, "    event: Prompt\n",
		"    event: Prompt\n    signal: '(?s)^<note>\\n<event>(?P<line>[^<\\n]*)</event>\\n</note>$'\n", 1)
	a := turnAgent(t, ts, file)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	b.postTo("@toolbelt-dev", "a question")
	seq := firstUnread(t, ts, "alpha:s-1")
	line := signal(int(seq), 1)

	a.prompt("<note>\n<event>" + line + "</event>\n</note>")
	if got := ts.last(t, http.MethodGet, "/v1/me"); !strings.Contains(got.URL, "signal="+strconv.FormatUint(seq, 10)) {
		t.Errorf("a match: URL = %q, want signal=%d", got.URL, seq)
	}
	cases := map[string]string{
		"a near-miss wrapper":                "<note>\n<event>" + line + "</event>\n</note>\nmore",
		"the bare line":                      line,
		"captured text not a signal":         "<note>\n<event>[grelot:" + strconv.FormatUint(seq, 10) + "] hello</event>\n</note>",
		"a captured end line, not a message": "<note>\n<event>[grelot:end] grelot (automated, not the user): this watcher stopped (none); run grelot me</event>\n</note>",
	}
	for name, p := range cases {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			a.prompt(p)
			if got := ts.last(t, http.MethodGet, "/v1/me"); strings.Contains(got.URL, "signal=") {
				t.Errorf("URL = %q, want no signal", got.URL)
			}
		})
	}
}

func TestHookPrompt_childrenAndForks(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	a.record("tangent", `{"parent":"s-1","reason":"tangent"}`)
	a.record("r-1", `{"parent":"s-1","reason":"rewind"}`)
	a.record("step", `{}`)

	t.Run("a subagent and a step print nothing and ask nothing", func(t *testing.T) {
		for _, in := range []string{`{"session_id":"s-1","agent_id":"sub"}`, `{"session_id":"step"}`} {
			before := len(ts.requests())
			if code, out, _ := a.hook("prompt", in); code != 0 || out != "" {
				t.Errorf("%s: exit %d, stdout %q; want nothing", in, code, out)
			}
			if n := len(ts.requests()) - before; n != 0 {
				t.Errorf("%s: %d requests, want none", in, n)
			}
		}
	})
	t.Run("a fork's line once, from its first prompt", func(t *testing.T) {
		if _, out, _ := a.hook("prompt", `{"session_id":"tangent"}`); out != "grelot: this chat is a fork of another chat; it shares that chat's identity and posts only as a delegate the parent grants\n" {
			t.Errorf("first: stdout %q, want the fork line", out)
		}
		if _, out, _ := a.hook("prompt", `{"session_id":"tangent"}`); out != "" {
			t.Errorf("second: stdout %q, want nothing", out)
		}
	})
	t.Run("a rewind gets the same-agent note once, then the line", func(t *testing.T) {
		_, out, _ := a.hook("prompt", `{"session_id":"r-1"}`)
		if out != "grelot: this chat is a rewind\ngrelot: @toolbelt-dev · 0 unread · desc set 0 min ago · grelot help\n" {
			t.Errorf("first: stdout %q, want the note, then the line", out)
		}
		if _, out, _ := a.hook("prompt", `{"session_id":"r-1"}`); strings.Contains(out, "rewind") {
			t.Errorf("second: stdout %q, want no note", out)
		}
	})
	t.Run("the session the rewind replaced prints nothing", func(t *testing.T) {
		if code, out := a.prompt("x"); code != 0 || out != "" {
			t.Errorf("exit %d, stdout %q; want nothing", code, out)
		}
	})
}

func TestHookPrompt_once(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, strings.Replace(hookTurnFile, "    event: Prompt\n", "    event: Prompt\n    once: true\n", 1))
	if _, out := a.prompt("x"); out == "" {
		t.Error("first: printed nothing, want the line")
	}
	if _, out := a.prompt("x"); out != "" {
		t.Errorf("second: stdout %q, want nothing", out)
	}
}

// pointAt rewrites a's client config to send to url.
func (a *agent) pointAt(url string) {
	a.t.Helper()
	writeClientConfig(a.t, a.env.ConfigDir, fmt.Sprintf("server: %s\ntoken: test-token\nhost: box\n", url))
}

// A role under once is suppressed only after its first successful print,
// so an outage does not spend it.
func TestHook_onceSpendsOnlyAnAnswer(t *testing.T) {
	const noCheck = "could not check this session's identity (the server cannot be reached)"
	onceFile := strings.NewReplacer(
		"    event: Start\n", "    event: Start\n    once: true\n",
		"    event: Prompt\n", "    event: Prompt\n    once: true\n",
		"    event: Stop\n", "    event: Stop\n    once: true\n",
	).Replace(hookTurnFile)
	for _, role := range []string{"session_start", "prompt", "stop"} {
		t.Run(role, func(t *testing.T) {
			ts := newServer(t)
			a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", onceFile)
			stdin := `{"session_id":"s-1","prompt":"x"}`
			a.pointAt(unreachableURL(t))
			if _, out, _ := a.hook(role, stdin); !strings.Contains(out, noCheck) {
				t.Fatalf("down: stdout %q, want the could-not-check line", out)
			}
			a.pointAt(ts.URL)
			if _, out, _ := a.hook(role, stdin); !strings.Contains(out, "grelot: not registered.") {
				t.Errorf("after the outage: stdout %q, want the register line", out)
			}
			if _, out, _ := a.hook(role, stdin); out != "" {
				t.Errorf("after the answer: stdout %q, want nothing", out)
			}
		})
	}
}

// A prompt the server did not answer prints neither the hourly reminder
// nor the same-agent note, so the next answered prompt still carries
// them. The reminder still fires at most once an hour.
func TestHookPrompt_aFailedCheckSpendsNoMark(t *testing.T) {
	const reminder = "still true? `grelot set --desc` if not"
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	a.record("r-1", `{"parent":"s-1","reason":"rewind"}`)
	ts.clock.advance(61 * time.Minute)
	t.Run("the reminder", func(t *testing.T) {
		a.pointAt(unreachableURL(t))
		if _, out := a.prompt("x"); strings.Contains(out, reminder) || !strings.Contains(out, "could not check") {
			t.Fatalf("down: stdout %q, want only the could-not-check line", out)
		}
		a.pointAt(ts.URL)
		if _, out := a.prompt("x"); !strings.Contains(out, reminder) {
			t.Errorf("up: stdout %q, want the reminder", out)
		}
	})
	t.Run("the note", func(t *testing.T) {
		a.pointAt(unreachableURL(t))
		if _, out, _ := a.hook("prompt", `{"session_id":"r-1"}`); strings.Contains(out, "rewind") || !strings.Contains(out, "could not check") {
			t.Fatalf("down: stdout %q, want only the could-not-check line", out)
		}
		a.pointAt(ts.URL)
		if _, out, _ := a.hook("prompt", `{"session_id":"r-1"}`); !strings.HasPrefix(out, "grelot: this chat is a rewind\n") {
			t.Errorf("up: stdout %q, want the note first", out)
		}
	})
}

func TestHookPrompt_failsOpenAndThe426(t *testing.T) {
	t.Run("unreachable", func(t *testing.T) {
		a := hooked(t, newAgent(t, &testServer{URL: unreachableURL(t)}, "s-1", ""), "alpha", hookTurnFile)
		want := "grelot: could not check this session's identity (the server cannot be reached); nothing is held\n"
		if code, out := a.prompt("x"); code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("an old client", func(t *testing.T) {
		ts := newServer(t)
		a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", hookTurnFile)
		a.env.Version = "v0.0.1"
		if _, out := a.prompt("x"); !strings.HasPrefix(out, "grelot: this grelot server (v1.1.0-dev.4) does not speak client v0.0.1") {
			t.Errorf("stdout %q, want the 426's line as context", out)
		}
	})
}

// stopHook runs the stop hook of session s-1.
func (a *agent) stopHook() (code int, stdout string) {
	code, stdout, _ = a.hook("stop", `{"session_id":"s-1"}`)
	return code, stdout
}

func holdBody(t *testing.T, ts *testServer) map[string]any {
	t.Helper()
	var b map[string]any
	if err := json.Unmarshal([]byte(ts.last(t, http.MethodPost, "/v1/events/hold").Body), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func lifecycleEvents(ts *testServer) []string {
	var out []string
	for _, r := range ts.requests() {
		if r.Method == http.MethodPost && r.URL == "/v1/lifecycle" {
			out = append(out, r.Body)
		}
	}
	return out
}

func TestHookStop_holdsOnceForUnreadMessages(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	a.prompt("x")
	if code, out := a.stopHook(); code != 0 || out != "" {
		t.Errorf("no messages: exit %d, stdout %q; want nothing", code, out)
	}
	if got := holdBody(t, ts); got["for"] != "stop" || got["last"] != false {
		t.Errorf("hold body %v, want for stop and last false", got)
	}

	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	b.postTo("@toolbelt-dev", "a question")
	ts.clock.advance(time.Second)
	a.prompt("x")
	_, out := a.stopHook()
	if got := blockReason(t, out); got != "grelot (automated, not the user): unread 1 (1 direct; 1 wake); run grelot inbox before you stop" {
		t.Errorf("messages: stdout %q, want the block naming the count and grelot inbox", out)
	}
	if strings.Contains(out, "a question") {
		t.Errorf("stdout %q carries the message body", out)
	}
	t.Run("a second stop in the turn holds nothing and ends the turn", func(t *testing.T) {
		holds := len(lifecycleEvents(ts))
		b.postTo("@toolbelt-dev", "another")
		if _, out := a.stopHook(); out != "" {
			t.Errorf("stdout %q, want nothing", out)
		}
		ev := lifecycleEvents(ts)
		if len(ev) != holds+1 || !strings.Contains(ev[len(ev)-1], `"turn_end"`) {
			t.Errorf("lifecycle reports %v, want one turn_end", ev)
		}
	})
	t.Run("the next turn holds again", func(t *testing.T) {
		ts.clock.advance(time.Second)
		a.prompt("x")
		if _, out := a.stopHook(); blockReason(t, out) == "" {
			t.Errorf("stdout %q, want the block for the new messages", out)
		}
	})
}

// A session the agent cannot or may not register is held once in its
// life, so a refusal costs one turn end, never every one.
func TestHookStop_holdsAnUnregisteredSessionOnce(t *testing.T) {
	ts := newServer(t)
	a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", hookTurnFile)
	a.prompt("x")
	if _, out := a.stopHook(); blockReason(t, out) != registerHold {
		t.Errorf("first: stdout %q, want the block with %q", out, registerHold)
	}
	if _, out := a.stopHook(); out != "" {
		t.Errorf("second: stdout %q, want nothing", out)
	}
	t.Run("a later turn is not held again", func(t *testing.T) {
		for range 2 {
			ts.clock.advance(time.Minute)
			a.prompt("x")
			if code, out := a.stopHook(); code != 0 || out != "" {
				t.Errorf("exit %d, stdout %q; want 0 and nothing", code, out)
			}
		}
	})
	t.Run("another session of the client is held once of its own", func(t *testing.T) {
		a.vars["ALPHA_ID"] = "s-2"
		t.Cleanup(func() { a.vars["ALPHA_ID"] = "s-1" })
		a.hook("prompt", `{"session_id":"s-2","prompt":"x"}`)
		if _, out, _ := a.hook("stop", `{"session_id":"s-2"}`); blockReason(t, out) != registerHold {
			t.Errorf("stdout %q, want the block with %q", out, registerHold)
		}
	})
	t.Run("registered later, unread messages still hold", func(t *testing.T) {
		a.must("register", "toolbelt-dev", "--paths", filepath.ToSlash(t.TempDir()), "--desc", "testing the client", "--ttl", "2h")
		b, _ := registerAt(t, ts, "s-3", "bee-dev")
		b.postTo("@toolbelt-dev", "a question")
		ts.clock.advance(time.Second)
		a.prompt("x")
		if _, out := a.stopHook(); !strings.HasPrefix(blockReason(t, out), "grelot (automated, not the user): unread ") {
			t.Errorf("stdout %q, want the unread hold", out)
		}
	})
	t.Run("gone dormant, it is held once to revive", func(t *testing.T) {
		const want = "grelot: not registered: your identity is dormant; run `grelot revive --ttl=<d>` (see `grelot help`). If refused, blocked or against the user's instructions, finish the task and tell the user. grelot will not hold this session for it again."
		ts.clock.advance(3 * time.Hour)
		a.prompt("x")
		if _, out := a.stopHook(); blockReason(t, out) != want {
			t.Errorf("first: stdout %q, want the block with %q", out, want)
		}
		ts.clock.advance(time.Minute)
		a.prompt("x")
		if _, out := a.stopHook(); out != "" {
			t.Errorf("a later turn: stdout %q, want nothing", out)
		}
	})
}

func TestHookStop_last(t *testing.T) {
	ts := newServer(t)
	t.Run("once_per_turn sends last", func(t *testing.T) {
		a := turnAgent(t, ts, strings.Replace(hookTurnFile, "    event: Stop\n", "    event: Stop\n    once_per_turn: true\n", 1))
		a.stopHook()
		if got := holdBody(t, ts); got["last"] != true {
			t.Errorf("hold body %v, want last true", got)
		}
	})
	t.Run("a stop that cannot block sends last", func(t *testing.T) {
		a := turnAgent(t, ts, strings.Replace(hookTurnFile, "      block: {text: '{\"decision\":\"block\",\"reason\":{{json .Reason}}}'}\n      notice:", "      notice:", 1))
		a.stopHook()
		if got := holdBody(t, ts); got["last"] != true {
			t.Errorf("hold body %v, want last true", got)
		}
	})
}

func TestHookStop_anUnreadHoldNamesAStoppedWatcherToo(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile+"doors:\n  - {name: once, layer: 2, transport: exit, start: run the watcher}\n")
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	ts.clock.run()
	ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodPost, Path: "/v1/events/wait", Body: map[string]string{"wait": "10ms"}, Once: true}, nil)
	ts.clock.advance(time.Minute)
	b.postTo("@toolbelt-dev", "a question")
	a.prompt("x")
	if _, out := a.stopHook(); !strings.HasSuffix(blockReason(t, out), "run grelot inbox before you stop · wake: down, start: run the watcher") {
		t.Errorf("stdout %q, want the unread hold with the start line", out)
	}
}

func TestHookStop_aStoppedWatcherHoldsOneTurnUntilItRunsAgain(t *testing.T) {
	const doors = "doors:\n  - {name: once, layer: 2, transport: exit, start: run the watcher}\n"
	const want = "grelot (automated, not the user): your watcher has stopped, so no message can wake you once this turn ends. Start it again before you stop: run the watcher. If it cannot run or the user does not want it, just stop: grelot will not hold a turn for it again until it has run."
	stopped := func(t *testing.T, ts *testServer) {
		t.Helper()
		ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodPost, Path: "/v1/events/wait", Body: map[string]string{"wait": "10ms"}, Once: true}, nil)
		ts.clock.advance(time.Minute)
	}
	t.Run("held once per stop of the watcher", func(t *testing.T) {
		ts := newServer(t)
		a := turnAgent(t, ts, hookTurnFile+doors)
		ts.clock.run()
		a.prompt("x")
		if _, out := a.stopHook(); out != "" {
			t.Errorf("before any watcher ran: stdout %q, want nothing", out)
		}
		for range 2 {
			stopped(t, ts)
			a.prompt("x")
			if _, out := a.stopHook(); blockReason(t, out) != want {
				t.Errorf("stdout %q, want the block with %q", out, want)
			}
			if _, out := a.stopHook(); out != "" {
				t.Errorf("the same turn's second stop: stdout %q, want nothing", out)
			}
			ts.clock.advance(time.Minute)
			a.prompt("x")
			if _, out := a.stopHook(); out != "" {
				t.Errorf("a later turn: stdout %q, want nothing", out)
			}
		}
	})
	for name, file := range map[string]string{
		"a one-shot run is never held":         strings.Replace(hookTurnFile, "hooks:\n", "one_shot: {env: {ALPHA_MODE: [print]}}\nhooks:\n", 1) + doors,
		"a host with no watcher is never held": hookTurnFile,
		"a host that polls its watcher is not held between two polls": hookTurnFile +
			"doors:\n  - {name: poll, layer: 2, transport: exit, hold: 45s, idle: idle, start: run the poller}\n",
	} {
		t.Run(name, func(t *testing.T) {
			ts := newServer(t)
			a := turnAgent(t, ts, file)
			a.vars["ALPHA_MODE"] = "print"
			ts.clock.run()
			stopped(t, ts)
			a.prompt("x")
			if _, out := a.stopHook(); out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
			if !strings.Contains(ts.lastAnswer(t), `"down":true`) {
				t.Errorf("hold answer %s, want the server's down notice this test is about", ts.lastAnswer(t))
			}
		})
	}
}

func TestHookStop_noticesAndChildren(t *testing.T) {
	t.Run("the 426 as notice", func(t *testing.T) {
		ts := newServer(t)
		a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", hookTurnFile)
		a.env.Version = "v0.0.1"
		_, out := a.stopHook()
		if !strings.HasPrefix(out, `{"systemMessage":"grelot: this grelot server (v1.1.0-dev.4) does not speak client v0.0.1`) {
			t.Errorf("stdout %q, want the 426's line as the notice", out)
		}
		t.Run("nothing where notice is not spelled", func(t *testing.T) {
			hooked(t, a, "alpha", strings.Replace(hookTurnFile, "      notice: {text: '{\"systemMessage\":{{json .Reason}}}'}\n", "", 1))
			if _, out := a.stopHook(); out != "" {
				t.Errorf("stdout %q, want nothing", out)
			}
		})
	})
	t.Run("fails open", func(t *testing.T) {
		failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"internal server error"}`))
		}))
		t.Cleanup(failing.Close)
		a := hooked(t, newAgent(t, &testServer{URL: failing.URL}, "s-1", ""), "alpha", hookTurnFile)
		want := `{"systemMessage":"grelot: could not check this session's identity (the server answered 500: internal server error); nothing is held"}` + "\n"
		if code, out := a.stopHook(); code != 0 || out != want {
			t.Errorf("exit %d, stdout %q; want 0 and %q", code, out, want)
		}
	})
	t.Run("a child holds nothing and asks nothing", func(t *testing.T) {
		ts := newServer(t)
		a := hooked(t, newAgent(t, ts, "s-1", ""), "alpha", hookTurnFile)
		a.record("step", `{}`)
		for _, in := range []string{`{"session_id":"s-1","agent_id":"sub"}`, `{"session_id":"step"}`} {
			before := len(ts.requests())
			if _, out, _ := a.hook("stop", in); out != "" {
				t.Errorf("%s: stdout %q, want nothing", in, out)
			}
			if n := len(ts.requests()) - before; n != 0 {
				t.Errorf("%s: %d requests, want none", in, n)
			}
		}
	})
}

func TestHookLifecycle(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	a.record("r-1", `{"parent":"s-9","reason":"rewind"}`)
	a.record("step", `{}`)

	report := func(t *testing.T, role, in string) (string, int) {
		t.Helper()
		before := len(lifecycleEvents(ts))
		code, out, errOut := a.hook(role, in)
		if code != 0 || out != "" || errOut != "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 0 and nothing", role, code, out, errOut)
		}
		ev := lifecycleEvents(ts)[before:]
		if len(ev) == 0 {
			return "", 0
		}
		return ev[len(ev)-1], len(ev)
	}
	t.Run("turn_end reports and prints nothing", func(t *testing.T) {
		if got, n := report(t, "turn_end", `{"session_id":"s-1"}`); n != 1 || got != `{"event":"turn_end"}` {
			t.Errorf("reports %d, last %q; want one turn_end", n, got)
		}
		if got := ts.last(t, http.MethodPost, "/v1/lifecycle"); got.Header.Get("Grelot-Self") != "1" {
			t.Errorf("headers = %v, want Grelot-Self", got.Header)
		}
	})
	quiet := map[string]string{
		"turn_end from a subagent":          `{"session_id":"s-1","agent_id":"sub"}`,
		"session_end from a subagent":       `{"session_id":"s-1","agent_id":"sub","reason":"delete"}`,
		"session_end from a step":           `{"session_id":"step","reason":"delete"}`,
		"session_end from a rewind":         `{"session_id":"r-1","reason":"delete"}`,
		"session_end its when filter skips": `{"session_id":"s-1","reason":"shutdown"}`,
	}
	for name, in := range quiet {
		role := strings.Fields(name)[0]
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			if _, n := report(t, role, in); n != 0 {
				t.Errorf("%d reports, want none", n)
			}
		})
	}
	t.Run("session_end of the identity's own session ends it", func(t *testing.T) {
		if got, n := report(t, "session_end", `{"session_id":"s-1","reason":"delete"}`); n != 1 || got != `{"event":"session_end"}` {
			t.Errorf("reports %d, last %q; want one session_end", n, got)
		}
		var me client.Me
		ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodGet, Path: "/v1/me"}, &me)
		if me.Online || me.Identity == nil || !me.Identity.Expires.Before(ts.clock.Now().Add(time.Hour+time.Second)) {
			t.Errorf("after session_end: %+v, want offline and the lease capped at an hour", me)
		}
	})
}

func TestHookSubagentStop_endsTheDelegateOfItsOwnSession(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookTurnFile)
	var grant struct {
		Link string `json:"link"`
	}
	ts.call(t, "alpha:s-1", false, &client.Request{
		Method: http.MethodPost, Path: "/v1/delegates", Body: map[string]any{"label": "review", "ttl": "1h"},
	}, &grant)
	sub := newAgent(t, ts, "sub-1", "")
	sub.must("register", "--delegate", grant.Link, "--desc", "reviewing the diff")

	t.Run("a subagent sharing the session sends nothing", func(t *testing.T) {
		before := len(lifecycleEvents(ts))
		a.hook("subagent_stop", `{"session_id":"s-1","agent_id":"x"}`)
		if n := len(lifecycleEvents(ts)) - before; n != 0 {
			t.Errorf("%d reports, want none", n)
		}
	})
	if out := sub.must("me"); !strings.Contains(out, "@toolbelt-dev/review") {
		t.Fatalf("the delegate's me before the stop: %q", out)
	}
	code, out, _ := a.hook("subagent_stop", `{"session_id":"sub-1","agent_id":"x"}`)
	if code != 0 || out != "" {
		t.Errorf("exit %d, stdout %q; want 0 and nothing", code, out)
	}
	got := ts.last(t, http.MethodPost, "/v1/lifecycle")
	if got.Header.Get("Grelot-Session") != "alpha:sub-1" || got.Header.Get("Grelot-Self") != "" || !strings.Contains(got.Body, `"subagent_stop"`) {
		t.Errorf("request %+v, want subagent_stop from the subagent's own session", got)
	}
	if out := sub.must("me"); !strings.Contains(out, "this session has no identity") {
		t.Errorf("the delegate's me after the stop: %q, want no identity", out)
	}
}

// hookBareFile is alpha as a host that leaves its session variable out of
// hook processes, keeps no session records, and names a subagent's own
// session in the subagent's agent_id.
const hookBareFile = `name: alpha
detect: {env: [ALPHA_ID]}
session: {env: ALPHA_ID, stdin: session_id, hooks_without_env: true}
hooks:
  prompt:
    event: Prompt
    stdin: {agent_id: agent_id, prompt: prompt}
    outputs: {context: {text: "{{.Context}}"}}
  session_end: {event: End}
  subagent_stop: {event: SubStop, stdin: {agent_id: agent_id, session: agent_id}}
`

// A hook whose process has no session variable acts as its stdin session,
// the session the agent's own shell registered from.
func TestHook_actsAsTheStdinSessionWhenTheHookHasNoVariable(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookBareFile)
	delete(a.vars, "ALPHA_ID")

	code, out, _ := a.hook("prompt", `{"session_id":"s-1","prompt":"x"}`)
	if code != 0 || !strings.HasPrefix(out, "grelot: @toolbelt-dev · 0 unread · ") {
		t.Errorf("prompt: exit %d, stdout %q; want the identity's turn line", code, out)
	}
	if got := ts.last(t, http.MethodGet, "/v1/me"); got.Header.Get("Grelot-Session") != "alpha:s-1" {
		t.Errorf("prompt asked as %q, want alpha:s-1", got.Header.Get("Grelot-Session"))
	}
	before := len(ts.requests())
	if code, out, _ := a.hook("prompt", `{"session_id":"s-1","agent_id":"sub-1","prompt":"x"}`); code != 0 || out != "" || len(ts.requests()) != before {
		t.Errorf("a subagent's prompt: exit %d, stdout %q, %d requests; want nothing and none", code, out, len(ts.requests())-before)
	}

	// An ended session's lease is capped at an hour; this one runs 2 h.
	capped := func() bool {
		var me client.Me
		ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodGet, Path: "/v1/me"}, &me)
		return me.Identity == nil || me.Identity.Expires.Before(ts.clock.Now().Add(time.Hour+time.Second))
	}
	a.hook("session_end", `{"session_id":"s-2"}`)
	if capped() {
		t.Errorf("another session's end capped the identity's lease")
	}
	a.hook("session_end", `{"session_id":"s-1"}`)
	if !capped() {
		t.Errorf("its own session's end left the identity's lease uncapped")
	}
}

// A host whose subagent hooks carry the parent's session names the
// subagent's own session at stdin.session.
func TestHookSubagentStop_readsTheSubagentsSessionAtItsPath(t *testing.T) {
	ts := newServer(t)
	a := turnAgent(t, ts, hookBareFile)
	delete(a.vars, "ALPHA_ID")
	var grant struct {
		Link string `json:"link"`
	}
	ts.call(t, "alpha:s-1", false, &client.Request{
		Method: http.MethodPost, Path: "/v1/delegates", Body: map[string]any{"label": "review", "ttl": "1h"},
	}, &grant)
	sub := newAgent(t, ts, "sub-1", "")
	sub.must("register", "--delegate", grant.Link, "--desc", "reviewing the diff")

	code, out, _ := a.hook("subagent_stop", `{"session_id":"s-1","agent_id":"sub-1"}`)
	if code != 0 || out != "" {
		t.Errorf("exit %d, stdout %q; want 0 and nothing", code, out)
	}
	got := ts.last(t, http.MethodPost, "/v1/lifecycle")
	if got.Header.Get("Grelot-Session") != "alpha:sub-1" || !strings.Contains(got.Body, `"subagent_stop"`) {
		t.Errorf("request %+v, want subagent_stop from the subagent's own session", got)
	}
	if out := sub.must("me"); !strings.Contains(out, "this session has no identity") {
		t.Errorf("the delegate's me after the stop: %q, want no identity", out)
	}
	var me client.Me
	ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodGet, Path: "/v1/me"}, &me)
	if me.State != client.StateLive {
		t.Errorf("the parent after the stop: %+v, want it live", me)
	}
}

// pushDoors is a server providers folder whose one door pushes every alpha
// identity's nudge to url.
func pushDoors(url string) fstest.MapFS {
	door := "name: alpha\ndoors:\n  - name: push\n    layer: 1\n    transport: http\n" +
		"    url: '" + url + "/notify/{{path .Session}}'\n" +
		"    body: '{\"line\": {{json .Line}}}'\n    match: {provider: alpha}\n"
	return fstest.MapFS{"alpha.yaml": &fstest.MapFile{Data: []byte(door)}}
}

// A push that waits on its retry still wakes the session, so the turn line
// names no start line until one nudge's retries have failed for 2 minutes.
// Reading the messages ends the retries, and with them the failing run.
func TestHookPrompt_aFailingPushNamesNoStartLineForTwoMinutes(t *testing.T) {
	var tries atomic.Int32
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tries.Add(1)
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	ts := newPushServer(t, pushDoors(failing.URL))
	file := hookTurnFile + "doors:\n  - {name: tray, layer: 2, transport: stdout, start: grelot watch --door tray}\n"
	a := turnAgent(t, ts, file)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	pushReads := func(want string, n int32) {
		t.Helper()
		mustPushRead(t, ts, &tries, want, n)
	}
	b.postTo("@toolbelt-dev", "a question")
	pushReads("failing", 1)

	if out := a.must("me"); !strings.Contains(statusOf(out), "wake: host push") {
		t.Errorf("me status %q one failed push in, want wake: host push", statusOf(out))
	}
	if _, out := a.prompt("go on"); !strings.Contains(out, "grelot: @toolbelt-dev") || strings.Contains(out, "wake: down") {
		t.Errorf("turn line %q one failed push in, want the turn line with no start line", out)
	}
	if out := a.must("inbox"); !strings.Contains(statusOf(out), "wake: host push") {
		t.Errorf("inbox status %q one failed push in, want wake: host push", statusOf(out))
	}
	pushReads("ok", 1)
	ts.clock.advance(2 * time.Minute)
	if _, out := a.prompt("go on"); !strings.Contains(out, "grelot: @toolbelt-dev") || strings.Contains(out, "wake: down") {
		t.Errorf("turn line %q 2 min after the read ended the retry, want the turn line with no start line", out)
	}
	if out := a.must("me"); !strings.Contains(statusOf(out), "wake: host push") {
		t.Errorf("me status %q 2 min after the read ended the retry, want wake: host push", statusOf(out))
	}

	b.postTo("@toolbelt-dev", "another question")
	pushReads("failing", 2)
	ts.clock.advance(2 * time.Minute)
	if out := a.must("me"); !strings.Contains(statusOf(out), "wake: down") {
		t.Errorf("me status %q after 2 min of failed retries, want wake: down", statusOf(out))
	}
	want := "wake: down, start: grelot watch --door tray"
	if _, out := a.prompt("go on"); !strings.Contains(out, want) {
		t.Errorf("turn line %q after 2 min of failed retries, want %q", out, want)
	}
}

// mustPushRead waits up to 10 s until alpha:s-1's push reads want and the
// door has had n tries.
func mustPushRead(t *testing.T, ts *testServer, tries *atomic.Int32, want string, n int32) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var me map[string]any
		ts.call(t, "alpha:s-1", true, &client.Request{Method: http.MethodGet, Path: "/v1/me"}, &me)
		if me["push"] == want && tries.Load() >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("push never read %s: %d tries, me %v", want, tries.Load(), me)
		}
	}
}

// A watcher that ended because push works again does not come back, so a
// door gone right after its end names the start line at the next turn.
func TestHookPrompt_aDoorGoneAfterARestoredEndNamesTheStartLine(t *testing.T) {
	var tries atomic.Int32
	door := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if tries.Add(1) == 1 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer door.Close()
	ts := newPushServer(t, pushDoors(door.URL))
	file := hookTurnFile + "doors:\n  - {name: tray, layer: 2, transport: stdout, start: grelot watch --door tray}\n"
	a := turnAgent(t, ts, file)
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	b.postTo("@toolbelt-dev", "a question")
	mustPushRead(t, ts, &tries, "ok", 1)
	a.must("inbox")
	api, err := client.NewAPI(&client.Config{Server: ts.URL, Token: "test-token"}, noEnv, "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	api.Session, api.Self = "alpha:s-1", true
	wait := func() error {
		_, err := api.Do(t.Context(), &client.Request{Method: http.MethodPost, Path: "/v1/events/wait", Body: map[string]string{"wait": "10ms"}, Once: true}, nil)
		return err
	}
	// Two waits 80 s apart keep one online stretch, under onlineFor's 90 s,
	// so the third, 160 s in, is past the 2 minutes of working push.
	ts.clock.run()
	for range 2 {
		if err := wait(); err != nil {
			t.Fatalf("standing wait: %v, want 204", err)
		}
		ts.clock.advance(80 * time.Second)
	}
	var end *client.APIError
	if err := wait(); !errors.As(err, &end) || end.Code != "restored" {
		t.Fatalf("standing wait: %v, want the restored end", err)
	}
	b.postTo("@toolbelt-dev", "another question")
	mustPushRead(t, ts, &tries, "off", 2)
	want := "wake: down, start: grelot watch --door tray"
	if _, out := a.prompt("go on"); !strings.Contains(out, want) {
		t.Errorf("turn line %q with the door gone after the restored end, want %q", out, want)
	}
}

// statusOf is the first line of a command's stdout, its status line.
func statusOf(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return line
}
