// Package wire holds grelot's API vocabulary: the identity headers and the
// bounded id and text types its table rows declare, so wiregen writes each
// bound into the document and httpwire's binder refuses a value past it at
// decode. It imports no other grelot package.
package wire

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"
)

// The headers grelot's client sends beside httpwire's own: its version,
// and the identity headers the server's guard step reads raw, no row
// declaring them until the wiregen tag that writes row Headers is pinned.
// HeaderSelf is SelfOn or absent.
const (
	HeaderVersion = "Grelot-Version"
	HeaderSession = "Grelot-Session"
	HeaderAs      = "Grelot-As"
	HeaderSelf    = "Grelot-Self"
	SelfOn        = "true"
)

// MaxID is the largest id grelot issues, the largest integer a JSON number
// holds exactly (RFC 8259 section 6).
const MaxID = 1<<53 - 1

// NotAgent is the line for a name that matches no identity, which the
// server answers and the CLI prints for a post's unmatched names.
func NotAgent(name Name) string {
	return "@" + string(name) + " is not an agent: grelot who lists every agent"
}

// MessageID is a message's id, 1 to MaxID.
type MessageID uint64

// MessageKind is the sequence a message's id is drawn from: posts and
// announcements are numbered apart, so both can hold id 7.
type MessageKind string

// The message kinds.
const (
	MessagePost         MessageKind = "post"
	MessageAnnouncement MessageKind = "announcement"
)

// MessageRef names one removable message by its kind and its id.
type MessageRef struct {
	Kind MessageKind `json:"kind"`
	ID   MessageID   `json:"id"`
}

// String is r as the CLI and the log name it, post:7 or announcement:7.
func (r MessageRef) String() string {
	return string(r.Kind) + ":" + strconv.FormatUint(uint64(r.ID), 10)
}

// ThreadID is a thread's id, 1 to MaxID.
type ThreadID uint64

// ReservationID is a reservation's id, 1 to MaxID.
type ReservationID uint64

// ProjectID is a project's id, 1 to MaxID.
type ProjectID uint64

// TaskID is a task's id, 1 to MaxID; the CLI shows it as T<id>.
type TaskID uint64

// IdentityID is an identity's id, 1 to MaxID: everything grelot stores
// about an identity is keyed by it, never by its name.
type IdentityID uint64

// Range is the ids the server takes.
func (MessageID) Range() (lo, hi int64) { return 1, MaxID }

// Range is the ids the server takes.
func (ThreadID) Range() (lo, hi int64) { return 1, MaxID }

// Range is the ids the server takes.
func (ReservationID) Range() (lo, hi int64) { return 1, MaxID }

// Range is the ids the server takes.
func (ProjectID) Range() (lo, hi int64) { return 1, MaxID }

// Range is the ids the server takes.
func (TaskID) Range() (lo, hi int64) { return 1, MaxID }

// Range is the ids the server takes.
func (IdentityID) Range() (lo, hi int64) { return 1, MaxID }

// MaxByMS bounds a read receipt's deadline at the longest history
// retention, past which the message it asks about is gone.
const (
	MaxByMS = 90 * 24 * 60 * 60 * 1000
	MaxBy   = MaxByMS * time.Millisecond
)

// ByMS is how long a post asks its readers to confirm within; a post
// asking none leaves it out.
type ByMS int64

// Range is the deadlines the server takes.
func (ByMS) Range() (lo, hi int64) { return 1, MaxByMS }

// The byte bounds of grelot's text values.
const (
	// MaxNameBytes is a name's 48 characters, all ASCII.
	MaxNameBytes = 48
	// MaxHandleBytes is a delegate's handle, <name>/<label>.
	MaxHandleBytes = 2*MaxNameBytes + 1
	MaxPathBytes   = 1024
)

// Name is an identity's name.
type Name string

// MaxBytes is the length the server takes.
func (Name) MaxBytes() int { return MaxNameBytes }

// Handle is a delegate's handle, which Grelot-As names.
type Handle string

// MaxBytes is the length the server takes.
func (Handle) MaxBytes() int { return MaxHandleBytes }

// WorkPath is a canonical path: absolute, clean, with no "..".
type WorkPath string

// MaxBytes is the length the server takes.
func (WorkPath) MaxBytes() int { return MaxPathBytes }

// The byte bounds of free text, each a character limit at four bytes per
// character, the most UTF-8 spends on one (RFC 3629 section 3).
const (
	MaxSubjectBytes = 120 * 4
	MaxReasonBytes  = 280 * 4
	MaxNoteBytes    = 280 * 4
	MaxTitleBytes   = 200 * 4
	MaxTextBytes    = 48 << 10
)

// MaxPostBytes is a post body's bound, the most the secret match takes
// whole, so no post is judged on a cut text.
const MaxPostBytes = 64 << 10

// PostText is a post's body.
type PostText string

// MaxBytes is the length the server takes.
func (PostText) MaxBytes() int { return MaxPostBytes }

// Subject is a post's one-line subject.
type Subject string

// MaxBytes is the length the server takes.
func (Subject) MaxBytes() int { return MaxSubjectBytes }

// Reason is why a reservation is held.
type Reason string

// MaxBytes is the length the server takes.
func (Reason) MaxBytes() int { return MaxReasonBytes }

// Note is a closed task's one-line note.
type Note string

// MaxBytes is the length the server takes.
func (Note) MaxBytes() int { return MaxNoteBytes }

// Title is a task's or a project's one-line title.
type Title string

// MaxBytes is the length the server takes.
func (Title) MaxBytes() int { return MaxTitleBytes }

// Text is a post's, a task's or a project's body.
type Text string

// MaxBytes is the length the server takes.
func (Text) MaxBytes() int { return MaxTextBytes }

// The bounds of a reservation's or a delegate link's time to live. The
// upper one is an identity's longest lease: a reservation ends with its
// holder's, and a link's deadline is a lease.
const (
	MinTTLMS = 60 * 1000
	MaxTTLMS = 24 * 60 * 60 * 1000
)

// TTLMS is a reservation's or a delegate link's time to live in milliseconds.
type TTLMS int64

// Range is the times to live the server takes.
func (TTLMS) Range() (lo, hi int64) { return MinTTLMS, MaxTTLMS }

// Names is the names a post wakes or asks to confirm their read, one or
// more, so an empty list is refused at decode.
type Names []Name

// Count is the lengths the server takes.
func (Names) Count() (lo, hi int) { return 1, 100 }

// WorkPaths is a holders query's paths, sent once per path.
type WorkPaths []WorkPath

// MaxItems is the paths one query names.
func (WorkPaths) MaxItems() int { return 256 }

// Refs is a task's references, such as links or file paths.
type Refs []Ref

// Count is the lengths the server takes.
func (Refs) Count() (lo, hi int) { return 0, 64 }

// Ref is one task reference.
type Ref string

// MaxBytes is the length the server takes.
func (Ref) MaxBytes() int { return MaxPathBytes }

// ProjectPaths is the paths a project spans, one or more.
type ProjectPaths []WorkPath

// Count is the lengths the server takes.
func (ProjectPaths) Count() (lo, hi int) { return 1, 256 }

// StaleMS is how long a task has gone unwritten, in milliseconds.
type StaleMS int64

// Range is the ages the server takes.
func (StaleMS) Range() (lo, hi int64) { return 1, MaxByMS }

// Generation is an identity's generation, which a revive of its name moves.
type Generation uint64

// Range is the generations the server takes.
func (Generation) Range() (lo, hi int64) { return 1, MaxID }

// KeyID is a machine key's id as access answers it.
type KeyID string

// MaxBytes is the length the server takes.
func (KeyID) MaxBytes() int { return 20 }

// Link is a delegate link's secret.
type Link string

// MaxBytes is the length the server takes.
func (Link) MaxBytes() int { return 128 }

// PageToken is an inbox page's sealed token as the ack carries it back.
type PageToken string

// MaxBytes is the length httpwire's sealed handles take, its Cursor bound.
func (PageToken) MaxBytes() int { return 1416 }

// Paths is a registration's paths.
type Paths []WorkPath

// Count is the lengths the server takes.
func (Paths) Count() (lo, hi int) { return 0, 256 }

// The bounds of a held wait.
const (
	MinWaitMS = 1000
	MaxWaitMS = 10 * 60 * 1000
)

// WaitMS is how long a held wait may hold, in milliseconds.
type WaitMS int64

// Range is the holds the server takes.
func (WaitMS) Range() (lo, hi int64) { return MinWaitMS, MaxWaitMS }

// Proc names a CLI process, for GET /api/v1/me's take-over hint.
type Proc string

// MaxBytes is the length the server takes.
func (Proc) MaxBytes() int { return 512 }

// AgentID is the id a host gives a subagent inside a session.
type AgentID string

// MaxBytes is the length the server takes.
func (AgentID) MaxBytes() int { return 256 }

// PlaceID is a machine, environment, checkout or remote value a client
// sends about where it runs: a kind prefix and a keyed hash, never a raw
// value.
type PlaceID string

// MaxBytes is the length the server takes.
func (PlaceID) MaxBytes() int { return 128 }

// Checkout is the working tree of the repo whose canonical root is Repo:
// ID its checkout id, Remote the hash of its remote's key.
type Checkout struct {
	Repo   WorkPath `json:"repo"`
	ID     PlaceID  `json:"id"`
	Remote PlaceID  `json:"remote"`
}

// Checkouts is a session's checkouts, one per repo.
type Checkouts []Checkout

// Count is the lengths the server takes.
func (Checkouts) Count() (lo, hi int) { return 0, 256 }

// Where is where a session runs, as keyed hashes only; an empty field is
// unknown.
type Where struct {
	Machine     PlaceID   `json:"machine,omitempty"`
	Environment PlaceID   `json:"environment,omitempty"`
	Checkouts   Checkouts `json:"checkouts,omitempty"`
}

// Clearable is an optional field of an update body. Set is false when the
// key is absent, so the field is kept; Null is true when the key is the
// literal null, so the field is cleared; otherwise Value is the new value.
// Its schema and TS type are wirespec's Mappings, since encoding/json reads
// an absent key and null into a pointer alike.
type Clearable[T any] struct {
	Value T
	Set   bool
	Null  bool
}

// Clear answers a Clearable sent as null.
func Clear[T any]() Clearable[T] { return Clearable[T]{Set: true, Null: true} }

// To answers a Clearable sent as v.
func To[T any](v T) Clearable[T] { return Clearable[T]{Value: v, Set: true} }

// UnmarshalJSON reads null as a clear and any other value as T.
func (c *Clearable[T]) UnmarshalJSON(b []byte) error {
	var zero T
	c.Value, c.Set, c.Null = zero, true, bytes.Equal(bytes.TrimSpace(b), []byte("null"))
	if c.Null {
		return nil
	}
	return json.Unmarshal(b, &c.Value)
}

// MarshalJSON writes null for a clear, else the value; omitzero leaves an
// unset one out through IsZero.
func (c Clearable[T]) MarshalJSON() ([]byte, error) {
	if c.Null {
		return []byte("null"), nil
	}
	return json.Marshal(c.Value)
}

// IsZero reports an unset field, which an update keeps.
func (c Clearable[T]) IsZero() bool { return !c.Set }
