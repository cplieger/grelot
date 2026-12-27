package rule_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/rule"
)

// Whatever stands in a text: each name found can be written, stands in the text
// with its sign, comes once, and a text that quotes all of it names nobody.
func FuzzNames_quotedNamesNobody(f *testing.F) {
	for _, s := range []string{"@bob", "`@bob`", "```\n@bob\n```", "> @bob", "@bob/scout @bob/@eve", "a@b.c https://x/@y", "``` ` `` @bob", "@bob\r\n@eve\u2028@joe", "\xff@bob"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		names := rule.Names(text)
		for i, n := range names {
			parent, _, _ := strings.Cut(n, "/")
			if parent != "user" && !rule.ValidName(parent) {
				if !slices.Contains([]string{"all", "here", "everyone", "mine"}, parent) {
					t.Fatalf("%q is no name", n)
				}
			}
			if !strings.Contains(strings.ToLower(text), "@"+n) {
				t.Fatalf("%q does not stand in the text", n)
			}
			if slices.Contains(names[:i], n) {
				t.Fatalf("%q comes twice", n)
			}
		}
		quoted := "> " + strings.ReplaceAll(text, "\n", "\n> ")
		if got := rule.Names(quoted); len(got) > 0 {
			t.Fatalf("a quoted text names %q", got)
		}
	})
}
