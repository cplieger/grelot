// Package wire holds grelot's API vocabulary: its catalog codes, the
// identity headers, and the bounded id and text types its table rows
// declare, so wiregen writes each bound into the document and httpwire's
// binder refuses a value past it at decode.
package wire

import (
	"strconv"
	"time"
)

// The headers grelot's client sends beside httpwire's own.
const (
	HeaderVersion     = "Grelot-Version"
	HeaderIncarnation = "Grelot-Incarnation"
)

// MaxID is the largest id grelot issues, the largest integer a JSON number
// holds exactly (RFC 8259 section 6).
const MaxID = 1<<53 - 1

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
	// MaxSessionBytes is <provider>:<host session id>: a provider is a
	// name, a host's session id at most 256 bytes.
	MaxSessionBytes = MaxNameBytes + 1 + 256
	// MaxWhereBytes is the longer where value, machine-id:<32 hex>.
	MaxWhereBytes       = 43
	MaxIncarnationBytes = 64
	MaxPathBytes        = 1024
)

// Name is an identity's name.
type Name string

// MaxBytes is the length the server takes.
func (Name) MaxBytes() int { return MaxNameBytes }

// Handle is a delegate's handle, which Grelot-As names.
type Handle string

// MaxBytes is the length the server takes.
func (Handle) MaxBytes() int { return MaxHandleBytes }

// Session is <provider>:<host session id>, the session a call acts as.
type Session string

// MaxBytes is the length the server takes.
func (Session) MaxBytes() int { return MaxSessionBytes }

// Machine is a keyed hash of the caller's machine, <kind>:<32 hex>.
type Machine string

// MaxBytes is the length the server takes.
func (Machine) MaxBytes() int { return MaxWhereBytes }

// Environment is a keyed hash of the caller's environment, 32 hex.
type Environment string

// MaxBytes is the length the server takes.
func (Environment) MaxBytes() int { return MaxWhereBytes }

// Incarnation is the replay incarnation GET /v1/incarnation answers, opaque
// to the client.
type Incarnation string

// MaxBytes is the length the server takes.
func (Incarnation) MaxBytes() int { return MaxIncarnationBytes }

// WorkPath is a canonical path: absolute, clean, with no "..".
type WorkPath string

// MaxBytes is the length the server takes.
func (WorkPath) MaxBytes() int { return MaxPathBytes }

// Identity is the headers naming who a call acts as, each optional: a
// signed-in person posting as @user sends none.
type Identity struct {
	Session     *Session     `header:"Grelot-Session"`
	As          *Handle      `header:"Grelot-As"`
	Machine     *Machine     `header:"Grelot-Machine"`
	Environment *Environment `header:"Grelot-Environment"`
	Self        *bool        `header:"Grelot-Self"`
}

// KeyedIdentity is Identity on a keyed product write, which also carries
// the replay incarnation it was prepared under. httpwire reads a Headers
// struct's own fields only, so it repeats Identity's.
type KeyedIdentity struct {
	Session     *Session     `header:"Grelot-Session"`
	As          *Handle      `header:"Grelot-As"`
	Machine     *Machine     `header:"Grelot-Machine"`
	Environment *Environment `header:"Grelot-Environment"`
	Self        *bool        `header:"Grelot-Self"`
	Incarnation Incarnation  `header:"Grelot-Incarnation"`
}

// Identity is k without its incarnation.
func (k *KeyedIdentity) Identity() Identity {
	return Identity{Session: k.Session, As: k.As, Machine: k.Machine, Environment: k.Environment, Self: k.Self}
}

// The byte bounds of free text, each a character limit at four bytes per
// character, the most UTF-8 spends on one (RFC 3629 section 3).
const (
	MaxSubjectBytes = 120 * 4
	MaxReasonBytes  = 280 * 4
	MaxTitleBytes   = 200 * 4
	MaxTextBytes    = 48 << 10
)

// Subject is a post's one-line subject.
type Subject string

// MaxBytes is the length the server takes.
func (Subject) MaxBytes() int { return MaxSubjectBytes }

// Reason is why a reservation is held.
type Reason string

// MaxBytes is the length the server takes.
func (Reason) MaxBytes() int { return MaxReasonBytes }

// Title is a task's or a project's one-line title.
type Title string

// MaxBytes is the length the server takes.
func (Title) MaxBytes() int { return MaxTitleBytes }

// Text is a post's, a task's or a project's body.
type Text string

// MaxBytes is the length the server takes.
func (Text) MaxBytes() int { return MaxTextBytes }

// The bounds of a reservation's time to live.
const (
	MinTTLMS = 60 * 1000
	MaxTTLMS = 7 * 24 * 60 * 60 * 1000
)

// TTLMS is a reservation's time to live, in whole minutes.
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
