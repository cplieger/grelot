package transport

// Outcome is what one delivery through a door came to.
type Outcome int

// The outcomes.
const (
	accepted Outcome = iota + 1
	retryLater
	giveUp
)
