package rule

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestOpeningNames(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{name: "no name", body: "release notes", want: nil},
		{name: "an empty body", body: "", want: nil},
		{name: "everyone", body: "@all: release", want: []string{"all"}},
		{name: "spaces commas and and", body: "@ada, @cy-dev and @ada/review look", want: []string{"ada", "cy-dev", "ada/review"}},
		{name: "a colon ends the run", body: "@ada: @bob", want: []string{"ada"}},
		{name: "another token ends the run", body: "@ada see @bob", want: []string{"ada"}},
		{name: "a repeat is listed once", body: "@ada @ada", want: []string{"ada"}},
		{name: "and before any name", body: "and @ada", want: nil},
		{name: "a quoted name", body: "> @ada", want: nil},
		{name: "a name that is no name", body: "@Ada", want: nil},
		{name: "a one-letter name", body: "@a", want: nil},
		{name: "a newline separates", body: "@ada\n@bob\nhi", want: []string{"ada", "bob"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OpeningNames(tc.body); !slices.Equal(got, tc.want) {
				t.Errorf("OpeningNames(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
	t.Run("at most a hundred", func(t *testing.T) {
		var b strings.Builder
		for i := range 120 {
			b.WriteString("@n" + strconv.Itoa(i) + " ")
		}
		if got := OpeningNames(b.String()); len(got) != 100 || got[99] != "n99" {
			t.Errorf("OpeningNames over 120 names = %d names, want the first 100", len(got))
		}
	})
}
