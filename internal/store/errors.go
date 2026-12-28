//go:build linux

package store

import "time"

// Code says why a call is refused. Any error without one is of the library, and
// nobody's mistake.
type Code string

// The codes, each with the facts that come with it.
const (
	Invalid       Code = "invalid"        // it cannot be right, whoever asks: Field, Problem, Most, Of
	NotRegistered Code = "not_registered" // the session has no name: Name, Ended and Until of the one it had, else Had
	TakenOver     Code = "taken"          // another session on its machine took its name: Name, Taken
	HasName       Code = "has_name"       // the session is an agent already: Name
	NameTaken     Code = "name_taken"     // Name has it, or had it until a while ago: Here, Seen, Free
	NameWaits     Code = "name_waits"     // the name waits for its agent: Here, Until
	// Name works in a copy of another repository at Path.
	RepositoryTaken Code = "repository_taken"
	NoAgent         Code = "no_agent"     // nobody it names is there: Field
	NoItem          Code = "no_item"      // there is no such item, or none that the caller can read
	NotFollowed     Code = "not_followed" // the agent does not follow this
	NotYours        Code = "not_yours"    // somebody else wrote it
	NoMessage       Code = "no_message"   // it is work, or a document
	TakenBack       Code = "taken_back"   // its author took it back
	HourOver        Code = "hour_over"    // it can no longer be changed
	Newer           Code = "newer"        // Name has saved it since
	TooDeep         Code = "too_deep"     // nothing goes deeper than Most levels
	Restored        Code = "restored"     // the page or the wake is from before a backup was put back
)

// Problem is what is wrong with a field, in the words of an API's field errors.
type Problem string

// The problems.
const (
	Required  Problem = "required"
	Malformed Problem = "malformed"
	Unknown   Problem = "unknown"   // it is not taken here
	Duplicate Problem = "duplicate" // it says once more what another field has said
	Range     Problem = "range"     // it is larger than Most, counted in Of
)

// Facts are what whoever asked can be told. What is zero is not known, or has nothing
// to do with the refusal. Nothing in them repeats what the caller sent.
type Facts struct {
	Seen  time.Time // its last sign of life
	Free  time.Time // when others can have the name, unless its agent gives a sign
	Ended time.Time
	Until time.Time // until when its agent can come back to the name
	Taken time.Time

	Field   string // as the API names it
	Problem Problem
	Of      string // characters or bytes
	Name    string
	Path    string
	Most    int
	Here    bool // on the caller's machine
}

// Error is a refusal. Nothing was saved.
type Error struct {
	Code Code
	Facts
	Had []Had
}

// Had is a name that a new session can take back: its agent had this tool on this
// machine, and its session is gone.
type Had struct {
	Name   string
	Copies []string // the working copies it was in
}

func (e *Error) Error() string {
	if e.Field == "" {
		return "store: " + string(e.Code)
	}
	return "store: " + string(e.Code) + ": " + e.Field + " " + string(e.Problem)
}

func refuse(code Code, f Facts) error { return &Error{Code: code, Facts: f} }

func invalid(field string, p Problem) error { return refuse(Invalid, Facts{Field: field, Problem: p}) }

func tooLong(field string, most int, of string) error {
	return refuse(Invalid, Facts{Field: field, Problem: Range, Most: most, Of: of})
}
