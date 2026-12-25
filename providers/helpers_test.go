package providers_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/providers"
)

// loadShipped loads the embedded provider set once for the test binary:
// under -race its YAML parse costs more than the command a test runs.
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
// 30 s. Only the guard's group has a matcher: its when.tool_name joined
// with "|", which both hosts read as those tool names.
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
	if hs.Guard != nil {
		add("guard", hs.Guard.Event)
		want[len(want)-1].Matcher = strings.Join(hs.Guard.When["tool_name"], "|")
	}
	return want
}
