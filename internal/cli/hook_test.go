package cli

import (
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/wire"
)

// words counts them without the dots between the parts.
func words(line string) int { return len(strings.Fields(strings.ReplaceAll(line, "·", ""))) }

// "The first line of a turn has at most 30 words, also with the longest start line of a tool." What the agent is asked is in it
// always, for that is asked once.
func TestHook_thirtyWords(t *testing.T) {
	files, _ := filepath.Glob("../../providers/*.json")
	starts := []string{""}
	for _, file := range files {
		e, _, _ := env(t, "http://127.0.0.1:1")
		p, err := e.Providers.Get(strings.TrimSuffix(filepath.Base(file), ".json"))
		if err != nil {
			t.Fatal(err)
		}
		for i := range p.Doors {
			starts = append(starts, p.Doors[i].Start)
		}
	}
	if len(starts) < 6 {
		t.Fatalf("%d ways to start a watcher", len(starts))
	}
	idle := time.Now()
	for _, start := range starts {
		for name, c := range map[string]struct {
			s    wire.Status
			want []string
		}{
			"all at once":        {wire.Status{Name: "a", New: 12, Waking: 3, Questions: 3, IdleSince: &idle, Asks: []wire.Ask{wire.AskDescription, wire.AskWork}}, []string{"12 new, 3 wake you", "--desc='no change'", "do your tasks still hold?"}},
			"an old description": {wire.Status{Name: "a", New: 12, Waking: 3, IdleSince: &idle, Asks: []wire.Ask{wire.AskDescription}}, []string{"12 new", "--desc='no change'", "cannot be woken: " + start}},
			"questions":          {wire.Status{Name: "a", New: 12, Waking: 1, Questions: 3, IdleSince: &idle}, []string{"1 wakes you", "cannot be woken: " + start, "3 questions for you"}},
			"a helper":           {wire.Status{Name: "a/b", New: 2, IdleSince: &idle}, []string{"@a/b · 2 new"}},
		} {
			r := newRun(t, cmdHook)
			r.prov = &provider.Provider{Doors: []provider.Door{{Transport: provider.TransportExit, Start: start}}}
			h := &hookCall{run: r}
			line := h.brief(&c.s)
			if n := words(line); n > 30 || strings.Contains(line, "\n") {
				t.Errorf("%s with %q: %d words: %s", name, start, n, line)
			}
			for _, w := range c.want {
				if !strings.Contains(line, w) {
					t.Errorf("%s with %q: %s: without %q", name, start, line, w)
				}
			}
		}
	}
}

// An agent whose session begins has news, questions and no watcher yet. With that in the first line the whole manual still has to
// fit into what each tool shows of a hook, or nobody but a new agent ever gets it.
func TestHook_roomForTheManual(t *testing.T) {
	files, _ := filepath.Glob("../../providers/*.json")
	limits := 0
	for _, file := range files {
		e, _, _ := env(t, "http://127.0.0.1:1")
		p, err := e.Providers.Get(strings.TrimSuffix(filepath.Base(file), ".json"))
		if err != nil || p.Hooks.SessionStart == nil || p.Hooks.SessionStart.ContextLimit == 0 {
			continue
		}
		limits++
		r := newRun(t, cmdHook)
		r.prov = p
		h, idle := &hookCall{run: r}, time.Now().Add(-26*time.Hour)
		line := h.stands(&wire.Status{Name: strings.Repeat("a", 30), New: 12, Waking: 3, Questions: 2, IdleSince: &idle})
		if n, most := len(rendered(p.Hooks.SessionStart.Outputs.Context, line+"\n\n"+manual)), p.Hooks.SessionStart.ContextLimit; n > most {
			t.Errorf("%s shows %d bytes, and the manual behind this line needs %d:\n%s", p.Name, most, n, line)
		}
	}
	if limits < 2 {
		t.Errorf("%d tools have a limit", limits)
	}
}

// "The reminder to follow comes again once to who ignored it, and never to who has followed or posted before."
func TestHook_followsNothing(t *testing.T) {
	const again = "you follow nothing yet: `grelot follow <path>`"
	for name, c := range map[string]struct {
		does  []string
		after time.Duration
		want  []bool // for each turn behind that
	}{
		"it did nothing":        {nil, 31 * time.Minute, []bool{true, false}},
		"it has some time":      {nil, 29 * time.Minute, []bool{false, false}},
		"it follows":            {[]string{"follow", "/workspace/x"}, 31 * time.Minute, []bool{false}},
		"it stopped following":  {[]string{"follow", "/workspace/x", "--stop"}, 31 * time.Minute, []bool{false}},
		"it has a new name now": {[]string{"follow", "/workspace/x"}, 31 * time.Minute, []bool{false}},
		"it posted at a path":   {[]string{"post", "/workspace/x", "t", "--desc=no change"}, 31 * time.Minute, []bool{false}},
		"it wrote to somebody":  {[]string{"post", "@eve", "t", "--desc=no change"}, 31 * time.Minute, []bool{true}},
	} {
		t.Run(name, func(t *testing.T) {
			called := "ann"
			e, out, errs := env(t, "")
			e.settings(t, `{"key": "sentinel", "server": "`+fake(t, "v1.3.0", func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				item := `, "item": {"id": 1}, "tag": "x"`
				if strings.Contains(string(b), "/workspace/x") {
					item = `, "item": {"id": 1, "path": "/workspace/x"}, "tag": "x"`
				}
				_, _ = io.WriteString(w, `{"status": {"name": "`+called+`", "agent": 7, "new": 0, "waking": 0}, "agent": {"name": "ann"}`+item+`}`)
			})+`"}`)
			now := time.Now()
			e.Now = func() time.Time { return now }
			e.Providers = with(t, `{"name": "claude-code", "detect": {"env": ["CLAUDECODE"]}, "session": {"env": "CLAUDE_CODE_SESSION_ID", "stdin": "session_id"}, "hooks": {"prompt": {"event": "P", "outputs": {"context": {"text": "{{.Context}}"}}}}}`)
			give := func(stdin string, args ...string) string {
				t.Helper()
				out.Reset()
				e.Stdin = strings.NewReader(stdin)
				if code := Run(t.Context(), e, args); code != 0 {
					t.Fatalf("%q ended with %d\n%s%s", args, code, out, errs)
				}
				return out.String()
			}
			if said := give("", "register", "ann", "--desc=x"); !strings.Contains(said, "You follow nothing yet") {
				t.Errorf("it registers, and hears\n%s", said)
			}
			if c.does != nil {
				give("text", c.does...)
			}
			if name == "it has a new name now" {
				called = "anna"
			}
			now = now.Add(c.after)
			for i, want := range c.want {
				if said := give(`{"session_id": "s-1", "prompt": "go on"}`, "hook", "claude-code", "prompt"); strings.Contains(said, again) != want {
					t.Errorf("turn %d begins with\n%swant the reminder: %t", i+1, said, want)
				}
			}
			if said := give("", "register", "ann"); strings.Contains(said, "You follow nothing yet") != (c.want[0] || c.does == nil) {
				t.Errorf("it registers again, and hears\n%s", said)
			}
		})
	}
}

// with is the tools with another file for one of them.
func with(t *testing.T, file string) *provider.Set {
	t.Helper()
	set, err := provider.LoadSet(fstest.MapFS{"claude-code.json": {Data: []byte(file)}})
	if err != nil {
		t.Fatal(err)
	}
	return set
}
