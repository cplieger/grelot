package rule

// MaxOptionBytes bounds a poll option key.
const MaxOptionBytes = 24

// ValidOption reports whether key is a poll option key: 1 to
// MaxOptionBytes bytes of A-Z, a-z, 0-9, '.', '_' and '-', starting with a
// letter or a digit. Keys compare by exact match.
func ValidOption(key string) bool {
	if key == "" || len(key) > MaxOptionBytes {
		return false
	}
	for i := range len(key) {
		c := key[i]
		alnum := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '.' && c != '_' && c != '-') {
			return false
		}
	}
	return true
}

// Ballot is one ballot's choice and whether it stands; a retracted or
// deleted ballot is not live.
type Ballot struct {
	Choice string
	Live   bool
}

// OptionCount is one option's count of live ballots.
type OptionCount struct {
	Option string
	Count  int
}

// Tally counts the live ballots by choice: one count per option in
// declared order, zeros included. A choice no option declares counts
// nowhere.
func Tally(options []string, ballots []Ballot) []OptionCount {
	out := make([]OptionCount, len(options))
	at := make(map[string]int, len(options))
	for i, o := range options {
		out[i].Option = o
		at[o] = i
	}
	for _, b := range ballots {
		if i, ok := at[b.Choice]; ok && b.Live {
			out[i].Count++
		}
	}
	return out
}

// PollOutcome is a closed poll's outcome.
type PollOutcome string

// The outcomes: one option has the most ballots, several share the most,
// or no ballot stands.
const (
	OutcomeWon  PollOutcome = "won"
	OutcomeTied PollOutcome = "tied"
	outcomeNone PollOutcome = "none"
)

// Values lists every PollOutcome, in the order the document does.
func (PollOutcome) Values() []string {
	return []string{string(OutcomeWon), string(OutcomeTied), string(outcomeNone)}
}

// PollResult is a closed poll's outcome and the options it names, in
// declared order; none names no option.
type PollResult struct {
	Outcome PollOutcome
	Options []string
}

// Result is the outcome of counts, a Tally's answer.
func Result(counts []OptionCount) PollResult {
	top := 0
	for _, c := range counts {
		top = max(top, c.Count)
	}
	r := PollResult{Outcome: outcomeNone, Options: []string{}}
	if top == 0 {
		return r
	}
	for _, c := range counts {
		if c.Count == top {
			r.Options = append(r.Options, c.Option)
		}
	}
	r.Outcome = OutcomeWon
	if len(r.Options) > 1 {
		r.Outcome = OutcomeTied
	}
	return r
}

// Reached reports whether a ballot that moves a poll's live ballot count
// from before to after brings it to target, the count that wakes the
// poll's author, when that wake was not sent yet. A target of 0 never
// fires.
func Reached(before, after, target int, notified bool) bool {
	return target > 0 && !notified && before < target && after >= target
}
