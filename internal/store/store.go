// Package store holds the rows grelot's stores read and write. Every row
// names an identity by its id, never by a name: a handler renders the
// current name at read time, so a rename changes every answer at once and
// no old name is kept for display or query. A name a request spells
// reaches a store only to be resolved inside the transaction that commits
// or reads what the name decides.
package store

import (
	"errors"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ErrNotFound is a row that does not exist.
var ErrNotFound = errors.New("store: not found")

// ErrStale is a version-checked write whose tag no longer matches the row:
// another write moved it, or the tag was read under an earlier open.
var ErrStale = errors.New("store: stale version")

// ErrIncarnationChanged answers a write naming an existing object by id
// whose incarnation is not the current history's: after a restore the id
// may name another object.
var ErrIncarnationChanged = errors.New("store: the incarnation is not the current history's")

// ErrNotDraft is a revisit set on a task that is not a draft.
var ErrNotDraft = errors.New("store: revisit on a task that is not a draft")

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
// none of its rows match, nil otherwise; SecretRule is the id of the
// secret pattern the post matched, "" for none. RetractBy is the instant
// the sender's retract window closes, zero on a post by @user, which no
// agent retracts. Unmatched are the request's names that matched nobody
// and Renamed its old names, in request order, as resolved in the post's
// transaction.
type Posted struct {
	RetractBy  time.Time
	FollowHint *Target
	SecretRule string
	Unmatched  []wire.Name
	Renamed    []Renamed
	Message    Message
}

// Removal answers: a retract past RetractWindow, a retract by anyone but
// the sender or its delegate's parent, a delete of a task's thread, and a
// retract whose clock reading is behind the file's clock record.
var (
	ErrClockUnsettled = errors.New("store: the clock is behind the clock record")
	ErrRetractClosed  = errors.New("store: the retract window has closed")
	ErrNotSender      = errors.New("store: not the message's sender")
	ErrTaskThread     = errors.New("store: a task's thread is not deleted")
)

// Remove is a removal of the message Ref names by By: Kind deleted is the
// owner's, any message at any time; Kind retracted is the sender's within
// RetractWindow.
type Remove struct {
	Kind        RemovalKind
	Incarnation wire.Incarnation
	Ref         wire.MessageRef
	By          wire.IdentityID
}

// ThreadDelete is the owner By's delete of thread ID.
type ThreadDelete struct {
	Incarnation wire.Incarnation
	ID          wire.ThreadID
	By          wire.IdentityID
}

// Notice tells a reader that a post or a whole thread it had read was
// removed; it carries no content. Ref is zero for a thread's notice.
type Notice struct {
	At     time.Time
	Kind   RemovalKind
	Ref    wire.MessageRef
	Thread wire.ThreadID
	By     wire.IdentityID
}

// Inbox is an inbox read: the unread messages in commit order, and the
// removal notices, each listed once.
type Inbox struct {
	Messages []Message
	Notices  []Notice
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
	Target      rule.Target
	Incarnation wire.Incarnation
	Level       rule.Level
	Who         wire.IdentityID
}

// Reservation is a notice that Holder works on Path.
type Reservation struct {
	Expires time.Time
	Path    wire.WorkPath
	Reason  string
	// Queue is who waits for the path, first come first.
	Queue  []wire.IdentityID
	ID     wire.ReservationID
	Holder wire.IdentityID
	Task   wire.TaskID
}

// Task is a task row. Tag is built from the row's logical revision and
// the current open, so a tag read under an earlier open is stale.
type Task struct {
	Closed     time.Time
	Updated    time.Time
	Created    time.Time
	ReadySince time.Time
	Revisit    time.Time
	State      rule.State
	Path       wire.WorkPath
	Title      string
	Body       string
	Refs       []string
	NeededBy   []wire.TaskID
	Needs      []wire.TaskID
	Tag        httpwire.Tag
	ID         wire.TaskID
	// Owner is 0 for none, and always 0 on a draft.
	Owner     wire.IdentityID
	Project   wire.ProjectID
	Thread    wire.ThreadID
	NeedsDone bool
	Current   bool
}

// Rule is the part of t the rule package reads.
func (t *Task) Rule() rule.Task {
	return rule.Task{State: t.State, Owner: uint64(t.Owner), Current: t.Current, NeedsDone: t.NeedsDone}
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

// TaskPatch changes the fields that are set. ClearRevisit removes a
// draft's revisit; State moves along the transition table; Owner names
// the identity the task is assigned to, as take (to By) or give (to
// another) would, resolved in the patch's transaction.
type TaskPatch struct {
	Title        *string
	Body         *string
	Refs         *[]string
	Revisit      *time.Time
	State        *rule.State
	Owner        *wire.Name
	By           wire.IdentityID
	ClearRevisit bool
}

// TaskQuery selects tasks, by id ascending. A zero field selects all:
// States lists the stored states kept and Columns the board columns.
// Due keeps drafts whose revisit is past; Blocking keeps the open tasks
// the identity holding that current name owns which another open task
// needs, resolved in the read; UpdatedBefore and Since bound the last
// write.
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
	Unowned       bool
	Due           bool
}

// Project is a project row with its counts, derived at read.
type Project struct {
	Name      string
	Outcome   string
	Paths     []wire.WorkPath
	Tag       httpwire.Tag
	ID        wire.ProjectID
	Remaining int
	Ready     int
	Drafts    int
	Due       int
}

// ProjectPatch changes the fields that are set.
type ProjectPatch struct {
	Name    *string
	Paths   *[]wire.WorkPath
	Outcome *string
}

// ErrLeasesPending is a delegate link asked of a build that serves no
// leases, since a link's deadline is a lease.
var ErrLeasesPending = errors.New("store: leases are not served by this build")

// NameHeldError is a name another identity holds. Holder is live,
// dormant, old_name or retired.
type NameHeldError struct {
	Holder string
}

func (e *NameHeldError) Error() string { return "store: the name is held (" + e.Holder + ")" }

// Grant is a delegate link Parent asks for, named Label.
type Grant struct {
	Label  wire.Name
	TTL    time.Duration
	Parent wire.IdentityID
}

// Link is a delegate link: its secret, shown once, and its deadline.
type Link struct {
	Expires time.Time
	Secret  string
	Handle  wire.Handle
}

// Registration registers the identity a key's session acts as. Link is
// a delegate link the write spends, "" for none.
type Registration struct {
	Name        wire.Name
	Description string
	Session     string
	KeyID       string
	Link        string
	Paths       []wire.WorkPath
}

// Identity is an identity row. Tag is built from the binding revision and
// the current open; KeyID is the key it is bound to.
type Identity struct {
	Created     time.Time
	Name        wire.Name
	Description string
	KeyID       string
	Paths       []wire.WorkPath
	Tag         httpwire.Tag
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

// Confirmation is one restored identity a person reviewed, with the key id
// and tag of the row they read.
type Confirmation struct {
	KeyID string
	Tag   httpwire.Tag
	ID    wire.IdentityID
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
// keys thread kinds, DailyRemovals removal kinds.
type Daily[K comparable] struct {
	ByKind map[K][]int64
	Days   []time.Time
}

// Named is an identity's current name; Registered is false for a retired
// identity's tombstone, which keeps only its id and final name.
type Named struct {
	Name       wire.Name
	Registered bool
}

// Renamed is an old name a request spelled and the identity it resolved
// to in its window.
type Renamed struct {
	Name wire.Name
	Now  wire.IdentityID
}
