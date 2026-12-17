// Package ids is grelot's identifier vocabulary: the ids, names and paths
// its records reference one another by. The owner packages share these
// types; internal/wire declares the bounded copies its request rows bind,
// and the server converts between the two.
package ids

import "strconv"

// Max is the largest id grelot issues, the largest integer a JSON number
// holds exactly (RFC 8259 section 6).
const Max = 1<<53 - 1

// Identity is an identity's id: everything grelot stores about an
// identity is keyed by it, never by its name.
type Identity int64

// Generation is an identity's generation, which a move to another
// session advances: a take-over or a revive by name.
type Generation int64

// Task is a task's id; the CLI shows it as T<id>.
type Task int64

// Project is a project's id.
type Project int64

// Thread is a thread's id.
type Thread int64

// Reservation is a reservation's id.
type Reservation int64

// Notice is a removal notice's id; it orders an identity's notices.
type Notice int64

// Message is a message's id.
type Message int64

// Range is the ids grelot issues.
func (Message) Range() (lo, hi int64) { return 1, Max }

// Root is the id of a root a comment or a follow names: a task's number,
// or a post's or poll's id.
type Root int64

// Range is the ids grelot issues.
func (Root) Range() (lo, hi int64) { return 1, Max }

// MessageKind is what a message is: posts and announcements are numbered
// apart, so both can hold id 7, while a poll takes its id from the posts'
// sequence wherever it is posted.
type MessageKind string

// The message kinds.
const (
	MessagePost         MessageKind = "post"
	MessageAnnouncement MessageKind = "announcement"
	MessagePoll         MessageKind = "poll"
)

// Values is the message kinds.
func (MessageKind) Values() []string {
	return []string{string(MessagePost), string(MessageAnnouncement), string(MessagePoll)}
}

// MessageRef names one removable message by its kind and its id.
type MessageRef struct {
	Kind MessageKind `json:"kind"`
	ID   Message     `json:"id"`
}

// String is r as the CLI and the log name it: post:7, announcement:7 or
// poll:7.
func (r MessageRef) String() string {
	return string(r.Kind) + ":" + strconv.FormatInt(int64(r.ID), 10)
}

// Name is an identity's name.
type Name string

// Handle is a delegate's handle, <name>/<label>.
type Handle string

// WorkPath is a canonical path: absolute, clean, with no "..".
type WorkPath string
