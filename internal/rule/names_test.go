package rule_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/rule"
)

func TestNames(t *testing.T) {
	long := strings.Repeat("a", 48)
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"at the start":                       {"@bob can you look?", []string{"bob"}},
		"anywhere, once each, in order":      {"I think @eve knows. @bob too, and @eve again", []string{"eve", "bob"}},
		"before a full stop":                 {"This is for @bob.", []string{"bob"}},
		"in brackets and after a colon":      {"(@bob) cc:@eve", []string{"bob", "eve"}},
		"with a genitive":                    {"@bob's work", []string{"bob"}},
		"joined by a slash":                  {"@bob/@eve please", []string{"bob", "eve"}},
		"a helper":                           {"@bob/scout found it", []string{"bob/scout"}},
		"a path behind a name":               {"@bob/Some_File", []string{"bob"}},
		"the user":                           {"@user decides", []string{"user"}},
		"in bold":                            {"**@bob** look, and **@eve, look at this.**", []string{"bob", "eve"}},
		"written large":                      {"@Bob please", []string{"bob"}},
		"with a dash behind it":              {"@bob- you", []string{"bob"}},
		"48 letters":                         {"@" + long, []string{long}},
		"49 letters are no name":             {"@" + long + "a", nil},
		"one letter is no name":              {"@b", nil},
		"an underscore is no name":           {"@bob_x", nil},
		"without the sign":                   {"bob knows", nil},
		"a mail address":                     {"write to jo@bob.example", nil},
		"after a letter that is not a-z":     {"é@bob", nil},
		"a link":                             {"see https://example.org/@bob/12 there", nil},
		"in code":                            {"the decorator `@bob` and `` a ` @eve ``", nil},
		"in code over two lines":             {"the `call\n@bob` does it", nil},
		"behind code":                        {"`x` @bob", []string{"bob"}},
		"a tick that nothing closes":         {"the ` tick @bob", []string{"bob"}},
		"a tick closed after a paragraph":    {"the ` tick @bob\n\nand ` here", []string{"bob"}},
		"in a block of code":                 {"look:\n```go\n@bob\n```\n@eve", []string{"eve"}},
		"in a block of tildes":               {"~~~\n@bob\n~~~\n@eve", []string{"eve"}},
		"a shorter fence closes nothing":     {"````\n```\n@bob\n````\n@eve", []string{"eve"}},
		"a block that is never closed":       {"@eve\n```\n@bob", []string{"eve"}},
		"a fence with a word closes nothing": {"```\n@bob\n``` go\n@bob\n```\n@eve", []string{"eve"}},
		"longer ticks inside code":           {"`a ``@bob`` b` @eve", []string{"eve"}},
		"three ticks inside a line":          {"```x``` @bob", []string{"bob"}},
		"a quoted line":                      {"> @bob said so\n  > @bob again\n@eve agrees", []string{"eve"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := rule.Names(c.text); !slices.Equal(got, c.want) {
				t.Errorf("Names(%q) = %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{
		"grelot-owner": true, "a1": true, "7b": true, strings.Repeat("a", 48): true,
		"": false, "a": false, "-ab": false, "ab-": false, "Bob": false, "a b": false, "a/b": false, "ab\n": false, strings.Repeat("a", 49): false,
		"user": false, "all": false, "here": false, "everyone": false, "mine": false,
	} {
		if got := rule.ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %t, want %t", name, got, want)
		}
	}
}
