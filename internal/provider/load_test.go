package provider

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// full spells every key of the schema once, but extends (set_test.go).
const full = `{
  "name": "example",
  "evidence": "measured",
  "notes": "docs/hosts/example.md",
  "detect": {"env": ["EXAMPLE_SESSION_ID", "EXAMPLE_HOME"]},
  "session": {
    "env": "EXAMPLE_SESSION_ID",
    "stdin": "session_id",
    "process": ["example", "example.exe"],
    "hooks_without_env": true,
    "record": {
      "dir_env": "EXAMPLE_HOME",
      "dir_default": "~/.example",
      "glob": "sessions/*/{{.HookSession}}/session.json",
      "parent": "parentSessionId",
      "reason": "createdReason",
      "same_agent": ["rewind"],
      "same_agent_note": "a fixed note"
    }
  },
  "one_shot": {
    "env": {"EXAMPLE_ENTRYPOINT": ["batch", "sdk"], "EXAMPLE_ATTENDED": ["0"]},
    "args": ["-p", "exec"]
  },
  "doors": [
    {
      "name": "watcher",
      "transport": "exit",
      "start": "run grelot watch",
      "asset": "example/recipe.json",
      "notes": "one per session",
      "line": "{\"line\":{{json .Line}}}",
      "hold": "45s",
      "idle": "{\"outcome\":\"idle\"}",
      "end": "{\"end\":{{json .Line}}}",
      "end_exit": 0
    },
    {
      "name": "notify",
      "transport": "http",
      "match": {"provider": "other", "host": "lab/example"},
      "url": "http://example:9847/api/sessions/{{path .Session}}/notify",
      "headers": {"Authorization": "Bearer {{secret \"example_token\"}}", "Content-Type": "application/json"},
      "body": "{\"text\":{{json .Line}},\"dedupe_key\":{{json .DedupeKey}}}",
      "dedupe_window": "10m",
      "gone": [404, 410]
    },
    {
      "name": "queue",
      "transport": "exec",
      "argv": ["example", "queue", "--thread", "{{.Session}}", "--message", "{{.Line}}"]
    }
  ],
  "hooks": {
    "lost_fix": "re-trust the hooks in /hooks",
    "version": 2,
    "session_start": {
      "event": "SessionStart",
      "stdin": {"agent_id": "agent_id"},
      "source": {"path": "source", "goes_on": ["compact"]},
      "context_limit": 10000,
      "outputs": {
        "context": {"text": "{{.Context}}"}
      }
    },
    "prompt": {
      "event": "UserPromptSubmit",
      "stdin": {"prompt": "prompt", "agent_id": "agent_id"},
      "signal": "(?s)^<event>(?P<line>[^<]*)</event>$",
      "outputs": {
        "context": {"text": "{{.Context}}"},
        "block": {"text": "{\"decision\":\"block\",\"reason\":{{json .Reason}}}"}
      }
    },
    "stop": {
      "event": "Stop",
      "once_per_turn": true,
      "outputs": {
        "block": {"text": "{\"decision\":\"block\",\"reason\":{{json .Reason}}}"},
        "notice": {"text": "{\"systemMessage\":{{json .Reason}}}", "stream": "stderr", "exit": 2}
      },
      "stdin": {"agent_id": "agent_id"},
      "once": true
    },
    "turn_end": {"event": "Interrupt"},
    "session_end": {
      "event": "SessionEnd",
      "budget": "1s",
      "when": {"reason": ["delete"]}
    },
    "subagent_stop": {
      "event": "SubagentStop",
      "stdin": {"agent_id": "agent_id", "session": "agent_id"}
    }
  }
}
`

func TestLoadFull(t *testing.T) {
	p, err := Load("example", []byte(full))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Run("doors as listed", func(t *testing.T) {
		var names []string
		for _, d := range p.Doors {
			names = append(names, d.Name)
		}
		if want := []string{"watcher", "notify", "queue"}; !slices.Equal(names, want) {
			t.Errorf("door order = %v, want %v", names, want)
		}
	})
	t.Run("http door", func(t *testing.T) {
		d := p.Doors[1]
		if d.Match != (Match{Provider: "other", Host: "lab/example"}) {
			t.Errorf("match = %+v", d.Match)
		}
		if d.DedupeWindow != 10*time.Minute {
			t.Errorf("dedupe_window = %v, want 10m", d.DedupeWindow)
		}
		if !slices.Equal(d.Gone, []int{404, 410}) {
			t.Errorf("gone = %v", d.Gone)
		}
		if d.Headers["Content-Type"] != "application/json" {
			t.Errorf("headers = %v", d.Headers)
		}
	})
	t.Run("line door keys", func(t *testing.T) {
		d := p.Doors[0]
		if d.Hold != 45*time.Second || d.EndExit != 0 || d.Idle != `{"outcome":"idle"}` {
			t.Errorf("hold %v, end_exit %d, idle %q", d.Hold, d.EndExit, d.Idle)
		}
	})
	t.Run("session", func(t *testing.T) {
		s := p.Session
		if s.Env != "EXAMPLE_SESSION_ID" || s.Stdin != "session_id" || !s.HooksWithoutEnv {
			t.Errorf("session = %+v", s)
		}
		if s.Record == nil || s.Record.Glob != "sessions/*/{{.HookSession}}/session.json" || !slices.Equal(s.Record.SameAgent, []string{"rewind"}) {
			t.Errorf("record = %+v", s.Record)
		}
	})
	t.Run("hooks", func(t *testing.T) {
		h := p.Hooks
		if h.Prompt == nil || h.Prompt.SignalPattern() == nil || h.Prompt.Stdin.Prompt != "prompt" {
			t.Fatalf("prompt = %+v", h.Prompt)
		}
		if h.Stop == nil || !h.Stop.OncePerTurn || !h.Stop.Once || h.Stop.Outputs.Notice.Stream != StreamStderr || h.Stop.Outputs.Notice.Exit != 2 {
			t.Errorf("stop = %+v", h.Stop)
		}
		if h.SessionEnd == nil || h.SessionEnd.Budget != time.Second || !slices.Equal(h.SessionEnd.When["reason"], []string{"delete"}) {
			t.Errorf("session_end = %+v", h.SessionEnd)
		}
		if h.SessionStart == nil || h.SessionStart.Source == nil || !slices.Equal(h.SessionStart.Source.GoesOn, []string{"compact"}) || h.SessionStart.ContextLimit != 10000 {
			t.Errorf("session_start = %+v", h.SessionStart)
		}
		if h.TurnEnd == nil || h.SubagentStop == nil || h.SubagentStop.Stdin.Session != "agent_id" {
			t.Errorf("turn_end %v, subagent_stop %+v", h.TurnEnd, h.SubagentStop)
		}
		if h.LostFix != "re-trust the hooks in /hooks" || h.Version != 2 {
			t.Errorf("lost_fix = %q, version = %d", h.LostFix, h.Version)
		}
	})
	t.Run("one_shot", func(t *testing.T) {
		o := p.OneShot
		if !slices.Equal(o.Env["EXAMPLE_ENTRYPOINT"], []string{"batch", "sdk"}) || !slices.Equal(o.Env["EXAMPLE_ATTENDED"], []string{"0"}) || len(o.Env) != 2 {
			t.Errorf("one_shot.env = %v", o.Env)
		}
		if !slices.Equal(o.Args, []string{"-p", "exec"}) {
			t.Errorf("one_shot.args = %v", o.Args)
		}
	})
	t.Run("set keys", func(t *testing.T) {
		for _, k := range []string{"name", "detect", "session", "one_shot", "doors", "hooks", "notes", "evidence"} {
			if !p.has(k) {
				t.Errorf("Has(%q) = false", k)
			}
		}
	})
}

// "An empty door in it is passed over and the others stay", each with the keys that it has.
func TestLoad_emptyDoor(t *testing.T) {
	p, err := Load("example", []byte(`{"name": "example", "doors": [null, {"name": "tray", "transport": "exit", "hold": "45s", "idle": "quiet"}, null, {"name": "web", "transport": "exit"}]}`))
	if err != nil || len(p.Doors) != 2 || p.Doors[0].Name != "tray" || p.Doors[1].Name != "web" {
		t.Fatalf("Load() = %+v, %v", p, err)
	}
	if one, err := p.Doors[0].RenderIdle(&Data{}); err != nil || strings.TrimSpace(one) != "quiet" {
		t.Errorf("the first door says %q when nothing came, %v", one, err)
	}
}

func TestLoadDefaults(t *testing.T) {
	p, err := Load("plain", []byte(`{"name": "plain", "doors": [{"name": "out", "transport": "stdout"}, {"name": "push", "transport": "http", "url": "http://receiver/x", "body": "{}"}], "hooks": {"stop": {"event": "Stop", "outputs": {"block": {"text": "x"}}}}}`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Run("match provider is the file's name", func(t *testing.T) {
		if got := p.Doors[1].Match.Provider; got != "plain" {
			t.Errorf("match.provider = %q, want plain", got)
		}
	})
	t.Run("line, end and end_exit", func(t *testing.T) {
		d := p.Doors[0]
		if d.Line != "{{.Line}}" || d.End != "{{.Line}}" || d.EndExit != 1 {
			t.Errorf("line %q, end %q, end_exit %d", d.Line, d.End, d.EndExit)
		}
	})
	t.Run("output stream stdout, exit 0", func(t *testing.T) {
		o := p.Hooks.Stop.Outputs.Block
		if o.Stream != StreamStdout || o.Exit != 0 {
			t.Errorf("stream %q, exit %d", o.Stream, o.Exit)
		}
	})
	t.Run("unset keys", func(t *testing.T) {
		if p.has("detect") || p.has("session") || p.has("extends") {
			t.Errorf("Has reports keys the file left out")
		}
	})
	t.Run("end follows line", func(t *testing.T) {
		q, err := Load("plain", []byte(`{"name": "plain", "doors": [{"name": "out", "transport": "exit", "line": "L {{.Line}}"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if q.Doors[0].End != "L {{.Line}}" {
			t.Errorf("end = %q, want the door's line", q.Doors[0].End)
		}
	})
}

func TestLoadRefuses(t *testing.T) {
	door := func(extra string) string {
		return `{"name": "example", "doors": [` + extra + `]}`
	}

	cases := []struct {
		name, file string
		want       []string // substrings of the error, in order of the key then the problem
	}{
		{"unknown top key", `{"name": "example", "surprise": 1}`, []string{"surprise is no field"}},
		{"before_tool role", `{"name": "example", "hooks": {"before_tool": {"event": "PreToolUse"}}}`, []string{"hooks.before_tool is no field"}},
		{"after_tool role", `{"name": "example", "hooks": {"after_tool": {"event": "PostToolUse"}}}`, []string{"hooks.after_tool is no field"}},
		{"shell hooks key", `{"name": "example", "hooks": {"shell": {}}}`, []string{"hooks.shell is no field"}},
		{"tool stdin path", `{"name": "example", "hooks": {"prompt": {"event": "P", "stdin": {"tool_name": "x"}}}}`, []string{"hooks.prompt.stdin.tool_name is no field"}},
		{"deny output", `{"name": "example", "hooks": {"stop": {"event": "S", "outputs": {"deny": {"text": "x"}}}}}`, []string{"hooks.stop.outputs.deny is no field"}},
		{"rewrite output", `{"name": "example", "hooks": {"prompt": {"event": "P", "outputs": {"rewrite": {"text": "x"}}}}}`, []string{"hooks.prompt.outputs.rewrite is no field"}},
		{"block at session_start", `{"name": "example", "hooks": {"session_start": {"event": "S", "outputs": {"block": {"text": "x"}}}}}`, []string{"hooks.session_start.outputs.block is no field"}},
		{"outputs on a lifecycle role", `{"name": "example", "hooks": {"session_end": {"event": "E", "outputs": {}}}}`, []string{"hooks.session_end.outputs is no field"}},
		{"stdin session outside subagent_stop", `{"name": "example", "hooks": {"session_end": {"event": "E", "stdin": {"session": "agent_id"}}}}`, []string{"hooks.session_end.stdin.session is no field"}},
		{"subagent_stop session path", `{"name": "example", "hooks": {"subagent_stop": {"event": "E", "stdin": {"session": "a..b"}}}}`, []string{"hooks.subagent_stop.stdin.session", "stdin field path"}},
		{"signal outside prompt", `{"name": "example", "hooks": {"stop": {"event": "S", "signal": "x"}}}`, []string{"hooks.stop.signal is no field"}},
		{"once_per_turn outside stop", `{"name": "example", "hooks": {"prompt": {"event": "P", "once_per_turn": true}}}`, []string{"hooks.prompt.once_per_turn is no field"}},
		{"environment reference", `{"name": "example", "notes": "${HOME} and ${SECRET_X}"}`, []string{"environment references are not allowed: ${HOME}"}},
		{"name missing", `{"notes": "x"}`, []string{"name: required"}},
		{"name grammar", `{"name": "Example"}`, []string{"name: must match"}},
		{"name differs from file", `{"name": "other"}`, []string{"name:", `"other"`, `"example.json"`}},
		{"extends itself", `{"name": "example", "extends": "example"}`, []string{"extends:"}},
		{"detect with extends", `{"name": "example", "extends": "base", "detect": {"env": ["X"]}}`, []string{"detect:", "only by name"}},
		{"bad evidence", `{"name": "example", "evidence": "guessed"}`, []string{"evidence:"}},
		{"detect env name", `{"name": "example", "detect": {"env": ["BAD-NAME"]}}`, []string{"detect.env[0]"}},
		{"session env name", `{"name": "example", "session": {"env": "A B"}}`, []string{"session.env"}},
		{"process with a directory", `{"name": "example", "session": {"process": ["/usr/bin/x"]}}`, []string{"session.process[0]"}},
		{"hooks_without_env without env", `{"name": "example", "session": {"stdin": "session_id", "hooks_without_env": true}}`, []string{"session.hooks_without_env", "needs session.env and session.stdin"}},
		{"hooks_without_env without stdin", `{"name": "example", "session": {"env": "A", "hooks_without_env": true}}`, []string{"session.hooks_without_env", "needs session.env and session.stdin"}},
		{"lost_fix of blanks", `{"name": "example", "hooks": {"lost_fix": "  "}}`, []string{"hooks.lost_fix", "one line"}},
		{"lost_fix of two lines", `{"name": "example", "hooks": {"lost_fix": "open /hooks\nthen trust"}}`, []string{"hooks.lost_fix", "one line"}},
		{"a negative hook-file version", `{"name": "example", "hooks": {"version": -1}}`, []string{"hooks.version", "0 to 99"}},
		{"a hook-file version past the cap", `{"name": "example", "hooks": {"version": 100}}`, []string{"hooks.version", "0 to 99"}},
		{"lost_fix with an escape", `{"name": "example", "hooks": {"lost_fix": "open \u001b[31m/hooks"}}`, []string{"hooks.lost_fix", "one line"}},
		{"one_shot unknown key", `{"name": "example", "one_shot": {"argv": ["x"]}}`, []string{"one_shot.argv is no field"}},
		{"one_shot env name", `{"name": "example", "one_shot": {"env": {"BAD-NAME": ["x"]}}}`, []string{"one_shot.env", `"BAD-NAME"`, "not an environment variable name"}},
		{"one_shot env without values", `{"name": "example", "one_shot": {"env": {"EXAMPLE_MODE": []}}}`, []string{"one_shot.env.EXAMPLE_MODE", "at least one value"}},
		{"one_shot env empty value", `{"name": "example", "one_shot": {"env": {"EXAMPLE_MODE": ["batch", ""]}}}`, []string{"one_shot.env.EXAMPLE_MODE", "must not be empty"}},
		{"one_shot empty arg", `{"name": "example", "session": {"process": ["example"]}, "one_shot": {"args": ["-p", ""]}}`, []string{"one_shot.args[1]", "must not be empty"}},
		{"one_shot arg of = alone", `{"name": "example", "session": {"process": ["example"]}, "one_shot": {"args": ["--prompt=", "="]}}`, []string{"one_shot.args[1]", "name before ="}},
		{"one_shot arg of dashes before =", `{"name": "example", "session": {"process": ["example"]}, "one_shot": {"args": ["--=x"]}}`, []string{"one_shot.args[0]", "name before ="}},
		{"one_shot arg of dashes alone", `{"name": "example", "session": {"process": ["example"]}, "one_shot": {"args": ["-p", "--"]}}`, []string{"one_shot.args[1]", "needs the option's name"}},
		{"one_shot word holding =", `{"name": "example", "session": {"process": ["example"]}, "one_shot": {"args": ["format=json"]}}`, []string{"one_shot.args[0]", "starts with -"}},
		{"one_shot args without process", `{"name": "example", "one_shot": {"args": ["-p"]}}`, []string{"one_shot.args", "needs session.process"}},
		{"record without a directory", `{"name": "example", "session": {"record": {"glob": "g", "parent": "p", "reason": "r"}}}`, []string{"session.record", "dir_env or dir_default"}},
		{"record without glob", `{"name": "example", "session": {"record": {"dir_default": "d", "parent": "p", "reason": "r"}}}`, []string{"session.record.glob"}},
		{"record without parent", `{"name": "example", "session": {"record": {"dir_default": "d", "glob": "g", "reason": "r"}}}`, []string{"session.record.parent"}},
		{"socket transport", door(`{"name": "ss", "transport": "socket"}`), []string{"doors[0].transport"}},
		{"argv on http", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "argv": ["x"]}`), []string{"doors[0].argv", "http transport"}},
		{"url on exec", door(`{"name": "ee", "transport": "exec", "argv": ["x"], "url": "u"}`), []string{"doors[0].url", "exec transport"}},
		{"line on exec", door(`{"name": "ee", "transport": "exec", "argv": ["x"], "line": "l"}`), []string{"doors[0].line"}},
		{"match on stdout", door(`{"name": "oo", "transport": "stdout", "match": {}}`), []string{"doors[0].match"}},
		{"hold on http", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "hold": "45s"}`), []string{"doors[0].hold"}},
		{"end_exit on exec", door(`{"name": "ee", "transport": "exec", "argv": ["x"], "end_exit": 0}`), []string{"doors[0].end_exit"}},
		{"url missing", door(`{"name": "hh", "transport": "http", "body": "b"}`), []string{"doors[0].url", "required"}},
		{"body missing", door(`{"name": "hh", "transport": "http", "url": "u"}`), []string{"doors[0].body", "required"}},
		{"argv missing", door(`{"name": "ee", "transport": "exec"}`), []string{"doors[0].argv", "required"}},
		{"argv empty", door(`{"name": "ee", "transport": "exec", "argv": []}`), []string{"doors[0].argv"}},
		{"hold without idle", door(`{"name": "oo", "transport": "exit", "hold": "45s"}`), []string{"doors[0].hold", "needs idle"}},
		{"idle without hold", door(`{"name": "oo", "transport": "exit", "idle": "i"}`), []string{"doors[0].idle", "needs hold"}},
		{"end_exit range", door(`{"name": "oo", "transport": "exit", "end_exit": 256}`), []string{"doors[0].end_exit"}},
		{"dedupe_window under 60s", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "dedupe_window": "59s"}`), []string{"doors[0].dedupe_window", "60s"}},
		{"gone 401", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "gone": [401]}`), []string{"doors[0].gone[0]"}},
		{"gone 500", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "gone": [404, 500]}`), []string{"doors[0].gone[1]"}},
		{"header name", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "headers": {"Bad Header": "x"}}`), []string{"doors[0].headers"}},
		{"header names differing in case", door(`{"name": "hh", "transport": "http", "url": "u", "body": "b", "headers": {"Content-Type": "application/json", "content-type": "text/plain"}}`), []string{"doors[0].headers", `"Content-Type"`, `"content-type"`, "differ only in case"}},
		{"door name", door(`{"name": "Bad", "transport": "stdout"}`), []string{"doors[0].name"}},
		{"duplicate door", `{"name": "example", "doors": [{"name": "aa", "transport": "stdout"}, {"name": "aa", "transport": "exit"}]}`, []string{"doors[1].name", "twice"}},
		{"asset outside folder", door(`{"name": "oo", "transport": "stdout", "asset": "../x"}`), []string{"doors[0].asset"}},
		{"event missing", `{"name": "example", "hooks": {"stop": {"outputs": {"block": {"text": "x"}}}}}`, []string{"hooks.stop.event"}},
		{"budget over the default", `{"name": "example", "hooks": {"session_end": {"event": "E", "budget": "11s"}}}`, []string{"hooks.session_end.budget"}},
		{"when without values", `{"name": "example", "hooks": {"session_end": {"event": "E", "when": {"reason": []}}}}`, []string{"hooks.session_end.when.reason"}},
		{"when path", `{"name": "example", "hooks": {"prompt": {"event": "P", "when": {"a..b": ["x"]}}}}`, []string{"hooks.prompt.when"}},
		{"output text missing", `{"name": "example", "hooks": {"stop": {"event": "S", "outputs": {"block": {"stream": "stdout"}}}}}`, []string{"hooks.stop.outputs.block.text"}},
		{"output stream", `{"name": "example", "hooks": {"stop": {"event": "S", "outputs": {"notice": {"text": "x", "stream": "tty"}}}}}`, []string{"hooks.stop.outputs.notice.stream"}},
		{"source path missing", `{"name": "example", "hooks": {"session_start": {"event": "S", "source": {"goes_on": ["clear"]}}}}`, []string{"hooks.session_start.source.path"}},
		{"context_limit below 0", `{"name": "example", "hooks": {"session_start": {"event": "S", "context_limit": -1}}}`, []string{"hooks.session_start.context_limit", "byte count"}},
		{"signal not RE2", `{"name": "example", "hooks": {"prompt": {"event": "P", "signal": "(?<=x)"}}}`, []string{"hooks.prompt.signal", "RE2"}},
		{"signal without line group", `{"name": "example", "hooks": {"prompt": {"event": "P", "signal": "^(x)$"}}}`, []string{"hooks.prompt.signal", "line"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Load("example", []byte(c.file))
			if err == nil {
				t.Fatalf("Load accepted the file: %+v", p)
			}
			if le, ok := errors.AsType[*LoadError](err); !ok || le.Provider != "example" {
				t.Errorf("error %T %v is not a LoadError for example", err, err)
			}
			msg := err.Error()
			at := 0
			for _, w := range c.want {
				i := strings.Index(msg[at:], w)
				if i < 0 {
					t.Fatalf("error %q lacks %q after offset %d", msg, w, at)
				}
				at += i + len(w)
			}
		})
	}
}

func TestLoadErrorQuotesNoValue(t *testing.T) {
	_, err := Load("example", []byte(`{"name": "example", "doors": [{"name": "hh", "transport": "http", "url": "u", "body": "b", "headers": {"X": "hunter2"}, "gone": [500]}]}`))
	if err == nil {
		t.Fatal("Load accepted the file")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error %q quotes a header value", err)
	}
}
