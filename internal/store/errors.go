//go:build linux

package store

import (
	"errors"
	"time"

	"github.com/cplieger/go/core/errcode"
)

// Why a call is refused, each with the facts that come with it. Any error without such a
// code is of the library, and nobody's mistake.
const (
	Invalid       errcode.Code = "invalid"        // it cannot be right, whoever asks: Field, Problem, Most, Of
	NotRegistered errcode.Code = "not_registered" // the session has no name: Name, Ended and Until of the one it had, else Had
	TakenOver     errcode.Code = "taken"          // another session on its machine took its name: Name, Taken
	HasName       errcode.Code = "has_name"       // the session is an agent already: Name
	NameTaken     errcode.Code = "name_taken"     // Name has it, or had it until a while ago: Here, Seen, Free
	NameWaits     errcode.Code = "name_waits"     // the name waits for its agent: Here, Until
	// Name, or with none the same call, has a copy of another repository at Field.
	RepositoryTaken errcode.Code = "repository_taken"
	NoAgent         errcode.Code = "no_agent"        // nobody it names is there: Field
	NoItem          errcode.Code = "no_item"         // there is no such item, or none that the caller can read
	NotFollowed     errcode.Code = "not_followed"    // the agent does not follow this
	NotYours        errcode.Code = "not_yours"       // Name has it, or wrote it
	UsersWords      errcode.Code = "users_words"     // the user wrote what it says, and only they say it in other words
	NotTaken        errcode.Code = "not_taken"       // nobody has it
	HasOwner        errcode.Code = "someone_has_it"  // Name does, Since then. No message can wake it since Idle
	CannotRead      errcode.Code = "cannot_read"     // the agent it names could not read it: Field
	NoDocument      errcode.Code = "no_document"     // it is a message, and nobody can have it
	NoMessage       errcode.Code = "no_message"      // it is work, a document or a question
	NoWork          errcode.Code = "no_work"         // it is no work and no question
	WasClosed       errcode.Code = "closed"          // the question is closed
	Over            errcode.Code = "over"            // it has ended, and a line is left of it
	NobodyThere     errcode.Code = "nobody_there"    // nobody follows the place or works there
	NoVote          errcode.Code = "no_vote"         // there is nothing to choose
	NotAsked        errcode.Code = "not_asked"       // the one who answers was not asked
	NoChoice        errcode.Code = "no_choice"       // it can be only one of Choices, in Rows rows
	Idea            errcode.Code = "idea"            // nobody should take it yet
	Begun           errcode.Code = "begun"           // Name has begun it, or work in it, or without a Name the one who asks
	Finished        errcode.Code = "finished"        // Name finished it at Saved, or without a Name the last work in it did
	StillOpen       errcode.Code = "still_open"      // the work Items in it is unfinished
	AllFinished     errcode.Code = "all_finished"    // it is done with all the work in it, and has nothing to be taken again
	Circle          errcode.Code = "circle"          // work would wait for itself, along Items, or of a new tree along Parts
	Dropped         errcode.Code = "dropped"         // Name dropped it, at Saved
	TakenBack       errcode.Code = "taken_back"      // its author took it back
	HourOver        errcode.Code = "hour_over"       // it can no longer be changed
	Voted           errcode.Code = "voted"           // it is an answer with a choice to the question in Items, and stays as it is
	AnswerStays     errcode.Code = "answer_stays"    // it is an answer to a question, or holds one, and stays in that
	Newer           errcode.Code = "newer"           // Name has saved it since
	SearchTooSlow   errcode.Code = "search_too_slow" // it was ended before it had looked through all
	TooDeep         errcode.Code = "too_deep"        // nothing goes deeper than Most levels
	InItself        errcode.Code = "in_itself"       // it would lie in itself, or in what lies in it
	OtherReaders    errcode.Code = "other_readers"   // not exactly the same agents could read it there
	Restored        errcode.Code = "restored"        // the page or the wake is from before a backup was put back
)

// Facts are what whoever asked can be told. What is zero is not known, or has nothing
// to do with the refusal. Nothing in them repeats what the caller sent.
type Facts struct {
	Seen  time.Time // its last sign of life
	Idle  time.Time // since when no message can wake it
	Since time.Time // since when it has the item
	Free  time.Time // when others can have the name, unless its agent gives a sign
	Ended time.Time
	Until time.Time // until when its agent can come back to the name
	Taken time.Time
	Saved time.Time // when Name changed the item, or dropped it

	Field   string            // as the API names it
	Problem errcode.Code      // one of the field codes
	Of      errcode.RangeUnit // what Most counts, when it is larger than that
	Name    string
	Most    int
	Here    bool // on the caller's machine
}

// Error is a refusal. Nothing was saved.
type Error struct {
	Code errcode.Code
	Facts
	Had     []Had
	Choices []string
	Rows    int
	Items   []int64
	Parts   []string // the words of a tree, empty for the new item itself, and the numbers of what was there before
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

func refuse(code errcode.Code, f Facts) error { return &Error{Code: code, Facts: f} }

// within says of a refusal which part of the call it is about.
func within(err error, field string) error {
	if e, ok := errors.AsType[*Error](err); ok {
		e.Field = field
	}
	return err
}

func invalid(field string, p errcode.Code) error {
	return refuse(Invalid, Facts{Field: field, Problem: p})
}

func tooLong(field string, most int, of errcode.RangeUnit) error {
	return refuse(Invalid, Facts{Field: field, Problem: errcode.FieldRange, Most: most, Of: of})
}
