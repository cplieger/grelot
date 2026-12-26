package protopath

import (
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/safetext"
)

// A word is the path it stands for between two quotes, prints as it is, and
// no quote inside it ends it early.
func FuzzWord_carriesThePathWhole(f *testing.F) {
	for _, p := range []string{"/workspace/a b", "/workspace/o'reilly", "/workspace/o\u2019reilly", "/workspace/a\u202eb", "/workspace/a\xffb", ""} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		word, ok := Word(p)
		if !ok {
			if word != "" {
				t.Fatalf("Word(%q) = %q beside false", p, word)
			}
			return
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(word, "'"), "'")
		if len(word) != len(p)+2 || inner != p || strings.ContainsAny(inner, "'\u2018\u2019\u201a\u201b") || safetext.Line(word) != word {
			t.Fatalf("Word(%q) = %q, want the path whole between two quotes", p, word)
		}
	})
}
