package cli

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/wire"
)

// newRun is a command without a server.
func newRun(t *testing.T, command string) *run {
	t.Helper()
	r := &run{Env: &Env{Now: time.Now, ConfigDir: t.TempDir(), Getwd: func() (string, error) { return t.TempDir(), nil }}, cfg: &client.Config{Server: "https://g.example"}, command: command}
	r.learnt("/workspace") // or it asks a server that is not there
	return r
}

// "One table from code to words, and a test that no code of the API is missing in it."
func TestSentences_everyCode(t *testing.T) {
	doc, err := os.ReadFile("../../docs/api-reference.md")
	if err != nil {
		t.Fatal(err)
	}
	_, errors, _ := strings.Cut(string(doc), "\n## Errors\n")
	errors, _, _ = strings.Cut(errors, "\n## ")
	codes := regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\|").FindAllStringSubmatch(errors, -1)
	if len(codes) < 50 {
		t.Fatalf("the reference has %d codes", len(codes))
	}
	known := map[string]bool{}
	aboutASignIn := regexp.MustCompile("^(auth|address|factors|reach|certificate)_") // or its settings, that no key ever hears
	ofAKey := []string{"auth_required", "auth_key_invalid", "auth_https_required", "auth_right_required", "auth_mixed_credentials"}
	for _, m := range codes {
		known[m[1]] = true
		if aboutASignIn.MatchString(m[1]) && !slices.Contains(ofAKey, m[1]) {
			continue
		}
		entry, ok := sentences[m[1]]
		if !ok {
			t.Errorf("%s has no words", m[1])
			continue
		}
		for _, no := range refusals(m[1]) {
			for _, command := range []string{cmdPost, "set"} {
				r := newRun(t, command)
				r.asked = asked{item: 12, name: "ann", names: []string{"ann"}, spot: "/workspace/x", paths: []placement{{remote: "github.com/o/x"}}}
				words := r.say(entry, no)
				if words == "" || strings.ContainsAny(words, "{}") && !strings.Contains(words, `"repos"`) || strings.Contains(words, "%!") || strings.HasSuffix(words, ".") || strings.Contains(words, "\n") {
					t.Errorf("%s: %q: want one line without a full stop at its end", m[1], words)
				}
				checkSafe(t, m[1], spans(words))
			}
		}
	}
	for code := range sentences {
		if !known[code] {
			t.Errorf("%s has words, and the API has no such code", code)
		}
	}
}

// A refusal behind a try that may have arrived never says that nothing was saved, and names the
// command that shows it, once.
func TestFail_mayBeSaved(t *testing.T) {
	for code := range sentences {
		for _, no := range refusals(code) {
			no.Sent = true
			for command, look := range map[string]string{cmdPost: "`grelot show mine`", "drop": "`grelot show 12`"} {
				var said strings.Builder
				r := newRun(t, command)
				r.errs, r.asked = &printer{w: &said}, asked{item: 12, doubt: "Nobody knows: " + look}
				if got := r.fail(no); got != exitFailed || strings.Count(said.String(), look) != 1 || strings.Contains(said.String(), "nothing was saved") || strings.Contains(said.String(), "nothing was changed") || strings.Contains(said.String(), "Try again") {
					t.Errorf("%s: %q", code, said.String())
				}
			}
		}
	}
}

// A code that has no words is not printed: nobody knows who made it up.
func TestFail_codeNobodyKnows(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		var said strings.Builder
		r := newRun(t, "who")
		r.out, r.errs, r.asJSON = &printer{w: &said}, &printer{w: &said}, asJSON
		r.fail(&client.RefusedError{Code: "made_up", Status: 400, Body: []byte(`{"code":"made_up","more":"made_up"}`)})
		if strings.Contains(said.String(), "made_up") || !strings.Contains(said.String(), "grelot update") {
			t.Errorf("it says %s", said.String())
		}
	}
}

// refusals are the forms in which a code can come.
func refusals(code string) []*client.RefusedError {
	now := time.Now()
	none := &client.RefusedError{Code: code}
	full := &client.RefusedError{Code: code, Reason: "helper", Facts: wire.Facts{Name: "eve", Here: true, SeenAt: &now, FreeAt: &now, EndedAt: &now, Until: &now, TakenAt: &now, SavedAt: &now, Most: 8, Rows: 4, Choices: []string{"yes", "no"}}}
	other := &client.RefusedError{Code: code, Facts: wire.Facts{Name: "ann", SeenAt: &now, FreeAt: &now, Had: []wire.Had{{Name: "old"}}}}
	had := &client.RefusedError{Code: code, Facts: wire.Facts{Had: []wire.Had{{Name: "old", Copies: []string{"c"}}}}}
	here := &client.RefusedError{Code: code, Facts: wire.Facts{Name: "ann", Here: true}}
	for _, r := range []*client.RefusedError{full, had} {
		most := int64(200)
		r.Fields = []client.Field{{Path: "paths[0].path", Code: "range"}, {Path: "title", Code: "required"}, {Path: "to[0]", Code: "unknown"}, {Path: "name", Code: "malformed"}}
		r.Fields[0].Range = &struct {
			Max *int64 `json:"max"`
			Of  string `json:"of"`
		}{Max: &most, Of: "characters"}
	}
	return []*client.RefusedError{none, full, other, had, here}
}

func TestStands(t *testing.T) {
	since := time.Now().Add(-14 * time.Minute)
	door := &provider.Provider{Name: "alpha", Doors: []provider.Door{{Transport: provider.TransportHTTP}, {Transport: provider.TransportExit, Start: "run `grelot watch`"}}}
	for name, c := range map[string]struct {
		status wire.Status
		prov   *provider.Provider
		says   []string
	}{
		"nothing new":                      {wire.Status{Name: "ann"}, door, []string{"grelot: @ann · nothing new · you can be woken"}},
		"some of it wakes":                 {wire.Status{Name: "ann", New: 5, Waking: 2}, door, []string{"5 new, 2 of them wake you: `grelot inbox`"}},
		"a question":                       {wire.Status{Name: "ann", Questions: 1}, door, []string{"· nothing new · 1 question waits for your answer: `grelot show mine` · you can be woken"}},
		"questions":                        {wire.Status{Name: "ann", Questions: 2}, door, []string{"· 2 questions wait for your answer: `grelot show mine` ·"}},
		"none of it wakes":                 {wire.Status{Name: "ann", New: 5}, door, []string{"· 5 new: `grelot inbox` ·"}},
		"idle":                             {wire.Status{Name: "ann", IdleSince: &since}, door, []string{"no message can wake you since ", "(14 minutes)", "Start your watcher: run `grelot watch`"}},
		"a tool without a way to be woken": {wire.Status{Name: "ann", IdleSince: &since}, &provider.Provider{Name: "beta"}, []string{"Wait for one with `grelot inbox --wait=10m`"}},
		"an old description":               {wire.Status{Name: "ann", Asks: []wire.Ask{wire.AskDescription, "something-new"}}, door, []string{"is it still true what you say you do?", "`grelot set --desc='no change'`"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRun(t, "who")
			r.prov = c.prov
			got := r.stands(&c.status)
			rest := got
			for _, s := range c.says {
				_, behind, found := strings.Cut(rest, s)
				if !found {
					t.Fatalf("%q lacks %q", got, s)
				}
				rest = behind
			}
			checkSafe(t, name, spans(got))
		})
	}
	helper := newRun(t, "who")
	if got := helper.stands(&wire.Status{Name: "ann/scout", IdleSince: &since}); got != "grelot: @ann/scout · nothing new" {
		t.Errorf("a helper hears %q", got)
	}
}

func TestSince(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	r := &run{Env: &Env{Now: func() time.Time { return now }}}
	for d, want := range map[time.Duration]string{
		20 * time.Second: "just now", time.Minute: "1 minute", 90 * time.Minute: "90 minutes", 5 * time.Hour: "5 hours", 50 * time.Hour: "2 days", -time.Hour: "just now",
	} {
		if got := r.since(now.Add(-d)); !strings.HasSuffix(got, "("+want+")") {
			t.Errorf("%v ago is %q, want %q", d, got, want)
		}
	}
}

// "Who can never read it any more does not stand under 'not yet read by', but as gone."
func TestReaders(t *testing.T) {
	r, out := newRun(t, "show"), &strings.Builder{}
	r.out = &printer{w: out}
	r.readers([]wire.Reader{{Name: "ann", ReadAt: new(time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)), Gone: true}, {Name: "eve"}, {Name: "joe", Gone: true}})
	if want := "Read by @ann (2026-12-30 09:00 UTC).\nNot yet read by @eve.\nGone for good without reading it: @joe.\n"; out.String() != want {
		t.Errorf("it says\n%swant\n%s", out, want)
	}
}
