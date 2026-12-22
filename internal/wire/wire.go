// Package wire holds grelot's API vocabulary: the identity headers and the
// bounded id and text types its table rows declare, so wiregen writes each
// bound into the document and httpwire's binder refuses a value past it at
// decode. It imports no other grelot package.
package wire

import (
	"bytes"
	"errors"
	"path"
	"regexp"
	"strings"
	"time"
)

// The headers grelot's client sends beside httpwire's own: its version,
// and the identity headers the server's guard parses. HeaderSession is a
// session (ValidSession), HeaderAs a delegate's handle, and HeaderSelf is
// SelfOn or absent.
const (
	HeaderVersion = "Grelot-Version"
	HeaderSession = "Grelot-Session"
	HeaderAs      = "Grelot-As"
	HeaderSelf    = "Grelot-Self"
	SelfOn        = "true"
)

// ProviderNamePattern is the grammar of a provider's name, the part of a
// session before its colon.
const ProviderNamePattern = `^[a-z0-9][a-z0-9-]{1,47}$`

var providerName = regexp.MustCompile(ProviderNamePattern)

// MaxSessionIDBytes bounds the host's session id in a session: v1's bound,
// which the ids of the hosts grelot ships providers for (UUIDs, 36 bytes)
// fit.
const MaxSessionIDBytes = 256

// ValidSession reports whether s is a session as a client sends it: a
// provider's name, a colon, then the host's session id, 1 to
// MaxSessionIDBytes visible ASCII bytes other than a comma, which joins
// repeated header values.
func ValidSession(s string) bool {
	p, id, ok := strings.Cut(s, ":")
	return ok && providerName.MatchString(p) && id != "" && len(id) <= MaxSessionIDBytes &&
		strings.IndexFunc(id, func(r rune) bool { return r <= ' ' || r > '~' || r == ',' }) < 0
}

// MaxID is the largest id grelot issues, the largest integer a JSON number
// holds exactly (RFC 8259 section 6).
const MaxID = 1<<53 - 1

// MessageID is a message's id, 1 to MaxID.
type MessageID int64

// ThreadID is a thread's id, 1 to MaxID.
type ThreadID int64

// ReservationID is a reservation's id, 1 to MaxID.
type ReservationID int64

// ProjectID is a project's id, 1 to MaxID.
type ProjectID int64

// TaskID is a task's id, 1 to MaxID; the CLI shows it as T<id>.
type TaskID int64

// RootID is the id of a root a comment or a follow names: a task's number,
// or a post's or poll's id, 1 to MaxID.
type RootID int64

// Range is the ids the server takes.
func (RootID) Range() (lo, hi int64) { return 1, MaxID }

// AboutRef names a root as <kind>:<id>, task:31, post:10552 or
// poll:10560; the server parses it.
type AboutRef string

// Bytes is the lengths the server takes: poll: and a 16-digit id.
func (AboutRef) Bytes() (lo, hi int) { return 1, 21 }

// NoticeID is a removal notice's id, 1 to MaxID; it orders an identity's
// notices.
type NoticeID int64

// Range is the ids the server answers.
func (NoticeID) Range() (lo, hi int64) { return 1, MaxID }

// IdentityID is an identity's id, 1 to MaxID: everything grelot stores
// about an identity is keyed by it, never by its name.
type IdentityID int64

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

// Name is an identity's name; a delegate's is its handle, so a name
// field takes a handle's length and the handlers check a name's grammar.
type Name string

// Bytes is the lengths the server takes.
func (Name) Bytes() (lo, hi int) { return 0, MaxHandleBytes }

// Handle is a delegate's handle, which Grelot-As names.
type Handle string

// Bytes is the lengths the server takes.
func (Handle) Bytes() (lo, hi int) { return 0, MaxHandleBytes }

// WorkPath is a canonical path: absolute and in path.Clean form, so one
// location has one spelling and names one thread, project or reservation.
type WorkPath string

// Bytes is the lengths the server takes.
func (WorkPath) Bytes() (lo, hi int) { return 1, MaxPathBytes }

var errNotCanonical = errors.New("not a canonical path")

// UnmarshalText takes b only in canonical form.
func (p *WorkPath) UnmarshalText(b []byte) error {
	if s := string(b); path.IsAbs(s) && path.Clean(s) == s {
		*p = WorkPath(s)
		return nil
	}
	return errNotCanonical
}

// The byte bounds of free text, each a character limit at four bytes per
// character, the most UTF-8 spends on one (RFC 3629 section 3).
const (
	MaxSubjectBytes = 120 * 4
	MaxReasonBytes  = 280 * 4
	MaxNoteBytes    = 280 * 4
	MaxTitleBytes   = 200 * 4
	MaxTextBytes    = 48 << 10
)

// MaxPostBytes is a post's or a task's body bound, the most the secret
// match takes whole, so no body is judged on a cut text.
const MaxPostBytes = 64 << 10

// PostText is a post's or a task's body.
type PostText string

// Bytes is the lengths the server takes.
func (PostText) Bytes() (lo, hi int) { return 0, MaxPostBytes }

// Subject is a post's one-line subject.
type Subject string

// Bytes is the lengths the server takes.
func (Subject) Bytes() (lo, hi int) { return 0, MaxSubjectBytes }

// UnmarshalText takes b only on one line.
func (s *Subject) UnmarshalText(b []byte) error { return oneLine(s, b) }

var errLineBreak = errors.New("a line break in a one-line value")

func oneLine[T ~string](v *T, b []byte) error {
	if bytes.ContainsFunc(b, isLineBreak) {
		return errLineBreak
	}
	*v = T(b)
	return nil
}

// isLineBreak reports whether r ends a line: LF, VT, FF, CR, NEL, or the
// line and paragraph separators (Unicode UAX #14 classes BK, CR, LF, NL).
func isLineBreak(r rune) bool {
	return r >= '\n' && r <= '\r' || r == '\u0085' || r == '\u2028' || r == '\u2029'
}

// Reason is why a reservation is held.
type Reason string

// Bytes is the lengths the server takes.
func (Reason) Bytes() (lo, hi int) { return 0, MaxReasonBytes }

// Note is a closed task's one-line note.
type Note string

// Bytes is the lengths the server takes.
func (Note) Bytes() (lo, hi int) { return 0, MaxNoteBytes }

// UnmarshalText takes b only on one line.
func (n *Note) UnmarshalText(b []byte) error { return oneLine(n, b) }

// Title is a task's or a project's one-line title.
type Title string

// Bytes is the lengths the server takes.
func (Title) Bytes() (lo, hi int) { return 0, MaxTitleBytes }

// UnmarshalText takes b only on one line.
func (t *Title) UnmarshalText(b []byte) error { return oneLine(t, b) }

// Text is an identity's description or a project's outcome.
type Text string

// Bytes is the lengths the server takes.
func (Text) Bytes() (lo, hi int) { return 0, MaxTextBytes }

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

// maxOptionBytes bounds a poll option key.
const maxOptionBytes = 24

// OptionKey is a poll option's key; rule.ValidOption holds its grammar.
type OptionKey string

// Bytes is the lengths the server takes.
func (OptionKey) Bytes() (lo, hi int) { return 1, maxOptionBytes }

// PollOptions is a poll's option keys in the order every read counts
// them.
type PollOptions []OptionKey

// Count is the options one poll takes.
func (PollOptions) Count() (lo, hi int) { return 2, 10 }

// The bounds of a poll's time to its close: a minute, and the
// announcements' default retention, the longest a discussion is kept.
const (
	MinClosesInMS = 60 * 1000
	MaxClosesInMS = 7 * 24 * 60 * 60 * 1000
)

// ClosesInMS is how long a poll stays open, in milliseconds.
type ClosesInMS int64

// Range is the durations the server takes.
func (ClosesInMS) Range() (lo, hi int64) { return MinClosesInMS, MaxClosesInMS }

// BallotCount is the live ballot count that wakes a poll's author.
type BallotCount int64

// Range is the counts the server takes.
func (BallotCount) Range() (lo, hi int64) { return 1, 1000 }

// Names is the names a post wakes or asks to confirm their read, one or
// more, so an empty list is refused at decode.
type Names []Name

// Count is the lengths the server takes.
func (Names) Count() (lo, hi int) { return 1, 100 }

// WorkPaths is a holders query's paths, sent once per path.
type WorkPaths []WorkPath

// Count is the paths one query names.
func (WorkPaths) Count() (lo, hi int) { return 0, 256 }

// maxWorkPaths is the paths one identity works on: v1's bound on an
// identity's work paths, which agents work within, since each added path
// owes a card to every identity overlapping it.
const maxWorkPaths = 16

// maxRefs is the references one task holds: links or files a task points
// at. Tasks are new in v2, so no use measures them yet; 16 matches an
// identity's work paths and is raised when real tasks need more.
const maxRefs = 16

// Refs is a task's references, such as links or file paths.
type Refs []Ref

// Count is the lengths the server takes.
func (Refs) Count() (lo, hi int) { return 0, maxRefs }

// Ref is one task reference.
type Ref string

// Bytes is the lengths the server takes.
func (Ref) Bytes() (lo, hi int) { return 0, MaxPathBytes }

// ProjectPaths is the paths a project spans, one or more.
type ProjectPaths []WorkPath

// maxProjectPaths bounds a project's paths. Projects are new in v2, so no
// use measures them yet; the identities that work on a project hold at
// most maxWorkPaths paths each, and the bound is raised when a real
// project needs more.
const maxProjectPaths = 16

// Count is the lengths the server takes.
func (ProjectPaths) Count() (lo, hi int) { return 1, maxProjectPaths }

// StaleMS is how long a task has gone unwritten, in milliseconds.
type StaleMS int64

// Range is the ages the server takes.
func (StaleMS) Range() (lo, hi int64) { return 1, MaxByMS }

// Count is a number of things an answer counts, 0 to MaxID.
type Count int64

// Range is the counts an answer holds.
func (Count) Range() (lo, hi int64) { return 0, MaxID }

// Generation is an identity's generation, which a move to another session
// advances: a take-over or a revive by name.
type Generation int64

// Range is the generations the server takes.
func (Generation) Range() (lo, hi int64) { return 1, MaxID }

// KeyID is a machine key's id as access answers it.
type KeyID string

// Bytes is the lengths the server takes.
func (KeyID) Bytes() (lo, hi int) { return 0, 20 }

// Link is a delegate link's secret.
type Link string

// Bytes is the lengths the server takes.
func (Link) Bytes() (lo, hi int) { return 0, 128 }

// PageToken is an inbox page's sealed token as the ack carries it back.
type PageToken string

// Bytes is the lengths httpwire's sealed handles take, its Cursor bound.
func (PageToken) Bytes() (lo, hi int) { return 0, 1416 }

// Paths is a registration's paths.
type Paths []WorkPath

// Count is the lengths the server takes.
func (Paths) Count() (lo, hi int) { return 0, maxWorkPaths }

// The bounds of a held wait.
const (
	MinWaitMS = 1000
	MaxWaitMS = 10 * 60 * 1000
)

// WaitMS is how long a held wait may hold, in milliseconds.
type WaitMS int64

// Range is the holds the server takes.
func (WaitMS) Range() (lo, hi int64) { return MinWaitMS, MaxWaitMS }

// Proc names a CLI process, for GET /api/me's take-over hint.
type Proc string

// Bytes is the lengths the server takes.
func (Proc) Bytes() (lo, hi int) { return 0, 512 }

// AgentID is the id a host gives a subagent inside a session.
type AgentID string

// Bytes is the lengths the server takes.
func (AgentID) Bytes() (lo, hi int) { return 0, 256 }

// The machine kinds, a MachineID's prefix: where a client read the raw id
// (package where).
const (
	MachineDMI       = "dmi"
	MachineMacOS     = "macos"
	MachineWindows   = "windows"
	MachineMachineID = "machine-id"
)

// MachineID is the machine a session runs on as a client sends it,
// <kind>:<keyed hash> (package where), or empty when unknown.
type MachineID string

// Bytes is the lengths the server takes: the longest kind, a colon and a
// hash.
func (MachineID) Bytes() (lo, hi int) { return 0, len(MachineMachineID) + 1 + hashDigits }

// UnmarshalText takes b only in that form, so no raw id is stored.
func (m *MachineID) UnmarshalText(b []byte) error {
	kind, h, _ := strings.Cut(string(b), ":")
	switch {
	case len(b) == 0, isHash(h) && (kind == MachineDMI || kind == MachineMacOS || kind == MachineWindows || kind == MachineMachineID):
		*m = MachineID(b)
		return nil
	}
	return errNotHashed
}

// PlaceHash is an environment's, a checkout's or a remote's keyed hash as
// a client computes it (package where), or empty when unknown.
type PlaceHash string

// Bytes is the lengths the server takes.
func (PlaceHash) Bytes() (lo, hi int) { return 0, hashDigits }

// UnmarshalText takes b only in that form, so no raw value is stored.
func (p *PlaceHash) UnmarshalText(b []byte) error {
	if len(b) == 0 || isHash(string(b)) {
		*p = PlaceHash(b)
		return nil
	}
	return errNotHashed
}

// hashDigits is a keyed hash's length: 16 bytes in lowercase hex.
const hashDigits = 32

var errNotHashed = errors.New("not a keyed hash")

func isHash(s string) bool {
	return len(s) == hashDigits && strings.Trim(s, "0123456789abcdef") == ""
}

// Checkout is the working tree of the repo whose canonical root is Repo:
// ID its checkout id, Remote the hash of its remote's key.
type Checkout struct {
	Repo   WorkPath  `json:"repo"`
	ID     PlaceHash `json:"id"`
	Remote PlaceHash `json:"remote"`
}

// Checkouts is a session's checkouts. A client names one per repo its
// paths lie in, so a where carries at most maxWorkPaths of them.
type Checkouts []Checkout

// Count is the lengths the server takes.
func (Checkouts) Count() (lo, hi int) { return 0, maxWorkPaths }

// Where is where a session runs, as keyed hashes only; an empty field is
// unknown.
type Where struct {
	Machine     MachineID `json:"machine,omitempty"`
	Environment PlaceHash `json:"environment,omitempty"`
	Checkouts   Checkouts `json:"checkouts,omitempty"`
}
