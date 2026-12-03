// Package wire holds grelot's API vocabulary: its catalog codes, the
// identity headers, and the bounded id and text types its table rows
// declare, so wiregen writes each bound into the document and httpwire's
// binder refuses a value past it at decode.
package wire

import "time"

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
