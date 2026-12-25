//go:build linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What the shipped hooks answer to the inputs that the real tools sent
// (providers/testdata/golden, with their origin in index.json), for an agent
// with one unread message. The rest of a file's name says the case.
const (
	saysCard = "card" // the agent's card at a session's start
	saysLine = "line" // the one line of a turn
	saysHold = "hold" // the turn is held for the message
	saysFork = "fork" // the one line of a chat that has no name of its own
	saysNone = "nothing"
)

var recorded = map[string]map[string]string{
	"claude-code": {
		"session_start": saysCard, "prompt": saysLine, "stop": saysHold,
	},
	"codex": {
		"session_start": saysCard, "prompt": saysLine, "stop": saysHold,
		"prompt-subagent": saysNone,
	},
	"kiro-cli": {
		"session_start": saysCard, "prompt": saysLine, "stop": saysHold,
		"prompt-replaced": saysNone, "prompt-tangent": saysFork, "stop-tangent": saysNone, "stop-replaced": saysNone, "session_start-step": saysNone,
	},
}

// goldens holds the recorded inputs.
var goldens = filepath.Join("..", "..", "providers", "testdata", "golden")

// sessionEnv is the variable each tool sets in its hooks.
var sessionEnv = map[string]string{"claude-code": "CLAUDE_CODE_SESSION_ID", "codex": "CODEX_THREAD_ID", "kiro-cli": "KIRO_SESSION_ID"}

func TestHooks_onWhatTheToolsReallySend(t *testing.T) {
	for tool, want := range recorded {
		files, err := filepath.Glob(filepath.Join(goldens, tool, "*.json"))
		if err != nil || len(files) < 10 {
			t.Fatalf("%s: %d recorded inputs, %v", tool, len(files), err)
		}
		for _, file := range files {
			name := strings.TrimSuffix(filepath.Base(file), ".json")
			t.Run(tool+"/"+name, func(t *testing.T) {
				input, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				role, _, _ := strings.Cut(name, "-")
				expect := want[name]
				if expect == "" {
					expect = want[role]
				}
				if expect == "" {
					expect = saysNone
				}
				if got := answers(t, tool, name, input); got != expect {
					t.Errorf("the hook says %s, want %s", got, expect)
				}
			})
		}
	}
}

// answers runs one hook on input, as the session input names, and says which
// kind of answer it is.
func answers(t *testing.T, tool, name string, input []byte) string {
	t.Helper()
	server := startServer(t)
	a := at(t, server, "one", "x")
	home := t.TempDir()
	a.vars = map[string]string{sessionEnv[tool]: shellSession(t, home, name, input), "KIRO_HOME": home}
	a.register("ann", "--desc", "waits")
	b := at(t, server, "two", "b")
	b.register("bob")
	b.post("@ann", "Hello", "one")
	role, kind, _ := strings.Cut(name, "-")
	if tool == "kiro-cli" && kind == "replaced" { // what a rewind replaced is known once the rewind spoke
		rewind, err := os.ReadFile(filepath.Join(goldens, tool, "prompt-rewind.json"))
		if err != nil {
			t.Fatal(err)
		}
		_ = shellSession(t, home, "prompt-rewind", rewind)
		a.run(string(rewind), "hook", tool, "prompt", "--hooks=1")
	}
	code, out, errOut := a.run(string(input), "hook", tool, role, "--hooks=1")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, %q", code, errOut)
	}
	switch {
	case out == "":
		return saysNone
	case strings.Contains(out, `"block"`):
		return saysHold
	case strings.Contains(out, lineFork):
		return saysFork
	case strings.Contains(out, "description: waits"):
		return saysCard
	case strings.Contains(out, "grelot: @ann · 1 unread · desc set"):
		return saysLine
	}
	return out
}

// shellSession is the session the hook's environment names: a chat that comes
// from another one keeps that one's. It puts the tool's own record of the
// chat, where there is one, under home.
func shellSession(t *testing.T, home, name string, input []byte) string {
	t.Helper()
	var in struct {
		Session string `json:"session_id"`
	}
	if err := json.Unmarshal(input, &in); err != nil || in.Session == "" {
		t.Fatalf("the input names no session: %v", err)
	}
	if strings.HasSuffix(name, "-step") {
		return "sess_root"
	}
	record, err := os.ReadFile(filepath.Join(goldens, "kiro-cli", "records", in.Session+".json"))
	if err != nil {
		return in.Session
	}
	dir := filepath.Join(home, "sessions", "work", in.Session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
	var from struct {
		Parent string `json:"parentSessionId"`
	}
	if err := json.Unmarshal(record, &from); err != nil || from.Parent == "" {
		t.Fatalf("the record names no parent: %v", err)
	}
	return from.Parent
}

// Every recorded input says where it is from.
func TestRecordedInputs_nameTheirOrigin(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(goldens, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var index map[string]string
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(goldens, "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		rel, _ := filepath.Rel(goldens, f)
		names = append(names, filepath.ToSlash(rel))
		if index[filepath.ToSlash(rel)] == "" {
			t.Errorf("%s is not in index.json", rel)
		}
	}
	for name := range index {
		if !slices.Contains(names, name) && !strings.Contains(name, "/records/") {
			t.Errorf("index.json names %s, which is not there", name)
		}
	}
}
