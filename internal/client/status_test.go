package client

import (
	"slices"
	"strings"
	"testing"
)

const startLine = "start the watcher: run grelot watch in a background terminal"

func TestStatus_Line(t *testing.T) {
	cases := []struct {
		name string
		s    Status
		want string
	}{
		{
			"the server's line alone",
			Status{Server: "grelot: @tool-dev · 2 unread (1 wake) · wake: watcher", Start: startLine},
			"grelot: @tool-dev · 2 unread (1 wake) · wake: watcher",
		},
		{
			"wake down appends the door's start line",
			Status{Server: "grelot: @tool-dev · 0 unread · wake: down", Start: startLine},
			"grelot: @tool-dev · 0 unread · wake: down · " + startLine,
		},
		{
			"wake down with no layer-2 door",
			Status{Server: "grelot: @tool-dev · 0 unread · wake: down"},
			"grelot: @tool-dev · 0 unread · wake: down",
		},
		{
			"wake down before the lease note",
			Status{Server: "grelot: @tool-dev · 0 unread · wake: down · expires in 20 min", Start: startLine},
			"grelot: @tool-dev · 0 unread · wake: down · expires in 20 min · " + startLine,
		},
		{
			"another release base names the server's own tag",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0", ServerVersion: "v1.2.0-dev.3"},
			"grelot: @a · 0 unread · wake: watcher · this client is v1.1.0 and the server v1.2.0-dev.3: run grelot update, or install grelot v1.2.0-dev.3 with go install github.com/cplieger/grelot@v1.2.0-dev.3, then check both with grelot version",
		},
		{
			"an earlier dev build of the server's release",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0-dev.24", ServerVersion: "v1.1.0-dev.25"},
			"grelot: @a · 0 unread · wake: watcher · this client is v1.1.0-dev.24 and the server v1.1.0-dev.25: run grelot update, or install grelot v1.1.0-dev.25 with go install github.com/cplieger/grelot@v1.1.0-dev.25, then check both with grelot version",
		},
		{
			"an older release base from before the split names the module root",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.3.0-dev.1", ServerVersion: "v1.2.0-dev.194"},
			"grelot: @a · 0 unread · wake: watcher · this client is v1.3.0-dev.1 and the server v1.2.0-dev.194: run grelot update --downgrade, or install grelot v1.2.0-dev.194 with go install github.com/cplieger/grelot@v1.2.0-dev.194, then check both with grelot version",
		},
		{
			"a later dev build than the server names the server's with --downgrade",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0-dev.26", ServerVersion: "v1.1.0-dev.25"},
			"grelot: @a · 0 unread · wake: watcher · this client is v1.1.0-dev.26 and the server v1.1.0-dev.25: run grelot update --downgrade, or install grelot v1.1.0-dev.25 with go install github.com/cplieger/grelot@v1.1.0-dev.25, then check both with grelot version",
		},
		{
			"a promoted dev build is the same release",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0", ServerVersion: "v1.1.0-dev.5"},
			"grelot: @a · 0 unread · wake: watcher",
		},
		{
			"a dev build of the server's release names the release",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0-dev.5", ServerVersion: "v1.1.0"},
			"grelot: @a · 0 unread · wake: watcher · this client is v1.1.0-dev.5 and the server v1.1.0: run grelot update, or install grelot v1.1.0 with go install github.com/cplieger/grelot@v1.1.0 or from https://github.com/cplieger/grelot/releases/tag/v1.1.0, then check both with grelot version",
		},
		{
			"a dev client says nothing",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "dev", ServerVersion: "v1.2.0"},
			"grelot: @a · 0 unread · wake: watcher",
		},
		{
			"an unknown server version says nothing",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Client: "v1.1.0"},
			"grelot: @a · 0 unread · wake: watcher",
		},
		{
			"an invalid provider file",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", Invalid: []string{"beta"}},
			"grelot: @a · 0 unread · wake: watcher · provider beta invalid: run grelot provider check on its file",
		},
		{
			"hooks lost under an identity's line",
			Status{Server: "grelot: @a · 0 unread · wake: watcher", HooksLost: "re-trust the hooks in /hooks"},
			"grelot: @a · 0 unread · wake: watcher · grelot's hooks did not run in this session; ask the user to re-trust the hooks in /hooks",
		},
		{
			"hooks lost with no identity says nothing of them",
			Status{Server: "grelot: this session has no identity; run grelot register", HooksLost: "re-trust the hooks in /hooks"},
			"grelot: this session has no identity; run grelot register",
		},
		{
			"hooks lost with no server line says nothing of them",
			Status{HooksLost: "re-trust the hooks in /hooks"},
			"",
		},
		{
			"no server line with an invalid file",
			Status{Invalid: []string{"beta", "gamma"}},
			"grelot: provider beta invalid: run grelot provider check on its file · provider gamma invalid: run grelot provider check on its file",
		},
		{"nothing to say", Status{Client: "v1.1.0"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.s.Line(); got != c.want {
				t.Errorf("Line() =\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

func TestStatus_LineIsOneSafeLine(t *testing.T) {
	s := Status{Server: "grelot: @a\x1b[2J · 1 unread\n · wake: down", Start: "run\rgrelot\u202ewatch", HooksLost: "re-trust\x1b[2J\n/hooks"}
	got := s.Line()
	if strings.ContainsAny(got, "\x1b\r\n\u202e") {
		t.Errorf("Line() = %q, want no escape, line break or bidi control", got)
	}
}

func TestFirstStart(t *testing.T) {
	set := providerSet(t, "alpha", `name: alpha
detect: {env: [ALPHA_ID]}
session: {env: ALPHA_ID}
doors:
  - {name: push, layer: 1, transport: http, url: "https://alpha.example/n", body: "{}", start: push start}
  - {name: watch, layer: 2, transport: stdout, start: watch start}
  - {name: queue, layer: 2, transport: exit, start: queue start}
`, "bare", "name: bare\ndetect: {env: [BARE_ID]}\nsession: {env: BARE_ID}\n")
	alpha, err := set.Get("alpha")
	if err != nil {
		t.Fatal(err)
	}
	bare, err := set.Get("bare")
	if err != nil {
		t.Fatal(err)
	}
	if got := FirstStart(alpha); got != "watch start" {
		t.Errorf("FirstStart(alpha) = %q, want the first layer-2 door's", got)
	}
	if got := FirstStart(bare); got != "" {
		t.Errorf("FirstStart(bare) = %q, want none", got)
	}
	if got := FirstStart(nil); got != "" {
		t.Errorf("FirstStart(nil) = %q, want none", got)
	}
}

func TestInvalid(t *testing.T) {
	set := providerSet(t,
		"alpha", "name: alpha\ndetect: {env: [ALPHA_ID]}\nsession: {env: ALPHA_ID}\n",
		"beta", "name: beta\ncolour: red\n",
		"gamma", "name: gamma\nextends: beta\n")
	if got := Invalid(set); !slices.Equal(got, []string{"beta", "gamma"}) {
		t.Errorf("Invalid = %v, want [beta gamma]", got)
	}
}
