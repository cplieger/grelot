// Package store holds the rows grelot's stores read and write. Every row
// names an identity by its id, never by a name: a handler renders the
// current name at read time, so a rename changes every answer at once and
// no old name is kept for display or query. A name a request spells
// reaches a store only to be resolved inside the transaction that commits
// or reads what the name decides.
package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
)

// ErrNotFound is a row that does not exist.
var ErrNotFound = errors.New("store: not found")

// ErrStale is a version-checked write whose tag no longer matches the row:
// another write moved it, or the tag was read under an earlier open.
var ErrStale = errors.New("store: stale version")

// ErrNotDraft is a revisit set on a task that is not a draft.
var ErrNotDraft = errors.New("store: revisit on a task that is not a draft")

// ErrChoiceNotBallot is a replace carrying a choice for a post that is not
// a ballot.
var ErrChoiceNotBallot = errors.New("store: a choice on a post that is not a ballot")

// ErrUnavailable is a call the store could not begin: its file is closed
// or reopening, or its writes are fenced after a commit whose outcome is
// unknown. Nothing of the call ran.
var ErrUnavailable = errors.New("store: unavailable")

// ErrFeedUnserved is never returned: FeedOwner maps it so events.stream's
// union holds the store_unavailable its stand-in writes.
var ErrFeedUnserved = errors.New("store: the change feed is not served by this build")

// Window is one page of a list: up to Limit rows after the row whose
// sort key is After, or before it when Back is set. A nil After starts at
// the first row (the last when Back). As is the identity the page is read
// as: a position opens only for As, live with the generation it had when
// the position was read, in the file that answered it, else the list
// answers ErrCursorMismatch.
type Window struct {
	After []byte
	As    ids.Identity
	Back  bool
	Limit int
}

// ErrCursorMismatch is a list position minted by another file, or for
// another identity or generation than the window's As.
var ErrCursorMismatch = errors.New("store: the cursor was read as another identity or file")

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
// a path thread, Direct for a direct thread; a PostWrite names a direct
// thread by To instead.
type Target struct {
	Kind   rule.ThreadKind
	Path   ids.WorkPath
	Direct ids.Identity
}

// PostWrite is one post by Sender, its names as the request spelled them:
// To is a direct post's target, Names the names a WakeNames post names,
// and NotifyRead the names asked to confirm their read within By. Post
// resolves each in its write transaction, an old name in its window to
// the renamed identity; a To that matches nobody is an *UnknownNameError.
// About says what the post is about; Target is set only on a root, since
// a comment goes to its root's thread. Poll makes a root a poll, and
// Choice is a ballot's option.
type PostWrite struct {
	Poll       *PollWrite
	Subject    string
	Body       string
	Wake       rule.Wake
	To         ids.Name
	Choice     string
	Names      []ids.Name
	NotifyRead []ids.Name
	Target     Target
	About      About
	Sender     ids.Identity
	By         time.Duration
	// SecretWarned records that the post matched a secret pattern, never
	// which one: every reader but its author gets a generic warning.
	SecretWarned bool
}

// About is a post's root, its Kind none on a root itself. ID is the task's
// number or the root post's id. A read resolves Subject, the root post's
// subject or the task's title, and Removed, set when the root is a
// tombstone.
type About struct {
	Subject string
	Kind    rule.AboutKind
	ID      int64
	Removed bool
}

// PollWrite is a new poll: its option keys in order, how long it stays
// open, the live ballot count that wakes its author (0 for none) and the
// task it is about (0 for none).
type PollWrite struct {
	Options     []string
	ClosesIn    time.Duration
	BallotCount int
	Task        ids.Task
}

// Poll is a poll as one reader reads it: every option's live count in
// declared order, its close, whether that has passed at the read, its
// result once closed and the reader's own live ballot.
type Poll struct {
	ClosesAt    time.Time
	Result      *rule.PollResult
	Mine        *MyBallot
	Options     []rule.OptionCount
	BallotCount int
	Task        ids.Task
	Closed      bool
}

// MyBallot is the reader's live ballot in a poll. ReplaceBy is when it
// can no longer be replaced, the earlier of its retract window and the
// poll's close; zero once passed.
type MyBallot struct {
	ReplaceBy time.Time
	Choice    string
	Ref       ids.MessageRef
}

// PollLink is one live poll linked to a task: the poll, its question, its
// close and whether that has passed at the read.
type PollLink struct {
	ClosesAt time.Time
	Question string
	Ref      ids.MessageRef
	Closed   bool
}

// Opened is one task an opening post opens, as the read finds it.
type Opened struct {
	Title     string
	ID        ids.Task
	Comments  int
	Ready     bool
	Following bool
}

// UnknownNameError is a name that matches no identity where one must.
type UnknownNameError struct {
	Name ids.Name
}

func (e *UnknownNameError) Error() string {
	return "store: @" + string(e.Name) + " matches no identity"
}

// Message is a stored post as one reader reads it. A removed post keeps
// its row as a tombstone: Removal is set, and Subject and Body are empty.
// A server post has Status, Actor (0 for none) and the fact fields its
// kind carries: Task, Opens, To, Reason, Count, Counts and Result. A root
// carries Comments, its live agent comments, and Following, whether the
// reader follows it or wrote it. ReplacedAt is, for the sender or a
// posting delegate's parent, the latest replace; for another reader, when
// a replace re-armed its delivery or a stale ack left it unread.
type Message struct {
	At         time.Time
	ReplacedAt time.Time
	Removal    *Removal
	Poll       *Poll
	Result     *rule.PollResult
	Subject    string
	Body       string
	Choice     string
	Wake       rule.Wake
	Status     rule.Status
	Reason     FreedReason
	Target     Target
	Opens      []Opened
	Counts     []rule.OptionCount
	About      About
	ID         ids.Message
	Thread     ids.Thread
	Sender     ids.Identity
	Actor      ids.Identity
	To         ids.Identity
	Task       ids.Task
	Comments   int
	Count      int
	// Seq is the message's place in its readers' delivery order, the key
	// an inbox page sorts and acks by: posts and announcements number
	// their ids apart, so the id is not that order.
	Seq          uint64
	SecretWarned bool
	Following    bool
}

// Identities is every identity m's row names: its sender, actor and
// addressee, a direct thread's other side and a tombstone's remover.
func (m *Message) Identities() []ids.Identity {
	var who []ids.Identity
	for _, id := range []ids.Identity{m.Sender, m.Actor, m.To} {
		if id != 0 {
			who = append(who, id)
		}
	}
	if m.Target.Kind == rule.ThreadDirect {
		who = append(who, m.Target.Direct)
	}
	if m.Removal != nil {
		who = append(who, m.Removal.By)
	}
	return who
}

// Ref is m's typed reference: a poll is a poll wherever it is posted, a
// root in announce an announcement, any other message a post, a ballot or
// status post on a poll in announce included.
func (m *Message) Ref() ids.MessageRef {
	switch {
	case m.Poll != nil:
		return ids.MessageRef{Kind: ids.MessagePoll, ID: m.ID}
	case m.Target.Kind == rule.ThreadAnnounce && m.About.Kind == rule.AboutNone:
		return ids.MessageRef{Kind: ids.MessageAnnouncement, ID: m.ID}
	}
	return ids.MessageRef{Kind: ids.MessagePost, ID: m.ID}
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
	By   ids.Identity
}

// Posted is a post's answer. FollowHint is the thread's path on an
// agent's first post in a path thread none of its rows match, else nil.
// RetractBy is when the sender's retract window closes, zero on a post by
// @user, which no agent retracts. Unmatched are the request's names that
// matched nobody and Renamed its old names, in request order; Names holds
// each Renamed id's current name; all three as resolved in the post's
// transaction. On a comment, Comments and Following are its root's, read
// in that transaction too.
type Posted struct {
	RetractBy  time.Time
	FollowHint *Target
	Names      map[ids.Identity]Named
	Unmatched  []ids.Name
	Renamed    []Renamed
	Message    Message
	Comments   int
	Following  bool
}

// Removal answers: a retract or replace past RetractWindow, one by anyone
// but the sender or its delegate's parent, a replace of a tombstone and a
// replace of a poll.
var (
	ErrRetractClosed  = errors.New("store: the retract window has closed")
	ErrNotSender      = errors.New("store: not the message's sender")
	ErrReplaceRemoved = errors.New("store: the message was removed")
	ErrReplacePoll    = errors.New("store: a poll is not replaced")
)

// Root answers: a ref that names nothing live, a root of another kind than
// the ref names, a root that takes no comments; and on a ballot, a closed
// poll, a voter the poll did not reach, a choice it does not declare and a
// second live ballot.
var (
	ErrRootUnknown       = errors.New("store: nothing live has that id")
	ErrRootKindMismatch  = errors.New("store: the id's root is another kind")
	ErrRootElsewhere     = errors.New("store: the root takes no comments")
	ErrPollClosed        = errors.New("store: the poll has closed")
	ErrPollUnreached     = errors.New("store: the poll did not reach the voter")
	ErrPollChoiceUnknown = errors.New("store: the poll has no such option")
	ErrPollVoted         = errors.New("store: the voter already voted")
)

// RootRef is a root as a refusal's detail names it.
type RootRef struct {
	Kind rule.AboutKind `json:"kind"`
	ID   ids.Root       `json:"id"`
}

// RootError is one of the root answers above with the fact its code's
// detail carries: Root for ErrRootKindMismatch, ClosesAt for
// ErrPollClosed, Options for ErrPollChoiceUnknown and Ballot for
// ErrPollVoted.
type RootError struct {
	ClosesAt time.Time
	Err      error
	Root     *RootRef
	Ballot   *ids.MessageRef
	Options  []string
}

func (e *RootError) Error() string { return e.Err.Error() }

func (e *RootError) Unwrap() error { return e.Err }

// Replace is the sender By's replace of the message Ref names, within
// RetractWindow; Choice, set only on a ballot, changes its option.
type Replace struct {
	Choice       *string
	Subject      string
	Body         string
	Ref          ids.MessageRef
	By           ids.Identity
	SecretWarned bool
}

// Replaced is a replace's answer: the row as its sender reads it, how many
// read deliveries it re-armed, and the instant the retract window closes.
// Changed is false when an otherwise valid replace sends unchanged
// content, and then nothing is written. Names holds the name of every
// identity the row names, read in the same write.
type Replaced struct {
	RetractBy time.Time
	Names     map[ids.Identity]Named
	Message   Message
	Rearmed   int
	Changed   bool
}

// Remove is a removal of the message Ref names by By: Kind deleted is the
// owner's, any message at any time; Kind retracted is the sender's within
// RetractWindow.
type Remove struct {
	Kind RemovalKind
	Ref  ids.MessageRef
	By   ids.Identity
}

// Removed is a removal's answer: the tombstone as its remover reads it,
// with the name of every identity it names, read in the same write. First
// is false for a repeat, which writes nothing.
type Removed struct {
	Names   map[ids.Identity]Named
	Message Message
	First   bool
}

// ThreadDelete is the owner By's delete of thread ID.
type ThreadDelete struct {
	ID ids.Thread
	By ids.Identity
}

// Notice tells a reader that a post or a whole thread it had read was
// removed; it carries no content. Ref is zero for a thread's notice. ID
// orders a reader's notices.
type Notice struct {
	At     time.Time
	Kind   RemovalKind
	Ref    ids.MessageRef
	ID     ids.Notice
	Thread ids.Thread
	By     ids.Identity
}

// InboxPage is an inbox read, which changes nothing: a Window of the
// unread deliveries in Seq order, Total the unread count and Offset the
// unread before the first, and every removal notice not yet acked, in ID
// order. Names holds the current name of every identity they name, read
// in the same read. Head is the newest commit stamp that read saw, zero
// when the file has issued none: the page's ack carries it.
type InboxPage struct {
	Head    time.Time
	Names   map[ids.Identity]Named
	Notices []Notice
	Page    Page[Message]
}

// Ack is one inbox page's ack: its deliveries from seq Lo to Hi (none
// when both are 0), its notices up to NoticeThrough, the page's
// InboxPage.Head, and At, when it was made.
type Ack struct {
	At            time.Time
	Head          time.Time
	Lo            uint64
	Hi            uint64
	NoticeThrough ids.Notice
}

// HistoryQuery selects the roots of a thread, or of every thread when
// Thread is 0, or with About set the comments on that root, newest first;
// Choice keeps a poll's ballots of one option.
type HistoryQuery struct {
	Choice string
	About  About
	Window Window
	Thread ids.Thread
	// Reader is the reading identity, whose follows, ballots and reads
	// decide each row's following, poll.mine and replaced_at.
	Reader ids.Identity
}

// HistoryPage is a history read. Root is set on an About read while the
// root lives: its post or poll's row, or for a task its id and its opening
// post while that lives.
type HistoryPage struct {
	Root *HistoryRoot
	Page Page[Message]
}

// HistoryRoot is an About read's root.
type HistoryRoot struct {
	Message *Message
	Opened  *Message
	Task    ids.Task
}

// Conversation is a thread as the caller sees it: its last message and
// the caller's unread count in it.
type Conversation struct {
	Target Target
	Last   Message
	Thread ids.Thread
	Unread int
}

// Receipt is one recipient's delivery of a message.
type Receipt struct {
	Read  time.Time
	Who   ids.Identity
	Woken bool
}

// Follow is a voluntary subscription of Who.
type Follow struct {
	Target rule.Target
	Level  rule.Level
	Who    ids.Identity
}

// Reservation is a notice that Holder works on Path.
type Reservation struct {
	Expires time.Time
	Path    ids.WorkPath
	Reason  string
	ID      ids.Reservation
	Holder  ids.Identity
	Task    ids.Task
}

// FreedReason is why a task lost its owner or a reservation its holder.
type FreedReason string

// The reasons a hold is freed: Expired is a reservation's own deadline;
// the others free a task too.
const (
	FreedReleased          FreedReason = "released"
	FreedExpired           FreedReason = "expired"
	FreedLeaseEnded        FreedReason = "lease_ended"
	FreedSessionEnded      FreedReason = "session_ended"
	FreedDelegateRevoked   FreedReason = "delegate_revoked"
	FreedParentTransferred FreedReason = "parent_transferred"
)

// Values lists every FreedReason, in the order the document does.
func (FreedReason) Values() []string {
	return []string{string(FreedReleased), string(FreedExpired), string(FreedLeaseEnded), string(FreedSessionEnded), string(FreedDelegateRevoked), string(FreedParentTransferred)}
}

// Released is a freed reservation's row under its id: who last held Path,
// and since when and why it is free.
type Released struct {
	FreedSince time.Time
	Path       ids.WorkPath
	Reason     FreedReason
	ID         ids.Reservation
	LastHolder ids.Identity
	Task       ids.Task
}

// PathReservations is one OnPath read of a path: Held, a page of its
// holds, and Released.
type PathReservations struct {
	Released []Released
	Held     Page[Reservation]
}

// ReservationHeldError is a reservation refused because another identity
// holds ID on Path, at, above or under the path asked for, until Expires
// for Reason; Holder is its current name.
type ReservationHeldError struct {
	Expires time.Time
	Path    ids.WorkPath
	Holder  ids.Name
	Reason  string
	ID      ids.Reservation
	// Task is the task the reservation is for, 0 for none.
	Task ids.Task
}

func (*ReservationHeldError) Error() string {
	return "store: the path is reserved by another identity"
}

// Reserved is a reservation write's answer: the row, and the current name
// of its holder, read in the write's transaction.
type Reserved struct {
	Names       map[ids.Identity]Named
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
	UnownedSince time.Time
	// Opened is set only on the answer of the write that opened the task:
	// the ref of the opening post it wrote.
	Opened *ids.MessageRef
	// Names is set only on a write's answer: the name of every identity
	// the row names, read in the write's transaction.
	Names         map[ids.Identity]Named
	State         rule.State
	UnownedReason FreedReason
	Path          ids.WorkPath
	Title         string
	Body          string
	Note          string
	Tag           string
	Refs          []string
	NeededBy      []ids.Task
	Needs         []ids.Task
	// Dependants, UnblocksCount and HoldsBack are derived only by a
	// blocking read: the open tasks and drafts that directly need this
	// one, those it alone holds back, and the distinct open tasks and
	// drafts that need it directly or through others.
	Dependants    []Dependant
	UnblocksCount int
	HoldsBack     int
	ID            ids.Task
	// Owner is 0 for none, and always 0 on a draft.
	Owner     ids.Identity
	LastOwner ids.Identity
	// Project is the project the task names, 0 for none; Counted is the
	// one it counts in (CountedIn).
	Project   ids.Project
	Counted   ids.Project
	NeedsDone bool
	Current   bool
	// SecretWarnedTitle and SecretWarnedBody record that the field matched
	// a secret pattern, never which one.
	SecretWarnedTitle bool
	SecretWarnedBody  bool
}

// Dependant is an open task or draft that directly needs a blocking
// read's task. Unblocks is set when that task is its only unfinished
// need; Owner is 0 for none.
type Dependant struct {
	Title    string
	Column   rule.Column
	ID       ids.Task
	Owner    ids.Identity
	Unblocks bool
}

// Identities is every identity t's row names: its owner, the owner it
// last had and its dependants' owners.
func (t *Task) Identities() []ids.Identity {
	var who []ids.Identity
	for _, id := range []ids.Identity{t.Owner, t.LastOwner} {
		if id != 0 {
			who = append(who, id)
		}
	}
	for i := range t.Dependants {
		if t.Dependants[i].Owner != 0 {
			who = append(who, t.Dependants[i].Owner)
		}
	}
	return who
}

// Rule is the part of t the rule package reads.
func (t *Task) Rule() rule.Task {
	return rule.Task{State: t.State, Owner: int64(t.Owner), Current: t.Current, NeedsDone: t.NeedsDone}
}

// TaskCreate is a new task by By. Own makes By its owner in the same write.
type TaskCreate struct {
	Revisit time.Time
	Path    ids.WorkPath
	Title   string
	Body    string
	State   rule.State
	By      ids.Identity
	Project ids.Project
	Own     bool
	// SecretWarnedTitle and SecretWarnedBody are the fields' secret
	// matches, stored on the row.
	SecretWarnedTitle bool
	SecretWarnedBody  bool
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
	Owner        *ids.Name
	Project      *ids.Project
	By           ids.Identity
	ClearBody    bool
	ClearProject bool
	ClearRevisit bool
	// SecretWarnedTitle applies with Title and SecretWarnedBody with Body,
	// each the new text's secret match; ClearBody clears the body's.
	SecretWarnedTitle bool
	SecretWarnedBody  bool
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
	Path          ids.WorkPath
	Blocking      ids.Name
	States        []rule.State
	Columns       []rule.Column
	Window        Window
	Project       ids.Project
	Owner         ids.Identity
	BlockingID    ids.Identity
	Unowned       bool
	Due           bool
}

// Project is a project row with its counts, derived at read.
type Project struct {
	Name      string
	Outcome   string
	Tag       string
	Paths     []ids.WorkPath
	ID        ids.Project
	Remaining int
	Ready     int
	Drafts    int
	Due       int
}

// ProjectUpdate changes the fields that are set; ClearOutcome removes the
// outcome.
type ProjectUpdate struct {
	Name         *string
	Paths        *[]ids.WorkPath
	Outcome      *string
	ClearOutcome bool
}

// ErrLeasesPending is a delegate link asked of a build that serves no
// leases, since a link's deadline is a lease.
var ErrLeasesPending = errors.New("store: leases are not served by this build")

// NameHeldError is a name another identity holds. Reason, the name_held
// answer's reason, is live, dormant, old_name or retired.
type NameHeldError struct {
	Name   ids.Name
	Reason string
}

func (e *NameHeldError) Error() string { return "store: the name is held (" + e.Reason + ")" }

// DelegatesError refuses a key's call from a session whose identity holds
// a spendable delegate link or a live delegate sharing that session, when
// the call names neither a delegate (As) nor Self: a subagent or workflow
// step shares its parent's session, so the call may be one that forgot
// grelot as. Handles are those links' and delegates', sorted.
type DelegatesError struct {
	Handles []ids.Handle
}

func (*DelegatesError) Error() string { return "store: the session's identity has delegates" }

// LinkHash is a delegate link's SHA-256, the only form a store keeps.
type LinkHash [sha256.Size]byte

// HashLink is the stored form of the link secret.
func HashLink(secret string) LinkHash { return sha256.Sum256([]byte(secret)) }

// Grant is a delegate link Parent asks for, named Label; Link is the
// hash of the secret shown once to Parent.
type Grant struct {
	Label  ids.Name
	TTL    time.Duration
	Link   LinkHash
	Parent ids.Identity
}

// Link is a minted delegate link's deadline and the handle its delegate
// registers as.
type Link struct {
	Expires time.Time
	Handle  ids.Handle
}

// Where is where a session runs, as keyed hashes only; an empty field is
// unknown.
type Where struct {
	Machine     string
	Environment string
	Checkouts   []Checkout
}

// Checkout is the working tree of the repo whose canonical root is Repo:
// ID its checkout id, Remote the hash of its remote's key.
type Checkout struct {
	Repo   ids.WorkPath
	ID     string
	Remote string
}

// Registration registers the identity a key's session acts as. Link is
// the hash of a delegate link the write spends, nil for none; TakeOver
// moves a live identity of Name bound to KeyID to Session; Where is where
// the session runs, nil for a delegate, which runs in its parent's.
type Registration struct {
	Link        *LinkHash
	Where       *Where
	Name        ids.Name
	Description string
	Session     string
	KeyID       string
	Paths       []ids.WorkPath
	TakeOver    bool
}

// Identity is an identity row. Tag is built from the binding revision and
// the current open; KeyID is the key it is bound to. Names is set only on
// a write's answer: its parent's name, read in the write's transaction.
type Identity struct {
	Created     time.Time
	Names       map[ids.Identity]Named
	Name        ids.Name
	Description string
	KeyID       string
	Tag         string
	Paths       []ids.WorkPath
	ID          ids.Identity
	Generation  ids.Generation
	Parent      ids.Identity
}

// Identities is the identity id's row names: its parent, if any.
func (id *Identity) Identities() []ids.Identity {
	if id.Parent == 0 {
		return nil
	}
	return []ids.Identity{id.Parent}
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
	Name       ids.Name
	OldKey     string
	NewKey     string
	ID         ids.Identity
	Generation ids.Generation
}

// Daily is a count per day from Days[0], one series per key: DailyPosts
// keys thread kinds.
type Daily[K comparable] struct {
	ByKind map[K][]int64
	Days   []time.Time
}

// Named is an identity's current name; Registered is false for a retired
// identity, Retired then saying why it ended. DormantSince is a dormant
// identity's lease end, zero for a live one.
type Named struct {
	DormantSince time.Time
	Name         ids.Name
	Retired      FreedReason
	Registered   bool
}

// Renamed is an old name a request spelled and the identity it resolved
// to in its window.
type Renamed struct {
	Name ids.Name
	Now  ids.Identity
}

// ErrHoldsWork is a retirement refused while the identity, or a delegate
// it would end, owns an open task or holds a reservation.
var ErrHoldsWork = errors.New("store: the identity holds work")

// ErrHandleRename is a rename that changes a delegate's handle or gives
// another identity a handle, refused: a handle is a delegate's own name.
var ErrHandleRename = errors.New("store: a handle is a delegate's own name")

// ErrDelegateTransfer is a delegate's own transfer, refused: its key moves
// only with its parent's.
var ErrDelegateTransfer = errors.New("store: a delegate's key moves with its parent's")

// Revival revives the dormant identity bound to KeyID and Session, or with
// Name a dormant identity of Where's environment moved to Session; a TTL
// of 0 keeps the store's default lease.
type Revival struct {
	Where   *Where
	Name    ids.Name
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

// The identity states GET /api/me answers.
const (
	StateLive    = "live"
	StateDormant = "dormant"
	StateNone    = "none"
)

// MeQuery asks who acts for KeyID and Session, or, with ID set, reads that
// identity, as for a session acting as @user. Proc names the caller's CLI
// process, for the take-over hint of a key acting for no identity.
type MeQuery struct {
	KeyID   string
	Session string
	Proc    string
	ID      ids.Identity
}

// ActQuery is what a call was admitted with: a machine key, KeyID, with
// the identity headers it sent, or, with Key false, a person's session,
// which acts as @user.
type ActQuery struct {
	KeyID   string
	Session string
	As      string
	Key     bool
	Self    bool
}

// Revision is an identity row's generation and binding revision. A
// take-over and a revive onto another session advance the generation,
// and every transfer the binding revision.
type Revision struct {
	Generation int64
	Binding    uint64
}

// Bound is what a call resolves to: the identity ID it acts as and, for a
// key, the identity Through its key and session are bound to, with each
// row's revision as it was admitted, Acts and Session. ID differs from
// Through only when Grelot-As names a live delegate of Through; Grelot-As
// naming Through itself acts as Through. The chain has no third link: a
// delegate mints no delegate.
type Bound struct {
	ID      ids.Identity
	Through ids.Identity
	Acts    Revision
	Session Revision
}

// Acting is the binding a key's call was admitted under: the query its
// key and identity headers made and what it resolved to.
type Acting struct {
	Query ActQuery
	Bound
}

type actingKey struct{}

// WithActing answers ctx carrying a copy of a, the binding a key's call
// was admitted under.
func WithActing(ctx context.Context, a *Acting) context.Context {
	return context.WithValue(ctx, actingKey{}, *a)
}

// ActingOf answers the binding WithActing put on ctx.
func ActingOf(ctx context.Context) (Acting, bool) {
	a, ok := ctx.Value(actingKey{}).(Acting)
	return a, ok
}

// Me is GET /api/me's row. State none has only Hint, the take-over line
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
	Current      ids.Task
	Push         bool
}

// IdentityPatch changes the fields it sets on an identity; a zero Lease
// renews nothing, a nil Where keeps the recorded one.
type IdentityPatch struct {
	Name        *ids.Name
	Description *string
	Paths       *[]ids.WorkPath
	Where       *Where
	Lease       time.Time
}

// Revoked is a delegate revoke's answer: the delegates it ended, with
// their names read in the same write, and whether an unspent link went.
type Revoked struct {
	Names map[ids.Identity]Named
	Ended []ids.Identity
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
	Shown  *ids.MessageRef
	Wake   string
	Unread Unread
	Block  bool
	Down   bool
}
