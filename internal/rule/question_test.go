package rule_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// "`--choice=yes` for all of them, or `--choice="1 yes, 2 no, 4 yes"`." "A choice or a row that does not exist is refused."
func TestChoose(t *testing.T) {
	yesNo, days := []string{"yes", "no"}, []string{"1 day", "2 days", "2"}
	for name, c := range map[string]struct {
		said    string
		choices []string
		rows    int
		want    []string // nil for a refusal
	}{
		"one row":                            {"yes", yesNo, 1, []string{"yes"}},
		"all rows":                           {" no ", yesNo, 3, []string{"no", "no", "no"}},
		"some rows, in any order":            {"4 yes, 2 no,1  yes", yesNo, 4, []string{"yes", "no", "", "yes"}},
		"a choice that looks like a row":     {"2 days", days, 3, []string{"2 days", "2 days", "2 days"}},
		"rows of choices that look like one": {"1 2 days, 2 2, 3 1 day", days, 3, []string{"2 days", "2", "1 day"}},
		"a choice that is not there":         {"maybe", yesNo, 1, nil},
		"one of them is not there":           {"1 yes, 2 maybe", yesNo, 2, nil},
		"a row that is not there":            {"1 yes, 5 no", yesNo, 4, nil},
		"row 0":                              {"0 yes", yesNo, 4, nil},
		"a row twice":                        {"1 yes, 1 no", yesNo, 4, nil},
		"nothing":                            {"", yesNo, 4, nil},
		"a row without a choice":             {"1", yesNo, 4, nil},
		"a comma too many":                   {"1 yes,", yesNo, 4, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := rule.Choose(c.said, c.choices, c.rows)
			if ok != (c.want != nil) || ok && !slices.Equal(got, c.want) {
				t.Errorf("Choose(%q) = %q, %t, want %q", c.said, got, ok, c.want)
			}
		})
	}
}

func FuzzChoose(f *testing.F) {
	for _, said := range []string{"yes", "1 yes, 2 no", "3 maybe", ",,", "9999999999999999999 yes"} {
		f.Add(said)
	}
	f.Fuzz(func(t *testing.T, said string) {
		got, ok := rule.Choose(said, []string{"yes", "no"}, 4)
		if !ok {
			return
		}
		if len(got) != 4 || !slices.ContainsFunc(got, func(c string) bool { return c != "" }) || slices.ContainsFunc(got, func(c string) bool { return c != "" && c != "yes" && c != "no" }) {
			t.Errorf("Choose(%q) = %q", said, got)
		}
	})
}

// "For agents once when all have answered, once at the number of `--closes`, once at the end; never twice for one moment."
func TestAsked(t *testing.T) {
	end := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	long := end.Add(-time.Hour)
	for name, c := range map[string]struct {
		before int
		asked  rule.Asked
		want   rule.Why
	}{
		"one of three":                       {0, rule.Asked{All: 3, Answers: 1}, ""},
		"the last":                           {2, rule.Asked{All: 3, Answers: 3}, rule.AllAnswered},
		"one of them says something else":    {3, rule.Asked{All: 3, Answers: 3}, ""},
		"the number":                         {1, rule.Asked{All: 3, Answers: 2, Enough: 2}, rule.EnoughAnswered},
		"the number, and it is the last":     {2, rule.Asked{All: 3, Answers: 3, Enough: 3}, rule.AllAnswered},
		"behind the number":                  {2, rule.Asked{All: 4, Answers: 3, Enough: 2, ToldEnough: long}, ""},
		"an answer of the last is gone":      {3, rule.Asked{All: 3, Answers: 2, Enough: 2}, ""},
		"the number again with another word": {2, rule.Asked{All: 4, Answers: 2, Enough: 2}, ""},
		"the last comes back":                {2, rule.Asked{All: 3, Answers: 3, ToldAll: long}, ""},
		"the number comes back":              {1, rule.Asked{All: 3, Answers: 2, Enough: 2, ToldEnough: long}, ""},
		"the number after all":               {1, rule.Asked{All: 3, Answers: 2, Enough: 2, ToldAll: long}, ""},
		"all after the number":               {2, rule.Asked{All: 3, Answers: 3, Enough: 2, ToldEnough: long}, rule.AllAnswered},
		"behind a number given since":        {2, rule.Asked{All: 4, Answers: 3, Enough: 2}, rule.EnoughAnswered},
	} {
		if got := c.asked.News(c.before); got != c.want {
			t.Errorf("%s: News() = %q, want %q", name, got, c.want)
		}
	}
	for name, c := range map[string]struct {
		asked rule.Asked
		want  bool
	}{
		"half a minute before that all have answered": {rule.Asked{Closes: end, ToldAll: end.Add(-30 * time.Second)}, true},
		"a minute before":                 {rule.Asked{Closes: end, ToldAll: end.Add(-time.Minute)}, false},
		"half a minute before the number": {rule.Asked{Closes: end, ToldAll: time.Time{}, ToldEnough: end.Add(-30 * time.Second)}, true},
		"nothing":                         {rule.Asked{Closes: end}, false},
	} {
		if got := c.asked.JustTold(); got != c.want {
			t.Errorf("%s: JustTold() = %t, want %t", name, got, c.want)
		}
	}
}
