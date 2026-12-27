//go:build linux

package store

import "fmt"

// Kind says what is wrong with a call that is refused.
type Kind int

// The kinds. Any other error is one of the library, and nobody's mistake.
const (
	Invalid  Kind = iota + 1 // it cannot be right, whoever asks
	NotFound                 // there is no such item, agent or follow, or none that the caller can read
	Taken                    // the name belongs to somebody else
	NoName                   // the caller has no name, or not any more
	NotYours                 // only somebody else can do this
	TooLate                  // the time for it is over
)

// Error is a refusal. Nothing was saved. Msg is for the one who asked.
type Error struct {
	Msg  string
	Kind Kind
}

func (e *Error) Error() string { return e.Msg }

func refuse(kind Kind, format string, args ...any) error {
	return &Error{Kind: kind, Msg: fmt.Sprintf(format, args...)}
}
