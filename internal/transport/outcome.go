package transport

// Outcome is what one delivery through a door came to.
type Outcome int

// The outcomes. Gone is a give up the door's receiver named as a session it
// no longer has.
const (
	Accepted Outcome = iota + 1
	RetryLater
	GiveUp
	Gone
)
