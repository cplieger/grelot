package product

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Tasks is the product file's task store.
type Tasks struct{ f *File }

// Tasks answers the file's task store.
func (f *File) Tasks() *Tasks { return &Tasks{f: f} }

// keyedTask is a task row under its id.
type keyedTask struct {
	taskRow
	id int64
}

func taskAt(r *bolttable.ReadTx, id int64) (keyedTask, error) {
	row, found, err := tasks.Get(r, id)
	switch {
	case err != nil:
		return keyedTask{}, err
	case !found:
		return keyedTask{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	return keyedTask{taskRow: row, id: id}, nil
}

// liveCaller is the live identity id, store.ErrNotFound for any other.
func liveCaller(r *bolttable.ReadTx, id int64, now time.Time) (keyed, error) {
	row, found, err := identityAt(r, id)
	switch {
	case err != nil:
		return keyed{}, err
	case !found || !row.live(now):
		return keyed{}, store.ErrNotFound
	}
	return row, nil
}

// current reports whether the task id is its owner's current task: a
// by_current_task hit counts once Row confirms its identity row still
// produces it. A failed read, or a dangling or stale entry, is the
// store's outage, never a task that is or is not current.
func current(r *bolttable.ReadTx, id int64) (bool, error) {
	hit, found, err := byCurrentTask.Lookup(r, ordkey.AppendInt64(nil, id))
	if err == nil && found {
		_, found, err = byCurrentTask.Row(r, hit)
	}
	if err != nil {
		return false, unavailable(err)
	}
	return found, nil
}

func (t *taskRow) ready() bool {
	return t.State == rule.Open && t.Owner == 0 && t.NeedsDone
}

// needsDone reports whether every task t needs is done.
func needsDone(r *bolttable.ReadTx, t *taskRow) (bool, error) {
	for _, n := range t.Needs {
		need, found, err := tasks.Get(r, n)
		if err != nil {
			return false, err
		}
		if !found || need.State != rule.Done {
			return false, nil
		}
	}
	return true, nil
}

// dependants is every task that needs id, by id.
func dependants(r *bolttable.ReadTx, id int64) ([]keyedTask, error) {
	var out []keyedTask
	err := tasksNeededBy.Scan(r, bolttable.Exact(ordkey.AppendInt64(nil, id)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := tasksNeededBy.Row(r, hit)
		if found {
			out = append(out, keyedTask{taskRow: row, id: hit.RowKey})
		}
		return err == nil, err
	})
	slices.SortFunc(out, func(a, b keyedTask) int { return int(a.id - b.id) })
	return out, err
}

func unfinished(s rule.State) bool { return s == rule.Open || s == rule.Draft }

// viewOf is t as the store answers it under the open's epoch.
func viewOf(r *bolttable.ReadTx, t *keyedTask, epoch [16]byte) (store.Task, error) {
	v := store.Task{
		Closed: t.Closed, Updated: t.Updated, Created: t.Created, ReadySince: t.ReadySince, Revisit: t.Revisit,
		UnownedSince: t.UnownedSince, UnownedReason: t.UnownedReason, State: t.State, Path: t.Path, Title: t.Title, Body: t.Body,
		Note: t.Note, Tag: tagOf(epoch, t.Rev), Refs: slices.Clone(t.Refs), Needs: idsAs[ids.Task](t.Needs), ID: ids.Task(t.id),
		Owner: ids.Identity(t.Owner), LastOwner: ids.Identity(t.LastOwner), Project: ids.Project(t.Project), Counted: ids.Project(t.Counted),
		NeedsDone: t.NeedsDone, SecretWarnedTitle: t.SecretWarnedTitle, SecretWarnedBody: t.SecretWarnedBody,
	}
	ds, err := dependants(r, t.id)
	if err != nil {
		return store.Task{}, err
	}
	for i := range ds {
		v.NeededBy = append(v.NeededBy, ids.Task(ds[i].id))
	}
	v.Current, err = current(r, t.id)
	return v, err
}

func idsAs[T ~int64](in []int64) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	for i, v := range in {
		out[i] = T(v)
	}
	return out
}

// Task answers the task id, or store.ErrNotFound.
func (s *Tasks) Task(ctx context.Context, id ids.Task) (store.Task, error) {
	var out store.Task
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		t, err := taskAt(r, int64(id))
		if err != nil {
			return err
		}
		out, err = viewOf(r, &t, s.f.live.Epoch())
		return err
	})
	return out, err
}

// Tasks answers the tasks q selects by id ascending, in one read; a
// blocking read answers its rows by HoldsBack, then UnblocksCount, most
// first, then id.
func (s *Tasks) Tasks(ctx context.Context, q *store.TaskQuery) (store.Page[store.Task], error) {
	var out store.Page[store.Task]
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		l, err := listOf(r, q, s.f.live.Epoch(), now)
		if err != nil {
			return err
		}
		var rows []store.Task
		err = tasks.Scan(r, bolttable.Range{}, func(id int64, v *taskRow) (bool, error) {
			view, keep, lerr := l.row(r, &keyedTask{taskRow: *v, id: id})
			if keep {
				rows = append(rows, view)
			}
			return lerr == nil, lerr
		})
		if err != nil {
			return err
		}
		pos := func(t *store.Task) []byte { return ordkey.AppendInt64(nil, int64(t.ID)) }
		if l.blocking != 0 {
			pos = blockingPosition
			slices.SortFunc(rows, func(a, b store.Task) int { return bytes.Compare(pos(&a), pos(&b)) })
		}
		out, err = paged(s.f, r, q.Window, now, rows, pos)
		return err
	})
	return out, err
}

// taskList is one list read: its query, the project whose members it
// keeps (nil for none) and the identity a blocking read names (0 for
// none).
type taskList struct {
	now      time.Time
	q        *store.TaskQuery
	member   *store.Project
	blocking ids.Identity
	epoch    [16]byte
}

func listOf(r *bolttable.ReadTx, q *store.TaskQuery, epoch [16]byte, now time.Time) (taskList, error) {
	l := taskList{now: now, q: q, epoch: epoch}
	var err error
	if l.blocking, err = blockingOf(r, q, now); err != nil {
		return l, err
	}
	l.member, err = memberOf(r, q.Project)
	return l, err
}

// row is t's view and whether the list keeps it.
func (l *taskList) row(r *bolttable.ReadTx, t *keyedTask) (store.Task, bool, error) {
	view, err := viewOf(r, t, l.epoch)
	if err != nil || !selects(l.q, &view, l.now) || l.member != nil && !l.member.Member(view.Path, view.Project) {
		return view, false, err
	}
	if l.blocking == 0 {
		return view, true, nil
	}
	return blockingView(r, &view, l.blocking, l.epoch)
}

// memberOf is the project id whose tasks a list keeps, nil for none; a
// project no row holds keeps only the tasks naming it, which are none.
func memberOf(r *bolttable.ReadTx, id ids.Project) (*store.Project, error) {
	if id == 0 {
		return nil, nil
	}
	p, err := projectAt(r, id)
	if errors.Is(err, store.ErrNotFound) {
		return &store.Project{ID: id}, nil
	}
	return &p, err
}

// blockingOf is the identity q's blocking read names, resolved by its
// current name in r, 0 for a read that is not one; a name no identity
// holds is a *store.UnknownNameError.
func blockingOf(r *bolttable.ReadTx, q *store.TaskQuery, now time.Time) (ids.Identity, error) {
	if q.Blocking == "" {
		return q.BlockingID, nil
	}
	who, _, found, err := resolveName(r, q.Blocking, now, true)
	switch {
	case err != nil:
		return 0, err
	case !found:
		return 0, &store.UnknownNameError{Name: q.Blocking}
	}
	return who, nil
}

// blockingView is t with its blocking fields, and whether t is an open
// task of owner that an open task or draft directly needs.
func blockingView(r *bolttable.ReadTx, t *store.Task, owner ids.Identity, epoch [16]byte) (store.Task, bool, error) {
	if t.State != rule.Open || t.Owner != owner {
		return *t, false, nil
	}
	v := *t
	var err error
	if v.Dependants, err = directDependants(r, t.ID, epoch); err != nil || len(v.Dependants) == 0 {
		return *t, false, err
	}
	for i := range v.Dependants {
		if v.Dependants[i].Unblocks {
			v.UnblocksCount++
		}
	}
	v.HoldsBack, err = holdsBack(r, t.ID)
	return v, err == nil, err
}

// directDependants is the open tasks and drafts that need the task id.
func directDependants(r *bolttable.ReadTx, id ids.Task, epoch [16]byte) ([]store.Dependant, error) {
	ds, err := dependants(r, int64(id))
	if err != nil {
		return nil, err
	}
	var out []store.Dependant
	for i := range ds {
		if !unfinished(ds[i].State) {
			continue
		}
		d, err := dependantOf(r, &ds[i], id, epoch)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// holdsBack counts the distinct open tasks and drafts that need the task
// id directly or through others, walking needed_by as rule.Chain does.
func holdsBack(r *bolttable.ReadTx, id ids.Task) (int, error) {
	_, neededBy, err := rule.Chain(graph{r}, itoa(int64(id)))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range neededBy {
		k, err := strconv.ParseInt(h.ID, 10, 64)
		if err != nil {
			return 0, err
		}
		o, err := taskAt(r, k)
		if err != nil {
			return 0, err
		}
		if unfinished(o.State) {
			n++
		}
	}
	return n, nil
}

// dependantOf is o as a dependant of the task need, unblocking it when
// every other need of o is done.
func dependantOf(r *bolttable.ReadTx, o *keyedTask, need ids.Task, epoch [16]byte) (store.Dependant, error) {
	view, err := viewOf(r, o, epoch)
	if err != nil {
		return store.Dependant{}, err
	}
	others := o.taskRow
	others.Needs = slices.DeleteFunc(slices.Clone(o.Needs), func(n int64) bool { return n == int64(need) })
	unblocks, err := needsDone(r, &others)
	return store.Dependant{Title: o.Title, Column: view.Rule().Column(), ID: view.ID, Owner: view.Owner, Unblocks: unblocks}, err
}

// blockingPosition orders a blocking read: HoldsBack, then
// UnblocksCount, both most first, then id.
func blockingPosition(t *store.Task) []byte {
	b := ordkey.AppendInt64Desc(nil, int64(t.HoldsBack))
	b = ordkey.AppendInt64Desc(b, int64(t.UnblocksCount))
	return ordkey.AppendInt64(b, int64(t.ID))
}

func selects(q *store.TaskQuery, t *store.Task, now time.Time) bool {
	switch {
	case q.Path != "" && t.Path != q.Path,
		len(q.States) > 0 && !slices.Contains(q.States, t.State),
		len(q.Columns) > 0 && !slices.Contains(q.Columns, t.Rule().Column()),
		q.Owner != 0 && t.Owner != q.Owner,
		q.Unowned && t.Owner != 0,
		q.Due && !due(t, now),
		!q.UpdatedBefore.IsZero() && !t.Updated.Before(q.UpdatedBefore),
		!q.Since.IsZero() && t.Updated.Before(q.Since):
		return false
	}
	return true
}

func due(t *store.Task, now time.Time) bool {
	return t.State == rule.Draft && !t.Revisit.IsZero() && !t.Revisit.After(now)
}

// CreateTask records a draft or an open task, owned by c.By when c.Own,
// with its creator's follow and its status post in the same write: an
// open task's opening post, answered as Opened, or a draft's drafted.
func (s *Tasks) CreateTask(ctx context.Context, c *store.TaskCreate) (store.Task, error) {
	var out store.Task
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		ch, err := created(tx, c)
		if err != nil {
			return err
		}
		err = subscriptions.Put(tx, subKey{Target: taskTarget(ch.after.id), Who: ch.actor, Reason: rule.ReasonFollow}, &subscriptionRow{})
		if err != nil {
			return err
		}
		err = ch.commit()
		if err != nil {
			return err
		}
		if out, err = viewOf(tx.Read(), &ch.after, s.f.live.Epoch()); err != nil {
			return err
		}
		out.Opened = ch.opened
		out.Names, err = namedOf(tx.Read(), out.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

// created is the change c makes, every refusal decided before its id is
// drawn.
func created(tx *bolttable.Tx, c *store.TaskCreate) (taskChange, error) {
	if err := rule.CheckCreate(c.State, c.Own); err != nil {
		return taskChange{}, err
	}
	if !c.Revisit.IsZero() && c.State != rule.Draft {
		return taskChange{}, store.ErrNotDraft
	}
	now := nowOf(tx)
	by, err := liveCaller(tx.Read(), int64(c.By), now)
	if err != nil {
		return taskChange{}, err
	}
	err = projectExists(tx.Read(), c.Project)
	if err != nil {
		return taskChange{}, err
	}
	id, err := nextID(tx, tasks, "work.tasks")
	if err != nil {
		return taskChange{}, err
	}
	t := keyedTask{
		id: id, Created: now, Path: c.Path, Title: c.Title, Body: c.Body, State: c.State, Revisit: c.Revisit, Creator: by.id, Project: int64(c.Project),
		SecretWarnedTitle: c.SecretWarnedTitle, SecretWarnedBody: c.SecretWarnedBody, NeedsDone: true,
	}
	if c.Own {
		t.Owner = by.id
	}
	return taskChange{tx: tx, actor: by.id, before: taskRow{State: c.State}, after: t, created: true}, nil
}

func taskTarget(id int64) rule.Target { return rule.Target{Kind: rule.TargetTask, Key: itoa(id)} }

// UpdateTask applies u if tag is the task's current tag, with the checks
// and effects of the action rows.
func (s *Tasks) UpdateTask(ctx context.Context, id ids.Task, tag string, u *store.TaskUpdate) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		if tag != cur.Tag {
			return taskChange{}, store.ErrStale
		}
		owner, err := updateChecks(tx, u)
		if err != nil {
			return taskChange{}, err
		}
		next, err := u.Moved(&cur, owner)
		if err != nil {
			return taskChange{}, err
		}
		if (u.Revisit != nil || u.ClearRevisit) && next.State != rule.Draft {
			return taskChange{}, store.ErrNotDraft
		}
		u.Edit(&next)
		after := *t
		after.State, after.Owner, after.Title, after.Body, after.Revisit = next.State, int64(next.Owner), next.Title, next.Body, next.Revisit
		after.Refs, after.Project = next.Refs, int64(next.Project)
		after.SecretWarnedTitle, after.SecretWarnedBody = next.SecretWarnedTitle, next.SecretWarnedBody
		return taskChange{tx: tx, actor: int64(u.By), before: t.taskRow, after: after, current: next.Current}, nil
	})
}

// updateChecks refuses u for a caller that is not live or a project no
// row holds, and resolves the owner it names in its transaction, nil for
// none.
func updateChecks(tx *bolttable.Tx, u *store.TaskUpdate) (*ids.Identity, error) {
	if _, err := liveCaller(tx.Read(), int64(u.By), nowOf(tx)); err != nil {
		return nil, err
	}
	if u.Project != nil {
		if err := projectExists(tx.Read(), *u.Project); err != nil {
			return nil, err
		}
	}
	if u.Owner == nil {
		return nil, nil
	}
	who, _, found, err := resolveName(tx.Read(), *u.Owner, nowOf(tx), false)
	switch {
	case err != nil:
		return nil, err
	case !found:
		return nil, &store.UnknownNameError{Name: *u.Owner}
	}
	return &who, nil
}

// Act applies c to the task; start also makes it the caller's current
// task in the same write, moving the pointer off the previous one.
func (s *Tasks) Act(ctx context.Context, id ids.Task, c rule.Call, start bool) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		return applied(tx, t, &cur, c, start)
	})
}

// Close applies c, a done or a drop, and records a non-empty note when
// the call changes the task.
func (s *Tasks) Close(ctx context.Context, id ids.Task, c rule.Call, note string) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		ch, err := applied(tx, t, &cur, c, false)
		if err == nil && note != "" && ch.after.State != t.State {
			ch.after.Note = note
		}
		return ch, err
	})
}

// Give hands by's task to the identity to names, resolved in the write.
func (s *Tasks) Give(ctx context.Context, id ids.Task, by ids.Identity, to ids.Name) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		who, _, found, err := resolveName(tx.Read(), to, nowOf(tx), false)
		if err != nil {
			return taskChange{}, err
		}
		if !found {
			return taskChange{}, &store.UnknownNameError{Name: to}
		}
		return applied(tx, t, &cur, rule.Call{Action: rule.ActionGive, Caller: int64(by), To: int64(who)}, false)
	})
}

// applied is the change c, and with start a start, makes to t.
func applied(tx *bolttable.Tx, t *keyedTask, cur *store.Task, c rule.Call, start bool) (taskChange, error) {
	if _, err := liveCaller(tx.Read(), c.Caller, nowOf(tx)); err != nil {
		return taskChange{}, err
	}
	r, _, err := rule.Apply(cur.Rule(), c)
	if err == nil && start && c.Action != rule.ActionStart {
		r, _, err = rule.Apply(r, rule.Call{Action: rule.ActionStart, Caller: c.Caller})
	}
	if err != nil {
		return taskChange{}, err
	}
	after := *t
	after.State, after.Owner = r.State, r.Owner
	return taskChange{tx: tx, actor: c.Caller, before: t.taskRow, after: after, current: r.Current}, nil
}

// Wait records who's wait on an open or draft task; a repeat changes
// nothing.
func (s *Tasks) Wait(ctx context.Context, id ids.Task, who ids.Identity) (store.Task, error) {
	var out store.Task
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		r := tx.Read()
		t, err := taskAt(r, int64(id))
		if err != nil {
			return err
		}
		if !unfinished(t.State) {
			return &rule.RefusalError{Code: rule.CodeClosed}
		}
		w, err := liveCaller(r, int64(who), nowOf(tx))
		if err != nil {
			return err
		}
		err = subscriptions.Put(tx, subKey{Target: taskTarget(t.id), Who: w.id, Reason: rule.ReasonWait}, &subscriptionRow{})
		if err != nil {
			return err
		}
		if out, err = viewOf(tx.Read(), &t, s.f.live.Epoch()); err != nil {
			return err
		}
		out.Names, err = namedOf(tx.Read(), out.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

// Link records that id needs needs, refusing a link that closes a loop.
func (s *Tasks) Link(ctx context.Context, id, needs ids.Task) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		if _, err := taskAt(tx.Read(), int64(needs)); err != nil {
			return taskChange{}, fmt.Errorf("link %d to %d: %w", id, needs, err)
		}
		after := *t
		if !slices.Contains(t.Needs, int64(needs)) {
			if err := rule.CheckLink(graph{tx.Read()}, rule.Link{Task: itoa(t.id), Needs: itoa(int64(needs))}); err != nil {
				return taskChange{}, err
			}
			after.Needs = append(slices.Clone(t.Needs), int64(needs))
			slices.Sort(after.Needs)
		}
		return taskChange{tx: tx, before: t.taskRow, after: after, current: cur.Current}, nil
	})
}

// Unlink removes the link id needs needs, if there is one.
func (s *Tasks) Unlink(ctx context.Context, id, needs ids.Task) (store.Task, error) {
	return s.write(ctx, int64(id), func(tx *bolttable.Tx, t *keyedTask, cur store.Task) (taskChange, error) {
		after := *t
		after.Needs = slices.DeleteFunc(slices.Clone(t.Needs), func(n int64) bool { return n == int64(needs) })
		return taskChange{tx: tx, before: t.taskRow, after: after, current: cur.Current}, nil
	})
}

// write runs one task write: fn decides the change from the task's row
// and its current view, every refusal before the first write, and the
// change commits with its effects when it changes the task. The answer's
// names are read in the same write.
func (s *Tasks) write(ctx context.Context, id int64, fn func(*bolttable.Tx, *keyedTask, store.Task) (taskChange, error)) (store.Task, error) {
	var out store.Task
	epoch := s.f.live.Epoch()
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		t, err := taskAt(tx.Read(), id)
		if err != nil {
			return err
		}
		cur, err := viewOf(tx.Read(), &t, epoch)
		if err != nil {
			return err
		}
		ch, err := fn(tx, &t, cur)
		if err != nil {
			return err
		}
		ch.was = cur.Current
		out = cur
		if !ch.unchanged() {
			if cerr := ch.commit(); cerr != nil {
				return cerr
			}
			if out, err = viewOf(tx.Read(), &ch.after, epoch); err != nil {
				return err
			}
		}
		out.Names, err = namedOf(tx.Read(), out.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

// graph is the needs graph as one transaction reads it.
type graph struct{ r *bolttable.ReadTx }

func (g graph) Needs(id string) ([]string, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("task %q: %w", id, store.ErrNotFound)
	}
	t, err := taskAt(g.r, n)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(t.Needs))
	for i, need := range t.Needs {
		out[i] = itoa(need)
	}
	return out, nil
}

func (g graph) NeededBy(id string) ([]string, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("task %q: %w", id, store.ErrNotFound)
	}
	ds, err := dependants(g.r, n)
	out := make([]string, len(ds))
	for i := range ds {
		out[i] = itoa(ds[i].id)
	}
	return out, err
}
