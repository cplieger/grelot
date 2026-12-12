// Package server serves grelot's API: the rows of its httpwire table and
// the handlers behind them, over the stores declared here.
package server

import (
	"context"
	"time"

	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Identities answers the name each identity holds and who a call acts as.
// No request name is resolved here: each store resolves the names a call
// spells inside the transaction that commits or reads what they decide.
type Identities interface {
	// Names answers each id's current name and, for a dormant identity,
	// its lease end; an id with no row is absent.
	Names(ctx context.Context, ids []wire.IdentityID) (map[wire.IdentityID]store.Named, error)
	// Act answers the identity a call admitted as p acts as under a: a
	// session naming no identity acts as @user. store.ErrNotFound is none.
	Act(ctx context.Context, p Principal, a Acting) (wire.IdentityID, error)
}

// Messages is the message store, built on bolttable.
type Messages interface {
	// Post resolves p's names and commits the post in one transaction.
	Post(ctx context.Context, p *store.PostWrite) (store.Posted, error)
	// Remove tombstones a post or an announcement and answers it, first
	// true; a repeat answers the tombstone unchanged with first false.
	Remove(ctx context.Context, r store.Remove) (m store.Message, first bool, err error)
	// DeleteThread removes a thread with its posts in one write;
	// store.ErrNotFound for a missing or already deleted one, so a repeat
	// is never counted again.
	DeleteThread(ctx context.Context, d store.ThreadDelete) error
	// Replace commits r in one write and answers the row as its sender
	// reads it; a repeat answers Changed false and writes nothing.
	Replace(ctx context.Context, r store.Replace) (store.Replaced, error)
	// History answers q's page and, on an About read, its root.
	History(ctx context.Context, q *store.HistoryQuery) (store.HistoryPage, error)
	Conversations(ctx context.Context, who wire.IdentityID, w store.Window) (store.Page[store.Conversation], error)
	// Inbox answers who's unread deliveries in w and its removal notices,
	// writing nothing; Ack applies one page's ack to who in one write.
	Inbox(ctx context.Context, who wire.IdentityID, w store.Window) (store.InboxPage, error)
	Ack(ctx context.Context, who wire.IdentityID, a store.Ack) error
	// Unread counts who's deliveries past its read, writing nothing.
	Unread(ctx context.Context, who wire.IdentityID) (store.Unread, error)
	// Receipts answers the deliveries of the one message ref names;
	// store.ErrNotFound when it names none.
	Receipts(ctx context.Context, ref wire.MessageRef) ([]store.Receipt, error)
	// Follow and Unfollow resolve a task or post target to its root, a
	// *store.RootError when none fits.
	Follow(ctx context.Context, f store.Follow) error
	Unfollow(ctx context.Context, f store.Follow) error
	// TaskPolls answers every live poll linked to task, newest first, in
	// a read of its own: a missing task answers none.
	TaskPolls(ctx context.Context, task wire.TaskID) ([]store.PollLink, error)
}

// Reservations is the reservation store, built on bolttable. A write
// answers its names with its row, so a committed write reads nothing
// after the commit that could fail it.
type Reservations interface {
	Reserve(ctx context.Context, r *store.Reservation) (store.Reserved, error)
	// Renew moves the reservation's expiry to until.
	Renew(ctx context.Context, id wire.ReservationID, by wire.IdentityID, until time.Time) (store.Reserved, error)
	Release(ctx context.Context, id wire.ReservationID, by wire.IdentityID) error
	Reservations(ctx context.Context, holder wire.IdentityID, w store.Window) (store.Page[store.Reservation], error)
	// OnPath answers every identity's reservations on path, above it or
	// under it, and the released rows overlapping it, in one read.
	OnPath(ctx context.Context, path wire.WorkPath, w store.Window) (store.PathReservations, error)
	// Holders answers the reservations on each path or above it that
	// another identity than by holds, by's delegate parent apart too, the
	// ones the file-write guard names.
	Holders(ctx context.Context, paths []wire.WorkPath, by wire.IdentityID) ([]store.Reservation, error)
}

// Tasks is the task and project store, built on bolttable; until that
// store exists only the fixture under the fixture build tag fills it. Every
// write runs the rule package's checks in its own transaction and answers
// a *rule.RefusalError for a refused call, store.ErrNotFound for a missing
// row, store.ErrStale for a tag that no longer matches and a
// *store.UnknownNameError for a name that matches no identity.
type Tasks interface {
	CreateTask(ctx context.Context, c *store.TaskCreate) (store.Task, error)
	Task(ctx context.Context, id wire.TaskID) (store.Task, error)
	Tasks(ctx context.Context, q *store.TaskQuery) (store.Page[store.Task], error)
	// UpdateTask compares tag with the task's current one in the write
	// that applies u, answering store.ErrStale on a mismatch, and
	// store.ErrNotDraft for a revisit on an open or closed task.
	UpdateTask(ctx context.Context, id wire.TaskID, tag string, u *store.TaskUpdate) (store.Task, error)
	// Act applies c to the task; start also makes it the caller's current
	// task in the same write, moving the pointer off the previous one.
	Act(ctx context.Context, id wire.TaskID, c rule.Call, start bool) (store.Task, error)
	// Close applies c, a done or a drop, and records note on the task in
	// the same write; an empty note records none.
	Close(ctx context.Context, id wire.TaskID, c rule.Call, note string) (store.Task, error)
	// Give hands by's task to the identity to names, resolved in the
	// write; a name that matches nobody is a *store.UnknownNameError.
	Give(ctx context.Context, id wire.TaskID, by wire.IdentityID, to wire.Name) (store.Task, error)
	// Wait records who's wait on the task, which wakes it only when the
	// task is done or dropped; a repeat changes nothing.
	Wait(ctx context.Context, id wire.TaskID, who wire.IdentityID) (store.Task, error)
	Link(ctx context.Context, id, needs wire.TaskID) (store.Task, error)
	Unlink(ctx context.Context, id, needs wire.TaskID) (store.Task, error)
	CreateProject(ctx context.Context, p *store.Project) (store.Project, error)
	Projects(ctx context.Context, w store.Window) (store.Page[store.Project], error)
	// UpdateProject compares tag with the project's current one in the
	// write that applies u, answering store.ErrStale on a mismatch.
	UpdateProject(ctx context.Context, id wire.ProjectID, tag string, u *store.ProjectUpdate) (store.Project, error)
}

// Agents is the identity and delegate store, built on bolttable.
type Agents interface {
	// Delegate mints a delegate link; store.ErrLeasesPending on a build
	// with no leases.
	Delegate(ctx context.Context, g *store.Grant) (store.Link, error)
	// Register spends r.Link, if any, in the write that registers; an
	// unknown or spent link, or one presented by a key other than its
	// parent's bound key, is store.ErrNotFound, a held name a
	// *store.NameHeldError.
	Register(ctx context.Context, r *store.Registration) (store.Registered, error)
	Identities(ctx context.Context, w store.Window) (store.Page[store.Identity], error)
	// Transfer resolves t.Name as a current name in its transaction:
	// a *store.UnknownNameError when it names nobody, store.ErrNameMismatch
	// when it names another identity than t.ID.
	Transfer(ctx context.Context, tag string, t *store.Transfer) (store.Identity, error)
	// Revive makes a dormant identity live for r.Session: store.ErrNotFound
	// when none is bound to the pair and r.Name names none, a
	// *store.NameHeldError when its name is held now.
	Revive(ctx context.Context, r *store.Revival) (store.Revived, error)
	// Me answers who acts for q, with no side effect; q.ID set reads that
	// identity, as for a session acting as @user.
	Me(ctx context.Context, q MeQuery) (store.Me, error)
	// Set applies p to id; a held new name is a *store.NameHeldError.
	Set(ctx context.Context, id wire.IdentityID, p *store.IdentityPatch) (store.Identity, error)
	// Retire retires id and ends its delegates in one write, or writes
	// nothing and answers store.ErrHoldsWork.
	Retire(ctx context.Context, id wire.IdentityID) error
	// Revoke revokes parent's unspent link of label and ends the delegate
	// registered from it, freeing its work.
	Revoke(ctx context.Context, parent wire.IdentityID, label wire.Name) (store.Revoked, error)
}

// MeQuery is who GET /api/v1/me asks about: ID for a session's @user, else
// the identity acting for KeyID and Session.
type MeQuery struct {
	store.MeQuery
	ID wire.IdentityID
}

// Hooks is what the hooks report at session and turn boundaries.
type Hooks interface {
	// Lifecycle applies event to id; agentID is the subagent a
	// subagent_stop names.
	Lifecycle(ctx context.Context, id wire.IdentityID, event store.LifecycleEvent, agentID string) error
	// Hold answers the stop hook's hold and marks nothing read; last says
	// the host runs no second stop hook this turn.
	Hold(ctx context.Context, id wire.IdentityID, last bool) (store.Held, error)
}

// Wakes is the agents' wake source. Watch registers who's watch before
// the wait reads the inbox: wake receives after each later commit that
// woke who, and stop ends the watch.
type Wakes interface {
	Watch(who wire.IdentityID) (wake <-chan struct{}, stop func())
}

// Stats answers the store scans the statistics read.
type Stats interface {
	DailyPosts(ctx context.Context, from time.Time, days int) (store.Daily[rule.ThreadKind], error)
}
