package providers_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/cplieger/grelot/v2/internal/hook"
	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/providers"
)

func TestKiroIDEDetect(t *testing.T) {
	set, err := provider.LoadSet(providers.FS)
	if err != nil {
		t.Fatal(err)
	}
	ideEnv := map[string]string{"KIRO_SESSION_ID": "sess_3f6b2a9e-1c4d-4e8f-9a7b-5d2c8e1f0a64", "TERM_PROGRAM": "kiro", "TERM_PROGRAM_VERSION": "1.6.8", "VSCODE_PID": "1"}
	cliEnv := map[string]string{"KIRO_SESSION_ID": "sess_3f6b2a9e-1c4d-4e8f-9a7b-5d2c8e1f0a64"}
	cases := []struct {
		name      string
		env       map[string]string
		ancestors []string
		want      string
	}{
		{"an IDE chat's shell", ideEnv, []string{"powershell.exe", "pwsh.exe", "kiro.exe", "kiro.exe", "explorer.exe"}, "kiro-ide"},
		{"an IDE chat's shell with no ancestry", ideEnv, nil, "kiro-ide"},
		{"a kiro-cli TUI in the IDE's terminal", ideEnv, []string{"pwsh.exe", "kiro-cli.exe", "pwsh.exe", "kiro.exe", "kiro.exe", "explorer.exe"}, "kiro-cli"},
		{"a kiro-cli TUI in the IDE's terminal on macOS", ideEnv, []string{"zsh", "kiro-cli", "zsh", "Kiro"}, "kiro-cli"},
		{"a plain kiro-cli TUI", cliEnv, []string{"bash", "kiro-cli", "bash", "sshd"}, "kiro-cli"},
		{"a plain kiro-cli TUI with no ancestry", cliEnv, nil, "kiro-cli"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lookup := func(name string) (string, bool) { v, ok := c.env[name]; return v, ok }
			p, err := set.Detect("", lookup, c.ancestors)
			if err != nil {
				t.Fatalf("Detect: %v", err)
			}
			if p.Name != c.want {
				t.Errorf("Detect = %s, want %s", p.Name, c.want)
			}
		})
	}
}

// The IDE's measured payloads carry only the measured fields, under the
// events and stdin paths its file names, and one chat's three hooks share
// one sess_ id.
func TestKiroIDEPayloads(t *testing.T) {
	p := shipped(t, "kiro-ide")
	if p.Evidence != provider.EvidenceMeasured {
		t.Errorf("evidence %q, want measured", p.Evidence)
	}
	idRE := regexp.MustCompile(`^sess_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	common := []string{"cwd", "hook_event_name", "session_id"}
	payloads := []struct {
		file, event string
		fields      []string
	}{
		{"prompt.json", p.Hooks.Prompt.Event, append([]string{"prompt"}, common...)},
		{"session_start.json", p.Hooks.SessionStart.Event, common},
		{"stop.json", p.Hooks.Stop.Event, common},
	}
	ids := map[string]bool{}
	for _, c := range payloads {
		t.Run(c.file, func(t *testing.T) {
			data := mustRead(t, filepath.Join("testdata", "golden", "kiro-ide", c.file))
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			if got, want := slices.Sorted(maps.Keys(fields)), slices.Sorted(slices.Values(c.fields)); !slices.Equal(got, want) {
				t.Errorf("fields %v, want %v", got, want)
			}
			in, err := hook.ReadInput(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if got := in.String("hook_event_name"); got != c.event {
				t.Errorf("hook_event_name %q, want the file's event %q", got, c.event)
			}
			id := in.String(p.Session.Stdin)
			if !idRE.MatchString(id) {
				t.Errorf("session id %q is not sess_ and a lowercase UUID", id)
			}
			ids[id] = true
			if c.file == "prompt.json" && in.String(p.Hooks.Prompt.Stdin.Prompt) == "" {
				t.Errorf("the prompt path %q reads no prompt", p.Hooks.Prompt.Stdin.Prompt)
			}
		})
	}
	if len(ids) != 1 {
		t.Errorf("session ids %v, want one chat's", slices.Sorted(maps.Keys(ids)))
	}
}
