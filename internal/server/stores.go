// Package server serves grelot's API: the rows of its httpwire table and
// the handlers behind them, over the stores declared here.
package server

import (
	"context"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Identities answers the name each identity holds and who a call acts as.
// No request name is resolved here: each store resolves the names a call
// spells inside the transaction that commits or reads what they decide.
type Identities interface {
	// Names answers each id's current name; an id with no row is absent.
	Names(ctx context.Context, ids []wire.IdentityID) (map[wire.IdentityID]store.Named, error)
	// Act answers the identity a call admitted as p acts as under a: a
	// session naming no identity acts as @user. store.ErrNotFound is none.
	Act(ctx context.Context, p Principal, a Acting) (wire.IdentityID, error)
}

// Messages is the message store S3 builds on bolttable. Remove,
// DeleteThread, Follow and Unfollow compare their input's incarnation's
// history half with the current one in the write's transaction and answer
// store.ErrIncarnationChanged, changing nothing, on a mismatch.
type Messages interface {
	// Post resolves p's names and commits the post in one transaction.
	Post(ctx context.Context, p *store.PostWrite) (store.Posted, error)
	// Remove tombstones a post or an announcement and answers it, first
	// true; a repeat answers the tombstone unchanged with first false.
	Remove(ctx context.Context, r store.Remove) (m store.Message, first bool, err error)
	// DeleteThread removes a thread with its posts in one write;
	// store.ErrTaskThread for a task's thread, store.ErrNotFound for a
	// missing or already deleted one, so a repeat is never counted again.
	DeleteThread(ctx context.Context, d store.ThreadDelete) error
	History(ctx context.Context, q *store.HistoryQuery) (store.Page[store.Message], error)
	Conversations(ctx context.Context, who wire.IdentityID, w store.Window) (store.Page[store.Conversation], error)
	// Inbox answers who's unread deliveries in commit order and its removal
	// notices, which the read deletes; Ack marks read every delivery of
	// who's committed at or before the message through names.
	Inbox(ctx context.Context, who wire.IdentityID, limit int) (store.Inbox, error)
	Ack(ctx context.Context, who wire.IdentityID, through wire.MessageRef) error
	// Receipts answers the deliveries of the one message ref names;
	// store.ErrNotFound when it names none.
	Receipts(ctx context.Context, ref wire.MessageRef) ([]store.Receipt, error)
	Follow(ctx context.Context, f store.Follow) error
	Unfollow(ctx context.Context, f store.Follow) error
}

// Reservations is the reservation store S3 builds on bolttable.
type Reservations interface {
	Reserve(ctx context.Context, r *store.Reservation) (store.Reservation, error)
	// Renew moves the reservation's expiry to until.
	Renew(ctx context.Context, id wire.ReservationID, by wire.IdentityID, until time.Time) (store.Reservation, error)
	Release(ctx context.Context, id wire.ReservationID, by wire.IdentityID) error
	Reservations(ctx context.Context, holder wire.IdentityID, w store.Window) (store.Page[store.Reservation], error)
	// Holders answers the reservations on each path or above it.
	Holders(ctx context.Context, paths []wire.WorkPath) ([]store.Reservation, error)
}

// Tasks is the task and project store: S4 builds it on bolttable, and
// before S4 only the fixture under the fixture build tag fills it. Every
// write runs the rule package's checks in its own transaction and answers
// a *rule.RefusalError for a refused call, store.ErrNotFound for a missing
// row, store.ErrStale for a tag that no longer matches, a
// *store.UnknownNameError for a name that matches no identity and
// store.ErrIncarnationChanged when an action's inc names another history
// than the current one.
type Tasks interface {
	CreateTask(ctx context.Context, c *store.TaskCreate) (store.Task, error)
	Task(ctx context.Context, id wire.TaskID) (store.Task, error)
	Tasks(ctx context.Context, q *store.TaskQuery) (store.Page[store.Task], error)
	// PatchTask answers store.ErrNotDraft for a revisit on an open or
	// closed task.
	PatchTask(ctx context.Context, id wire.TaskID, tag httpwire.Tag, p *store.TaskPatch) (store.Task, error)
	// Act applies c to the task; start also makes it the caller's current
	// task in the same write, moving the pointer off the previous one.
	Act(ctx context.Context, id wire.TaskID, inc wire.Incarnation, c rule.Call, start bool) (store.Task, error)
	// Give hands by's task to the identity to names, resolved in the
	// write; a name that matches nobody is a *store.UnknownNameError.
	Give(ctx context.Context, id wire.TaskID, inc wire.Incarnation, by wire.IdentityID, to wire.Name) (store.Task, error)
	// Wait records who's wait on the task, which wakes it only when the
	// task is done or dropped; a repeat changes nothing.
	Wait(ctx context.Context, id wire.TaskID, inc wire.Incarnation, who wire.IdentityID) (store.Task, error)
	Link(ctx context.Context, id wire.TaskID, inc wire.Incarnation, needs wire.TaskID) (store.Task, error)
	Unlink(ctx context.Context, id wire.TaskID, inc wire.Incarnation, needs wire.TaskID) (store.Task, error)
	CreateProject(ctx context.Context, p *store.Project) (store.Project, error)
	Projects(ctx context.Context, w store.Window) (store.Page[store.Project], error)
	PatchProject(ctx context.Context, id wire.ProjectID, tag httpwire.Tag, p store.ProjectPatch) (store.Project, error)
}

// Agents is the identity and delegate store S3 builds on bolttable.
type Agents interface {
	// Delegate mints a delegate link; store.ErrLeasesPending on a build
	// with no leases.
	Delegate(ctx context.Context, g *store.Grant) (store.Link, error)
	// Register spends r.Link, if any, in the write that registers; an
	// unknown or spent link is store.ErrNotFound, a held name a
	// *store.NameHeldError.
	Register(ctx context.Context, r *store.Registration) (store.Registered, error)
	Identities(ctx context.Context, w store.Window) (store.Page[store.Identity], error)
	// Confirm confirms every item in one transaction, or none: a tag or key
	// id that moved is store.ErrStale.
	Confirm(ctx context.Context, items []store.Confirmation) error
	// Transfer resolves t.Name as a current name in its transaction:
	// a *store.UnknownNameError when it names nobody, store.ErrNameMismatch
	// when it names another identity than t.ID.
	Transfer(ctx context.Context, tag httpwire.Tag, t *store.Transfer) (store.Identity, error)
}

// Doorbell is the agents' wake: Wait holds until who has a wake-eligible
// delivery past its last inbox read, or for at most d; a ctx that ends
// first answers false and no error, so a stopping server answers the wait.
type Doorbell interface {
	Wait(ctx context.Context, who wire.IdentityID, d time.Duration) (rung bool, err error)
}

// Stats answers the store scans the statistics read.
type Stats interface {
	DailyPosts(ctx context.Context, from time.Time, days int) (store.Daily[rule.ThreadKind], error)
	DailyRemovals(ctx context.Context, from time.Time, days int) (store.Daily[store.RemovalKind], error)
}
