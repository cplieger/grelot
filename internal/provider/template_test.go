package provider

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// lineDoor is a file with one door that prints a line.
func lineDoor(line string) string {
	return `{"name": "example", "doors": [{"name": "out", "transport": "stdout", "line": ` + quoted(line) + `}]}`
}

// quoted is a text as JSON writes it.
func quoted(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func mustLoad(t *testing.T, file string) *Provider {
	t.Helper()
	p, err := Load("example", []byte(file))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return p
}

// refused asserts Load refuses file with an error naming key and holding
// every one of want.
func refused(t *testing.T, file, key string, want ...string) {
	t.Helper()
	p, err := Load("example", []byte(file))
	if err == nil {
		t.Fatalf("Load accepted the file: %+v", p)
	}
	le, ok := errors.AsType[*LoadError](err)
	if !ok {
		t.Fatalf("error %T %v is not a LoadError", err, err)
	}
	if le.Key != key {
		t.Errorf("key = %q, want %q (error %v)", le.Key, key, err)
	}
	for _, w := range want {
		if !strings.Contains(le.Problem, w) {
			t.Errorf("problem %q lacks %q", le.Problem, w)
		}
	}
}

func TestTemplateJSON(t *testing.T) {
	p := mustLoad(t, lineDoor(`{"text":{{json .Line}},"wake":{{json .Wake}}}`))
	line := "a \"quoted\" word\nsecond line\ttab\x01\x1f\\ end \u2028"
	text, err := p.Doors[0].RenderLine(&Data{Line: line, Wake: "a-7"})
	if err != nil {
		t.Fatalf("RenderLine: %v", err)
	}
	var got struct {
		Text string `json:"text"`
		Wake string `json:"wake"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("%q is not JSON: %v", text, err)
	}
	if got.Text != line || got.Wake != "a-7" {
		t.Errorf("decoded %+v, want text %q and wake a-7", got, line)
	}
	if strings.ContainsAny(text, "\n\x01\x1f") {
		t.Errorf("%q carries a raw control character", text)
	}
}

func TestTemplatePath(t *testing.T) {
	p := mustLoad(t, lineDoor("/api/sessions/{{path .Session}}/notify"))
	got, err := p.Doors[0].RenderLine(&Data{Session: "a/b?c%d"})
	// RFC 3986: "/", "?" and "%" are not unreserved, so each is
	// percent-encoded inside one path segment.
	if want := "/api/sessions/a%2Fb%3Fc%25d/notify"; err != nil || got != want {
		t.Errorf("RenderLine = %q, %v, want %q", got, err, want)
	}
}

func TestTemplateUnknownData(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"unknown field", `{{.Bogus}}`, ".Bogus is not template data"},
		{"unknown field from the root", `{{$.Bogus}}`, ".Bogus is not template data"},
		{"nested field", `{{.Line.Len}}`, "no nested fields"},
		{"hook session outside the glob", `{{.HookSession}}`, "only in session.record.glob"},
		{"unknown function", `{{shell .Line}}`, "not a valid template"},
		{"a field in a branch the sample skips", `{{if eq .Wake ""}}{{.Bogus}}{{end}}`, ".Bogus is not template data"},
		{"the whole data", `{{.}}`, "one field"},
		{"the whole data as JSON", `{{json .}}`, "one field"},
		{"the whole data from the root", `{{json $}}`, "one field"},
		{"the whole data inside a with", `{{with .Line}}{{$}}{{end}}`, "one field"},
		{"the whole data in an else", `{{with .Context}}x{{else}}{{.}}{{end}}`, "one field"},
		{"a field read from the value a with binds", `{{with .Line}}{{.Wake}}{{end}}`, "$.Line"},
		{"a whole-data variable", `{{$d := .}}{{json $d}}`, "one field"},
	}
	for _, c := range cases {
		t.Run(c.name+" in a line", func(t *testing.T) {
			refused(t, lineDoor(c.text), "doors[0].line", c.want)
		})
		t.Run(c.name+" in an output", func(t *testing.T) {
			refused(t, `{"name": "example", "hooks": {"prompt": {"event": "P", "outputs": {"context": {"text": `+quoted(c.text)+`}}}}}`, "hooks.prompt.outputs.context.text", c.want)
		})
	}
	t.Run("the dot a with rebinds to one field", func(t *testing.T) {
		for text, want := range map[string]string{`{{with .Context}}{"c":{{json .}}}{{else}}{}{{end}}`: `{"c":"ctx"}`, "{{with .Context}}{{json $.Wake}}{{end}}": `"9"`} {
			p := mustLoad(t, lineDoor(text))
			if got, err := p.Doors[0].RenderLine(&Data{Context: "ctx", Wake: "9"}); err != nil || got != want {
				t.Errorf("%s renders %q, %v, want %q", text, got, err, want)
			}
		}
	})
	t.Run("an error the sample render finds", func(t *testing.T) {
		refused(t, `{"name": "example", "doors": [{"name": "out", "transport": "stdout", "line": "{{index .Line 1000}}"}]}`, "doors[0].line", "sample data")
	})
}

func TestTemplateErrorQuotesNoText(t *testing.T) {
	_, err := Load("example", []byte(lineDoor("Bearer hunter2 {{")))
	if err == nil {
		t.Fatal("Load accepted an unclosed action")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error %q quotes the text", err)
	}
}

func TestTemplateGlob(t *testing.T) {
	record := func(glob string) string {
		return `{"name": "example", "session": {"record": {"dir_default": "~/.example", "parent": "parentId", "reason": "why", "glob": ` + quoted(glob) + `}}}`
	}
	p := mustLoad(t, record("sessions/*/{{.HookSession}}/session.json"))
	t.Run("one path component", func(t *testing.T) {
		got, err := p.Session.Record.RenderGlob("4f1c-9e2a")
		if err != nil || got != "sessions/*/4f1c-9e2a/session.json" {
			t.Errorf("RenderGlob = %q, %v", got, err)
		}
	})
	for _, s := range []string{"", ".", "..", "a/b", `a\b`, "../x", "*", "a?", "[ab]", "a\x00b"} {
		t.Run("refuses "+strings.ReplaceAll(s, "/", "slash"), func(t *testing.T) {
			if got, err := p.Session.Record.RenderGlob(s); err == nil {
				t.Errorf("RenderGlob(%q) = %q, want an error", s, got)
			}
		})
	}
	t.Run("a glob without the hook session", func(t *testing.T) {
		refused(t, record("sessions/*/session.json"), "session.record.glob", "{{.HookSession}}")
	})
	t.Run("door data in the glob", func(t *testing.T) {
		refused(t, record("{{.Session}}/{{.HookSession}}.json"), "session.record.glob", ".Session is not template data")
	})
	t.Run("an absolute glob", func(t *testing.T) {
		refused(t, record("/etc/{{.HookSession}}"), "session.record.glob", "relative")
	})
	t.Run("a glob leaving the directory", func(t *testing.T) {
		refused(t, record("../{{.HookSession}}"), "session.record.glob", "relative")
	})
	t.Run("a malformed pattern", func(t *testing.T) {
		refused(t, record("[{{.HookSession}}"), "session.record.glob", "glob pattern")
	})
}

func TestTemplateRender(t *testing.T) {
	p := mustLoad(t, full)
	byName := map[string]*Door{}
	for i := range p.Doors {
		byName[p.Doors[i].Name] = &p.Doors[i]
	}
	data := Data{Line: "[grelot:3] x", Session: "s-1", Reason: "why", Context: "ctx"}
	t.Run("exec argv", func(t *testing.T) {
		got, err := byName["queue"].RenderArgv(&data)
		if want := []string{"example", "queue", "--thread", "s-1", "--message", "[grelot:3] x"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("RenderArgv = %q, %v; want %q", got, err, want)
		}
	})
	t.Run("line, idle and end", func(t *testing.T) {
		d := byName["watcher"]
		line, err1 := d.RenderLine(&data)
		idle, err2 := d.RenderIdle(&data)
		end, err3 := d.RenderEnd(&Data{Line: "[grelot:end] stopped"})
		if err := errors.Join(err1, err2, err3); err != nil {
			t.Fatal(err)
		}
		if line != `{"line":"[grelot:3] x"}` || idle != `{"outcome":"idle"}` || end != `{"end":"[grelot:end] stopped"}` {
			t.Errorf("line %q, idle %q, end %q", line, idle, end)
		}
	})
	t.Run("hook output", func(t *testing.T) {
		got, err := p.Hooks.Prompt.Outputs.Block.Render(&Data{Reason: "stale \"signal\""})
		if want := `{"decision":"block","reason":"stale \"signal\""}`; err != nil || got != want {
			t.Errorf("Render = %q, %v; want %q", got, err, want)
		}
	})
	t.Run("default line", func(t *testing.T) {
		q := mustLoad(t, `{"name": "example", "doors": [{"name": "out", "transport": "stdout"}]}`)
		got, err := q.Doors[0].RenderLine(&data)
		if err != nil || got != data.Line {
			t.Errorf("RenderLine = %q, %v; want the line", got, err)
		}
		if _, err := q.Doors[0].RenderIdle(&data); err == nil {
			t.Error("RenderIdle rendered for a door with no hold")
		}
	})
	t.Run("a render of another transport", func(t *testing.T) {
		if _, err := byName["queue"].RenderLine(&data); err == nil {
			t.Error("RenderLine rendered an exec door")
		}
		if _, err := byName["watcher"].RenderArgv(&data); err == nil {
			t.Error("RenderArgv rendered an exit door")
		}
	})
	t.Run("a door not loaded", func(t *testing.T) {
		d := Door{Transport: TransportStdout, Line: "{{.Line}}"}
		if _, err := d.RenderLine(&data); err == nil {
			t.Error("rendered a door Load never parsed")
		}
	})
}
