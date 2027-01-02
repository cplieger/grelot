package providers_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/providers"
)

// loadShipped loads the embedded provider set once for the test binary:
// under -race its parse costs more than the command a test runs.
var loadShipped = sync.OnceValues(func() (*provider.Set, error) { return provider.LoadSet(providers.FS) })

// shippedSet is the embedded provider set. Every test shares it: one that
// changed a provider in it would change it for every later test.
func shippedSet(t *testing.T) *provider.Set {
	t.Helper()
	set, err := loadShipped()
	if err != nil {
		t.Fatalf("LoadSet: %v", err)
	}
	return set
}

// shipped is the named provider as the embedded set loads it.
func shipped(t *testing.T, name string) *provider.Provider {
	t.Helper()
	p, err := shippedSet(t).Get(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// hookTimeouts are the hook-file timeouts, in seconds, that differ from
// the 30 s every other hook line takes: Codex clamps a SessionEnd hook to
// 3 s and warns when a file asks for more (SESSION_END_MAX_TIMEOUT_SEC,
// codex-rs/hooks/src/events/session_end.rs).
var hookTimeouts = map[string]map[string]int{"codex": {"SessionEnd": 3}}

// shippedNames lists the shipped provider files by name.
func shippedNames(t *testing.T) []string {
	t.Helper()
	files, err := fs.Glob(providers.FS, "*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("shipped files %v, %v", files, err)
	}
	names := make([]string, 0, len(files))
	for _, f := range files {
		names = append(names, strings.TrimSuffix(f, ".json"))
	}
	return names
}

// Every shipped file passes grelot provider check, its notes name its docs
// page, and each door asset it names ships beside it.
func TestShipped_checkNotesAndAssets(t *testing.T) {
	for _, name := range shippedNames(t) {
		t.Run(name, func(t *testing.T) {
			data, err := fs.ReadFile(providers.FS, name+".json")
			if err != nil {
				t.Fatal(err)
			}
			if err := provider.Check(name, data); err != nil {
				t.Errorf("provider check: %v", err)
			}
			p := shipped(t, name)
			if want := "docs/hosts/" + name + ".md"; p.Notes != want {
				t.Errorf("notes %q, want %q", p.Notes, want)
			}
			for _, d := range p.Doors {
				if d.Asset == "" {
					continue
				}
				if _, err := os.Stat(d.Asset); err != nil {
					t.Errorf("door %s: asset %s: %v", d.Name, d.Asset, err)
				}
			}
		})
	}
}

// A file that spells hook roles ships a hook file wiring exactly those
// roles, and only such a file does; every install folder belongs to a
// shipped file, but webhooks, which has the files for the server's own calls.
func TestShipped_hookFilesWireEveryRole(t *testing.T) {
	names := shippedNames(t)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			want := wantWiring(t, name, hookTimeouts[name])
			_, err := os.Stat(name + "/hooks.json")
			switch {
			case len(want) == 0 && err == nil:
				t.Errorf("%s/hooks.json ships for a file that spells no hook role", name)
			case len(want) == 0:
			case err != nil:
				t.Errorf("the file spells hook roles and %s/hooks.json is missing: %v", name, err)
			default:
				if got := hookWiring(t, name); !sameWiring(got, want) {
					t.Errorf("hooks.json wires %v, want %v", got, want)
				}
			}
		})
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != "testdata" && e.Name() != "webhooks" && !slices.Contains(names, e.Name()) {
			t.Errorf("folder %s names no shipped provider file", e.Name())
		}
	}
}

// launchMargin is the host's time to start a hook before grelot runs, as
// measured on a slow Windows host: Codex's PowerShell launch took 7 s at
// the median and 10 s at times.
const launchMargin = 10 * time.Second

// Every shipped hook's timeout holds the host's launch and the role's
// server budget, so the hook prints its own could-not-check line before
// the host kills it. The timeouts in hookTimeouts are the host's clamp.
func TestShipped_hookTimeoutsHoldTheBudget(t *testing.T) {
	set, err := provider.LoadSet(providers.FS)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range shippedNames(t) {
		p, err := set.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		hs := &p.Hooks
		roles := map[string]*provider.Role{}
		if hs.SessionStart != nil {
			roles[hs.SessionStart.Event] = &hs.SessionStart.Role
		}
		if hs.Prompt != nil {
			roles[hs.Prompt.Event] = &hs.Prompt.Role
		}
		if hs.Stop != nil {
			roles[hs.Stop.Event] = &hs.Stop.Role
		}
		if hs.TurnEnd != nil {
			roles[hs.TurnEnd.Event] = &hs.TurnEnd.Role
		}
		if hs.SessionEnd != nil {
			roles[hs.SessionEnd.Event] = &hs.SessionEnd.Role
		}
		if hs.SubagentStop != nil {
			roles[hs.SubagentStop.Event] = &hs.SubagentStop.Role
		}
		if len(roles) == 0 {
			continue
		}
		for _, w := range hookWiring(t, name) {
			if _, clamped := hookTimeouts[name][w.Event]; clamped {
				continue
			}
			budget := cmp.Or(roles[w.Event].Budget, provider.DefaultBudget)
			if got := time.Duration(w.Timeout) * time.Second; got < budget+launchMargin {
				t.Errorf("%s %s: timeout %s, want at least the %s budget and %s to launch", name, w.Event, got, budget, launchMargin)
			}
		}
	}
}

// The wiring check fails a hook file that runs another role under an event, gives a hook
// another timeout, or puts a matcher on an event.
func TestShipped_aMiswiredHookFileFails(t *testing.T) {
	data := mustRead(t, "claude-code/hooks.json")
	want := wantWiring(t, "claude-code", nil)
	for name, edit := range map[string][2]string{
		"another role at Stop": {`"claude-code", "stop"`, `"claude-code", "session_end"`},
		"no hook version":      {`"stop", "--hooks=2"]`, `"stop"]`},
		"another timeout":      {`"timeout": 30`, `"timeout": 60`},
		"a matcher at Stop":    {"\"Stop\": [\n      {\n", "\"Stop\": [\n      {\n        \"matcher\": \"Edit\",\n"},
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			if !bytes.Contains(data, []byte(edit[0])) {
				t.Fatalf("claude-code/hooks.json holds no %s to plant over", edit[0])
			}
			planted := bytes.Replace(data, []byte(edit[0]), []byte(edit[1]), 1)
			if got := parseWiring(t, "claude-code", planted); sameWiring(got, want) {
				t.Errorf("a hook file with %s passes the check", name)
			}
		})
	}
}

// The rule file allows grelot, and grelot.exe as Windows names it, and
// nothing that only starts with either name, so Codex runs it outside the
// sandbox with no approval.
func TestCodexRules(t *testing.T) {
	const want = `prefix_rule(
    pattern = [["grelot", "grelot.exe"]],
    decision = "allow",
    justification = "grelot messaging client",
    match = ["grelot inbox", "grelot watch --door queue", "grelot.exe inbox"],
    not_match = ["grelotx inbox", "grelot.exex inbox"],
)
`
	got, err := os.ReadFile(filepath.Join("codex", "grelot.rules"))
	if err != nil || string(got) != want {
		t.Errorf("codex/grelot.rules is %q, %v; want exactly %q", got, err, want)
	}
}

// wire is one command a hook file runs for a host event, and the matcher
// of its group, "" for none.
type wire struct {
	Event   string
	Command string
	Matcher string
	Timeout int
}

// kiroHookFile is the hook file format of the Kiro agent server: a v1 file
// in ~/.kiro/hooks/.
type kiroHookFile struct {
	Version string `json:"version"`
	Hooks   []struct {
		Trigger string `json:"trigger"`
		Matcher string `json:"matcher"`
		Action  struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"action"`
		Timeout int `json:"timeout"`
	} `json:"hooks"`
}

// settingsHookFile is the hook file format Claude Code's settings and
// plugins share: command groups per event name.
type settingsHookFile struct {
	Hooks map[string][]struct {
		Matcher *string `json:"matcher"`
		Hooks   []struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Timeout int      `json:"timeout"`
		} `json:"hooks"`
	} `json:"hooks"`
}

// flatHook is one command entry of a hook file that lists entries straight
// under each event: Copilot CLI's and Cursor's (a version 1 file), and
// Antigravity's named groups. timeout, in seconds, is the key all three
// read (Copilot CLI's alias of timeoutSec).
type flatHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

// hookVersion is the --hooks argument the named provider's hook file passes,
// "" for a provider file that asks for no version.
func hookVersion(t *testing.T, name string) string {
	t.Helper()
	p, err := shippedSet(t).Get(name)
	if err != nil {
		t.Fatal(err)
	}
	if p.Hooks.Version == 0 {
		return ""
	}
	return "--hooks=" + strconv.Itoa(p.Hooks.Version)
}

// hookWiring reads a provider's hook file, <provider>/hooks.json, as the
// commands it runs per event, in event order then file order.
func hookWiring(t *testing.T, name string) []wire {
	t.Helper()
	return parseWiring(t, name, mustRead(t, filepath.Join(name, "hooks.json")))
}

// parseWiring reads data, the named provider's hook file, as hookWiring
// does.
func parseWiring(t *testing.T, name string, data []byte) []wire {
	t.Helper()
	var head map[string]json.RawMessage
	if err := json.Unmarshal(data, &head); err != nil {
		t.Fatalf("%s/hooks.json: %v", name, err)
	}
	switch v := string(head["version"]); {
	case strings.HasPrefix(v, `"`):
		return kiroWiring(t, name, data)
	case v == "1":
		var f struct {
			Hooks   map[string]json.RawMessage `json:"hooks"`
			Version int                        `json:"version"`
		}
		strictJSON(t, name, data, &f)
		return flatWiring(t, name, f.Hooks)
	case v != "":
		t.Fatalf("%s/hooks.json: version %s, want v1 or 1", name, v)
	case head["hooks"] == nil:
		// Antigravity's named groups. Its schema example lists SessionStart
		// handlers flat and nests only tool events in matcher groups; the
		// matcher is ignored for SessionStart and Stop
		// (https://antigravity.google/docs/hooks, "Schema and file format").
		var groups map[string]map[string]json.RawMessage
		strictJSON(t, name, data, &groups)
		var got []wire
		for _, group := range slices.Sorted(maps.Keys(groups)) {
			got = append(got, flatWiring(t, name, groups[group])...)
		}
		return got
	}
	var f settingsHookFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("%s/hooks.json: %v", name, err)
	}
	var got []wire
	for _, event := range slices.Sorted(maps.Keys(f.Hooks)) {
		for _, g := range f.Hooks[event] {
			var matcher string
			if g.Matcher != nil {
				if matcher = *g.Matcher; matcher == "" {
					t.Errorf("%s/hooks.json: a %s group has an empty matcher, want none or the tool names", name, event)
				}
			}
			for _, h := range g.Hooks {
				if h.Type != "command" {
					t.Errorf("%s/hooks.json: a %s hook has type %q, want command", name, event, h.Type)
				}
				// Claude Code on Windows without Git Bash stops a file write
				// when a hook with no args times out.
				if name == "claude-code" && len(h.Args) == 0 {
					t.Errorf("%s/hooks.json: a %s hook has no args, want the program in command and its arguments in args", name, event)
				}
				command := strings.Join(append([]string{h.Command}, h.Args...), " ")
				got = append(got, wire{Event: event, Command: command, Matcher: matcher, Timeout: h.Timeout})
			}
		}
	}
	return got
}

// flatWiring reads events, each a list of flatHook entries. A key a host
// does not read, such as a matcher or a misspelt timeout, fails the test.
func flatWiring(t *testing.T, name string, events map[string]json.RawMessage) []wire {
	t.Helper()
	var got []wire
	for _, event := range slices.Sorted(maps.Keys(events)) {
		var hooks []flatHook
		strictJSON(t, name, events[event], &hooks)
		for _, h := range hooks {
			if h.Type != "command" {
				t.Errorf("%s/hooks.json: a %s hook has type %q, want command", name, event, h.Type)
			}
			got = append(got, wire{Event: event, Command: h.Command, Timeout: h.Timeout})
		}
	}
	return got
}

// strictJSON decodes data into v, failing the test on a key v has no field
// for.
func strictJSON(t *testing.T, name string, data []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s/hooks.json: %v", name, err)
	}
}

func kiroWiring(t *testing.T, name string, data []byte) []wire {
	t.Helper()
	var f kiroHookFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("%s/hooks.json: %v", name, err)
	}
	if f.Version != "v1" {
		t.Errorf("%s/hooks.json version %q, want v1", name, f.Version)
	}
	var got []wire
	for _, h := range f.Hooks {
		if h.Action.Type != "command" || h.Matcher != "" {
			t.Errorf("%s/hooks.json: %s hook is a %q action with matcher %q, want a command for every call", name, h.Trigger, h.Action.Type, h.Matcher)
		}
		got = append(got, wire{Event: h.Trigger, Command: h.Action.Command, Timeout: h.Timeout})
	}
	return got
}

// sameWiring reports whether two wirings run the same commands for the same
// events, whatever their order.
func sameWiring(got, want []wire) bool {
	order := func(a, b wire) int {
		return cmp.Or(strings.Compare(a.Event, b.Event), strings.Compare(a.Command, b.Command), strings.Compare(a.Matcher, b.Matcher), a.Timeout-b.Timeout)
	}
	return slices.Equal(slices.SortedFunc(slices.Values(got), order), slices.SortedFunc(slices.Values(want), order))
}

// wantWiring is what a provider's hook file must run: grelot hook
// <provider> <role> under each role's event, for every role the provider
// spells and no other, with the timeout timeouts names for the event, or
// 30 s. No group has a matcher.
func wantWiring(t *testing.T, name string, timeouts map[string]int) []wire {
	t.Helper()
	set := shippedSet(t)
	p, err := set.Get(name)
	if err != nil {
		t.Fatal(err)
	}
	var want []wire
	add := func(role, event string) {
		want = append(want, wire{Event: event, Command: strings.TrimSpace("grelot hook " + name + " " + role + " " + hookVersion(t, name)), Timeout: cmp.Or(timeouts[event], 30)})
	}
	hs := &p.Hooks
	if hs.SessionStart != nil {
		add("session_start", hs.SessionStart.Event)
	}
	if hs.Prompt != nil {
		add("prompt", hs.Prompt.Event)
	}
	if hs.Stop != nil {
		add("stop", hs.Stop.Event)
	}
	if hs.TurnEnd != nil {
		add("turn_end", hs.TurnEnd.Event)
	}
	if hs.SessionEnd != nil {
		add("session_end", hs.SessionEnd.Event)
	}
	if hs.SubagentStop != nil {
		add("subagent_stop", hs.SubagentStop.Event)
	}
	return want
}
