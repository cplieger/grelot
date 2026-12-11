// Package store holds the rows grelot's stores read and write. Every row
// names an identity by its id, never by a name: a handler renders the
// current name at read time, so a rename changes every answer at once and
// no old name is kept for display or query. A name a request spells
// reaches a store only to be resolved inside the transaction that commits
// or reads what the name decides.
package store

import (
	"crypto/sha256"
	"errors"
	"time"

	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ErrNotFound is a row that does not exist.
var ErrNotFound = errors.New("store: not found")

// ErrStale is a version-checked write whose tag no longer matches the row:
// another write moved it, or the tag was read under an earlier open.
var ErrStale = errors.New("store: stale version")

// ErrNotDraft is a revisit set on a task that is not a draft.
var ErrNotDraft = errors.New("store: revisit on a task that is not a draft")

// ErrFeedUnserved is never returned: FeedOwner maps it so events.stream's
// union holds the store_unavailable its stand-in writes.
var ErrFeedUnserved = errors.New("store: the change feed is not served by this build")

// Window is one page of a list: up to Limit rows after the row whose
// sort key is After, or before it when Back is set. A nil After starts at
// the first row (the last when Back).
type Window struct {
	After []byte
	Back  bool
	Limit int
}

// Page is the rows of a Window in list order. Next and Prev are the sort
// keys a following or earlier window starts from, nil where no row lies.
// Offset is the count of rows before the first, and Total the count the
// query matches, both read with the rows.
type Page[T any] struct {
	Rows   []T
	Next   []byte
	Prev   []byte
	Offset int64
	Total  int64
}

// Target is where a post goes. Kind picks the field that is set: Path for
// a path thread, Task for a task thread, Direct for a direct thread; a
// PostWrite names a direct thread by To instead.
type Target struct {
	Kind   rule.ThreadKind
	Path   wire.WorkPath
	Task   wire.TaskID
	Direct wire.IdentityID
}

// PostWrite is one post by Sender, its names as the request spelled them:
// To is a direct post's target, Names the names a WakeNames post names,
// and NotifyRead the names asked to confirm their read within By. Post
// resolves each in its write transaction, an old name in its window to
// the renamed identity; a To that matches nobody is an *UnknownNameError.
type PostWrite struct {
	Subject    string
	Body       string
	Wake       rule.Wake
	To         wire.Name
	Names      []wire.Name
	NotifyRead []wire.Name
	Target     Target
	Sender     wire.IdentityID
	By         time.Duration
	// SecretWarned records that the post matched a secret pattern, never
	// which one: every reader but its author gets a generic warning.
	SecretWarned bool
}

// UnknownNameError is a name that matches no identity where one must.
type UnknownNameError struct {
	Name wire.Name
}

func (e *UnknownNameError) Error() string {
	return "store: @" + string(e.Name) + " matches no identity"
}

// Message is a stored post. A removed post keeps its row as a tombstone:
// Removal is set, and Subject and Body are empty.
type Message struct {
	At      time.Time
	Removal *Removal
	Subject string
	Body    string
	Wake    rule.Wake
	Status  rule.Status
	Target  Target
	ID      wire.MessageID
	Thread  wire.ThreadID
	Sender  wire.IdentityID
	// Seq is the message's place in its readers' delivery order, the key
	// an inbox page sorts and acks by: posts and announcements number
	// their ids apart, so the id is not that order.
	Seq          uint64
	SecretWarned bool
}

// Ref is m's typed reference: an announce thread's message is an
// announcement, any other a post.
func (m *Message) Ref() wire.MessageRef {
	if m.Target.Kind == rule.ThreadAnnounce {
		return wire.MessageRef{Kind: wire.MessageAnnouncement, ID: m.ID}
	}
	return wire.MessageRef{Kind: wire.MessagePost, ID: m.ID}
}

// RemovalKind is how a post was removed.
type RemovalKind string

// The removal kinds: the owner's delete and the sender's retract.
const (
	RemovalDeleted   RemovalKind = "deleted"
	RemovalRetracted RemovalKind = "retracted"
)

// Values lists every RemovalKind, in the order the document does.
func (RemovalKind) Values() []string {
	return []string{string(RemovalDeleted), string(RemovalRetracted)}
}

// RetractWindow is how long after its posting instant a post may be
// retracted.
const RetractWindow = time.Hour

// Removal is a tombstone's record: its kind, the actor and the instant.
type Removal struct {
	At   time.Time
	Kind RemovalKind
	By   wire.IdentityID
}

// Posted is a post's answer. FollowHint is the thread's canonical target,
// a path or a task, on an agent's first post in a path or task thread
// none of its rows match, nil otherwise. RetractBy is the instant
// the sender's retract window closes, zero on a post by @user, which no
// agent retracts. Unmatched are the request's names that matched nobody
// and Renamed its old names, in request order, as resolved in the post's
// transaction; Names holds the current name of each Renamed id, read in
// that transaction too.
type Posted struct {
	RetractBy  time.Time
	FollowHint *Target
	Names      map[wire.IdentityID]Named
	Unmatched  []wire.Name
	Renamed    []Renamed
	Message    Message
}

// Removal answers: a retract past RetractWindow, a retract by anyone but
// the sender or its delegate's parent, and a delete of a task's thread.
var (
	ErrRetractClosed = errors.New("store: the retract window has closed")
	ErrNotSender     = errors.New("store: not the message's sender")
	ErrTaskThread    = errors.New("store: a task's thread is not deleted")
)

// Remove is a removal of the message Ref names by By: Kind deleted is the
// owner's, any message at any time; Kind retracted is the sender's within
// RetractWindow.
type Remove struct {
	Kind RemovalKind
	Ref  wire.MessageRef
	By   wire.IdentityID
}

// ThreadDelete is the owner By's delete of thread ID.
type ThreadDelete struct {
	ID wire.ThreadID
	By wire.IdentityID
}

// Notice tells a reader that a post or a whole thread it had read was
// removed; it carries no content. Ref is zero for a thread's notice. ID
// orders a reader's notices, so an ack deletes those up to one id.
type Notice struct {
	At     time.Time
	Kind   RemovalKind
	Ref    wire.MessageRef
	ID     wire.NoticeID
	Thread wire.ThreadID
	By     wire.IdentityID
}

// InboxPage is an inbox read, which changes nothing: a Window of the
// unread deliveries in Seq order, Total the unread count and Offset the
// unread before the first, and every removal notice not yet acked, in ID
// order. Names holds the current name of every identity they name, read
// in the same read.
type InboxPage struct {
	Names   map[wire.IdentityID]Named
	Notices []Notice
	Page    Page[Message]
}

// Ack is an ack of one inbox page, in one write: it marks read the
// deliveries from seq Lo to Hi (none when both are 0), deletes the
// notices up to NoticeThrough and records At as the last read.
type Ack struct {
	At            time.Time
	Lo            uint64
	Hi            uint64
	NoticeThrough wire.NoticeID
}

// HistoryQuery selects a thread's messages, or every thread's when Thread
// is 0, newest first.
type HistoryQuery struct {
	Window Window
	Thread wire.ThreadID
}

// Conversation is a thread as the caller sees it: its last message and
// the caller's unread count in it.
type Conversation struct {
	Target Target
	Last   Message
	Thread wire.ThreadID
	Unread int
}

// Receipt is one recipient's delivery of a message.
type Receipt struct {
	Read  time.Time
	Who   wire.IdentityID
	Woken bool
}

// Follow is a voluntary subscription of Who.
type Follow struct {
	Target rule.Target
	Level  rule.Level
	Who    wire.IdentityID
}

// Reservation is a notice that Holder works on Path.
type Reservation struct {
	Expires time.Time
	Path    wire.WorkPath
	Reason  string
	ID      wire.ReservationID
	Holder  wire.IdentityID
	Task    wire.TaskID
}

// FreedReason is why a task lost its owner or a reservation its holder.
type FreedReason string

// The reasons a hold is freed: Expired is a reservation's own deadline;
// the others free a task too.
const (
	FreedReleased        FreedReason = "released"
	FreedExpired         FreedReason = "expired"
	FreedLeaseEnded      FreedReason = "lease_ended"
	FreedSessionEnded    FreedReason = "session_ended"
	FreedDelegateRevoked FreedReason = "delegate_revoked"
)

// Values lists every FreedReason, in the order the document does.
func (FreedReason) Values() []string {
	return []string{string(FreedReleased), string(FreedExpired), string(FreedLeaseEnded), string(FreedSessionEnded), string(FreedDelegateRevoked)}
}

// Released is a freed reservation's row under its id: who last held Path,
// and since when and why it is free.
type Released struct {
	FreedSince time.Time
	Path       wire.WorkPath
	Reason     FreedReason
	ID         wire.ReservationID
	LastHolder wire.IdentityID
	Task       wire.TaskID
}

// PathReservations is what one read answers for a path: the held
// reservations overlapping it, a page of them, and every released row
// overlapping it, read in the same transaction.
type PathReservations struct {
	Released []Released
	Held     Page[Reservation]
}

// Reserved is a reservation write's answer: the row, and the current name
// of its holder, read in the write's transaction.
type Reserved struct {
	Names       map[wire.IdentityID]Named
	Reservation Reservation
}

// Task is a task row. Tag is built from the row's logical revision and
// the current open, so a tag read under an earlier open is stale.
type Task struct {
	Closed     time.Time
	Updated    time.Time
	Created    time.Time
	ReadySince time.Time
	Revisit    time.Time
	// UnownedSince and UnownedReason are when and why the task lost
	// LastOwner, the owner it last had; a take, a done or a drop clears
	// the three.
	UnownedSince  time.Time
	State         rule.State
	UnownedReason FreedReason
	Path          wire.WorkPath
	Title         string
	Body          string
	Note          string
	Tag           string
	Refs          []string
	NeededBy      []wire.TaskID
	Needs         []wire.TaskID
	// Dependants, UnblocksCount and HoldsBack are derived only by a
	// blocking read: the open tasks and drafts that directly need this
	// one, those it alone holds back, and the distinct open tasks and
	// drafts that need it directly or through others.
	Dependants    []Dependant
	UnblocksCount int
	HoldsBack     int
	ID            wire.TaskID
	// Owner is 0 for none, and always 0 on a draft.
	Owner     wire.IdentityID
	LastOwner wire.IdentityID
	Project   wire.ProjectID
	Thread    wire.ThreadID
	NeedsDone bool
	Current   bool
}

// Dependant is an open task or draft that directly needs a blocking
// read's task. Unblocks is set when that task is its only unfinished
// need; Owner is 0 for none.
type Dependant struct {
	Title    string
	Column   rule.Column
	ID       wire.TaskID
	Owner    wire.IdentityID
	Unblocks bool
}

// Rule is the part of t the rule package reads.
func (t *Task) Rule() rule.Task {
	return rule.Task{State: t.State, Owner: int64(t.Owner), Current: t.Current, NeedsDone: t.NeedsDone}
}

// TaskCreate is a new task by By. Own makes By its owner in the same write.
type TaskCreate struct {
	Revisit time.Time
	Path    wire.WorkPath
	Title   string
	Body    string
	State   rule.State
	By      wire.IdentityID
	Project wire.ProjectID
	Own     bool
}

// TaskUpdate changes the fields that are set, and a Clear field removes
// that optional field; Revisit and ClearRevisit apply to a draft only, and
// a Project names an existing project. State moves along the transition
// table; Owner names the identity the task is assigned to, as take (to By)
// or give (to another) would, resolved in the update's transaction.
type TaskUpdate struct {
	Title        *string
	Body         *string
	Refs         *[]string
	Revisit      *time.Time
	State        *rule.State
	Owner        *wire.Name
	Project      *wire.ProjectID
	By           wire.IdentityID
	ClearBody    bool
	ClearProject bool
	ClearRevisit bool
}

// TaskQuery selects tasks, by id ascending. A zero field selects all:
// States lists the stored states kept and Columns the board columns.
// Due keeps drafts whose revisit is past; UpdatedBefore and Since bound
// the last write. A blocking read sets BlockingID, or Blocking for the
// identity holding that current name, resolved in the read; it keeps that
// identity's open tasks another open task or draft directly needs, with
// their blocking fields, by HoldsBack, then UnblocksCount, most first.
type TaskQuery struct {
	UpdatedBefore time.Time
	Since         time.Time
	Path          wire.WorkPath
	Blocking      wire.Name
	States        []rule.State
	Columns       []rule.Column
	Window        Window
	Project       wire.ProjectID
	Owner         wire.IdentityID
	BlockingID    wire.IdentityID
	Unowned       bool
	Due           bool
}

// Project is a project row with its counts, derived at read.
type Project struct {
	Name      string
	Outcome   string
	Tag       string
	Paths     []wire.WorkPath
	ID        wire.ProjectID
	Remaining int
	Ready     int
	Drafts    int
	Due       int
}

// ProjectUpdate changes the fields that are set; ClearOutcome removes the
// outcome.
type ProjectUpdate struct {
	Name         *string
	Paths        *[]wire.WorkPath
	Outcome      *string
	ClearOutcome bool
}

// ErrLeasesPending is a delegate link asked of a build that serves no
// leases, since a link's deadline is a lease.
var ErrLeasesPending = errors.New("store: leases are not served by this build")

// NameHeldError is a name another identity holds. Reason, the name_held
// answer's reason, is live, dormant, old_name or retired.
type NameHeldError struct {
	Reason string
}

func (e *NameHeldError) Error() string { return "store: the name is held (" + e.Reason + ")" }

// LinkHash is a delegate link's SHA-256, the only form a store keeps.
type LinkHash [sha256.Size]byte

// HashLink is the stored form of the link secret.
func HashLink(secret string) LinkHash { return sha256.Sum256([]byte(secret)) }

// Grant is a delegate link Parent asks for, named Label; Link is the
// hash of the secret shown once to Parent.
type Grant struct {
	Label  wire.Name
	TTL    time.Duration
	Link   LinkHash
	Parent wire.IdentityID
}

// Link is a minted delegate link's deadline and the handle its delegate
// registers as.
type Link struct {
	Expires time.Time
	Handle  wire.Handle
}

// Registration registers the identity a key's session acts as. Link is
// the hash of a delegate link the write spends, nil for none; TakeOver
// moves a live identity of Name bound to KeyID to Session; Where is where
// the session runs, nil for a delegate, which runs in its parent's.
type Registration struct {
	Link        *LinkHash
	Where       *wire.Where
	Name        wire.Name
	Description string
	Session     string
	KeyID       string
	Paths       []wire.WorkPath
	TakeOver    bool
}

// Identity is an identity row. Tag is built from the binding revision and
// the current open; KeyID is the key it is bound to.
type Identity struct {
	Created     time.Time
	Name        wire.Name
	Description string
	KeyID       string
	Tag         string
	Paths       []wire.WorkPath
	ID          wire.IdentityID
	Generation  wire.Generation
	Parent      wire.IdentityID
}

// Registered is a registration's answer: Existing says the session's live
// identity was answered unchanged.
type Registered struct {
	Identity Identity
	Existing bool
}

// ErrNameMismatch is a transfer whose name does not currently name its id.
var ErrNameMismatch = errors.New("store: the name does not name the identity")

// Transfer moves identity ID of generation Generation, which Name names
// now, from key OldKey to key NewKey.
type Transfer struct {
	Name       wire.Name
	OldKey     string
	NewKey     string
	ID         wire.IdentityID
	Generation wire.Generation
}

// Daily is a count per day from Days[0], one series per key: DailyPosts
// keys thread kinds.
type Daily[K comparable] struct {
	ByKind map[K][]int64
	Days   []time.Time
}

// Named is an identity's current name; Registered is false for a retired
// identity's tombstone, which keeps only its id and final name.
// DormantSince is a dormant identity's lease end, zero for a live one.
type Named struct {
	DormantSince time.Time
	Name         wire.Name
	Registered   bool
}

// Renamed is an old name a request spelled and the identity it resolved
// to in its window.
type Renamed struct {
	Name wire.Name
	Now  wire.IdentityID
}

// ErrHoldsWork is a retirement refused while the identity, or a delegate
// it would end, owns an open task or holds a reservation.
var ErrHoldsWork = errors.New("store: the identity holds work")

// Revival revives the dormant identity bound to KeyID and Session, or with
// Name a dormant identity of Where's environment moved to Session; a TTL
// of 0 keeps the store's default lease.
type Revival struct {
	Where   *wire.Where
	Name    wire.Name
	Session string
	KeyID   string
	TTL     time.Duration
}

// Revived is a revive's answer: Moved says the identity came from another
// session.
type Revived struct {
	Identity Identity
	Unread   Unread
	Moved    bool
}

// Unread counts an identity's deliveries past its read: those that wake it
// and the quiet ones.
type Unread struct {
	Wake  int
	Quiet int
}

// The identity states GET /api/v1/me answers.
const (
	StateLive    = "live"
	StateDormant = "dormant"
	StateNone    = "none"
)

// MeQuery asks who acts for KeyID and Session; Proc names the caller's CLI
// process, for the take-over hint of a key acting for no identity.
type MeQuery struct {
	KeyID   string
	Session string
	Proc    string
}

// Me is GET /api/v1/me's row. State none has only Hint, the take-over line
// when Proc named an identity's earlier process.
type Me struct {
	Identity *Identity
	LeaseEnd time.Time
	// LastRead is the identity's newest inbox ack, zero before its first.
	LastRead     time.Time
	Hint         string
	State        string
	Wake         string
	Reservations []Reservation
	Delegates    []Identity
	Links        []Link
	Unread       Unread
	Current      wire.TaskID
	Push         bool
}

// IdentityPatch changes the fields it sets on an identity; a zero Lease
// renews nothing, a nil Where keeps the recorded one.
type IdentityPatch struct {
	Name        *wire.Name
	Description *string
	Paths       *[]wire.WorkPath
	Where       *wire.Where
	Lease       time.Time
}

// Revoked is a delegate revoke's answer: the delegates it ended and
// whether an unspent link went.
type Revoked struct {
	Ended []wire.IdentityID
	Link  bool
}

// LifecycleEvent is a hook's session or turn boundary.
type LifecycleEvent string

// The lifecycle events.
const (
	EventTurnStart    LifecycleEvent = "turn_start"
	EventTurnEnd      LifecycleEvent = "turn_end"
	EventSessionEnd   LifecycleEvent = "session_end"
	EventSubagentStop LifecycleEvent = "subagent_stop"
)

// Values lists every LifecycleEvent, in the order the document does.
func (LifecycleEvent) Values() []string {
	return []string{string(EventTurnStart), string(EventTurnEnd), string(EventSessionEnd), string(EventSubagentStop)}
}

// Held is a stop hold's answer: Shown is the newest delivery counted, Block
// says the turn is held for the waking ones, Down that the identity's wake
// is down with none to show, once per episode.
type Held struct {
	Shown  *wire.MessageRef
	Wake   string
	Unread Unread
	Block  bool
	Down   bool
}
