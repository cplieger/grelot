package client

// Nudge is a standing wait's answer: the signal line's seq and the count
// of new messages.
type Nudge struct {
	Seq   uint64 `json:"seq"`
	Count int    `json:"count"`
}
