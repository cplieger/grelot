package rule

import (
	"slices"
	"strings"
	"testing"
)

func TestValidOption(t *testing.T) {
	for _, key := range []string{"A", "A2", "opt-1", "v1.2", "a_b", "9", strings.Repeat("x", 24)} {
		if !ValidOption(key) {
			t.Errorf("ValidOption(%q) = false; want true", key)
		}
	}
	for _, key := range []string{"", "-a", ".a", "_a", "é", "a b", "a,b", strings.Repeat("x", 25)} {
		if ValidOption(key) {
			t.Errorf("ValidOption(%q) = true; want false", key)
		}
	}
}

func TestTallyAndResult(t *testing.T) {
	options := []string{"A", "B", "C"}
	for _, tc := range []struct {
		name    string
		ballots []Ballot
		counts  []OptionCount
		result  PollResult
	}{
		{
			name:    "a tie over a retracted ballot",
			ballots: []Ballot{{Choice: "A", Live: true}, {Choice: "B", Live: true}, {Choice: "A"}},
			counts:  []OptionCount{{"A", 1}, {"B", 1}, {"C", 0}},
			result:  PollResult{Outcome: OutcomeTied, Options: []string{"A", "B"}},
		},
		{
			name:    "one option ahead",
			ballots: []Ballot{{Choice: "C", Live: true}, {Choice: "C", Live: true}, {Choice: "A", Live: true}},
			counts:  []OptionCount{{"A", 1}, {"B", 0}, {"C", 2}},
			result:  PollResult{Outcome: OutcomeWon, Options: []string{"C"}},
		},
		{
			name:    "a tie names its options in declared order",
			ballots: []Ballot{{Choice: "C", Live: true}, {Choice: "A", Live: true}},
			counts:  []OptionCount{{"A", 1}, {"B", 0}, {"C", 1}},
			result:  PollResult{Outcome: OutcomeTied, Options: []string{"A", "C"}},
		},
		{
			name:    "no live ballot",
			ballots: []Ballot{{Choice: "B"}},
			counts:  []OptionCount{{"A", 0}, {"B", 0}, {"C", 0}},
			result:  PollResult{Outcome: OutcomeNone, Options: []string{}},
		},
		{
			name:   "no ballot at all",
			counts: []OptionCount{{"A", 0}, {"B", 0}, {"C", 0}},
			result: PollResult{Outcome: OutcomeNone, Options: []string{}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts := Tally(options, tc.ballots)
			if !slices.Equal(counts, tc.counts) {
				t.Errorf("Tally = %v; want %v", counts, tc.counts)
			}
			r := Result(counts)
			if r.Outcome != tc.result.Outcome || r.Options == nil || !slices.Equal(r.Options, tc.result.Options) {
				t.Errorf("Result = %+v; want %+v", r, tc.result)
			}
		})
	}
}

func TestReached(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		before, after, target int
		notified, want        bool
	}{
		{name: "the ballot that reaches the count", before: 4, after: 5, target: 5, want: true},
		{name: "already told", before: 4, after: 5, target: 5, notified: true},
		{name: "one short", before: 3, after: 4, target: 5},
		{name: "past the count", before: 5, after: 6, target: 5},
		{name: "a retract dropping below it", before: 5, after: 4, target: 5},
		{name: "a count of one", before: 0, after: 1, target: 1, want: true},
		{name: "no count set", before: 0, after: 1, target: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Reached(tc.before, tc.after, tc.target, tc.notified); got != tc.want {
				t.Errorf("Reached(%d, %d, %d, %v) = %v; want %v", tc.before, tc.after, tc.target, tc.notified, got, tc.want)
			}
		})
	}
}

func TestPollOutcomeValues(t *testing.T) {
	if got, want := PollOutcome("").Values(), []string{"won", "tied", "none"}; !slices.Equal(got, want) {
		t.Errorf("Values() = %q; want %q", got, want)
	}
}
