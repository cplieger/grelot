package product

import (
	"reflect"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// taskChange is one task write: the row before and after, whether the
// task is its owner's current one before (was) and after (current), and
// the identity whose write it is, 0 for none. reason is why a change
// that leaves the task unowned does, released when empty.
type taskChange struct {
	tx      *bolttable.Tx
	opened  *ids.MessageRef
	reason  store.FreedReason
	before  taskRow
	after   keyedTask
	actor   int64
	current bool
	was     bool
	created bool
}

func (ch *taskChange) unchanged() bool {
	return !ch.created && ch.current == ch.was && reflect.DeepEqual(ch.before, ch.after.taskRow)
}

// commit writes the change with its effects in its transaction: the
// current-task pointer, the previous owner, the owner's subscription,
// the reservations linked to the task freed on a change of hands, the
// dependants' readiness and the closed rows' exemption, and its status
// posts.
func (ch *taskChange) commit() error {
	tx, now, a, b := ch.tx, nowOf(ch.tx), &ch.after, &ch.before
	if a.State != rule.Draft {
		a.Revisit = time.Time{}
	}
	if err := ch.movePointer(); err != nil {
		return err
	}
	reason := ch.reason
	if reason == "" {
		reason = store.FreedReleased
	}
	kept := store.Task{Owner: ids.Identity(a.Owner), State: a.State, LastOwner: ids.Identity(a.LastOwner), UnownedSince: a.UnownedSince, UnownedReason: a.UnownedReason}
	kept.KeepLastOwner(ids.Identity(b.Owner), now, reason)
	a.LastOwner, a.UnownedSince, a.UnownedReason = int64(kept.LastOwner), kept.UnownedSince, kept.UnownedReason
	if err := ch.moveOwner(reason); err != nil {
		return err
	}
	wasReady := !ch.created && b.ready()
	if err := saveTask(tx, a, now); err != nil {
		return err
	}
	if a.State != b.State {
		if err := ch.propagate(); err != nil {
			return err
		}
	}
	for _, n := range append(append([]int64(nil), b.Needs...), a.Needs...) {
		if err := refreshExempt(tx, n); err != nil {
			return err
		}
	}
	return ch.posts(wasReady)
}

// movePointer moves the owner's current-task pointer onto the task when
// the change starts it, off the previous task, and clears it when the
// change ends it.
func (ch *taskChange) movePointer() error {
	switch {
	case ch.current && !ch.was:
		return ch.startPointer()
	case ch.was && !ch.current:
		row, found, err := identityAt(ch.tx.Read(), ch.before.Owner)
		if err != nil || !found || row.CurrentTask != ch.after.id {
			return err
		}
		row.CurrentTask = 0
		return putIdentity(ch.tx, &row)
	}
	return nil
}

// startPointer points the owner at the task, its previous current task
// written again so its tag moves with its column.
func (ch *taskChange) startPointer() error {
	row, found, err := identityAt(ch.tx.Read(), ch.after.Owner)
	if err != nil || !found {
		return err
	}
	if prev := row.CurrentTask; prev != 0 && prev != ch.after.id {
		t, err := taskAt(ch.tx.Read(), prev)
		if err != nil {
			return err
		}
		err = saveTask(ch.tx, &t, nowOf(ch.tx))
		if err != nil {
			return err
		}
	}
	row.CurrentTask = ch.after.id
	return putIdentity(ch.tx, &row)
}

// moveOwner moves the owner's subscription to the new owner, and frees
// the reservations the previous owner linked to the task for reason.
func (ch *taskChange) moveOwner(reason store.FreedReason) error {
	prev, next := ch.before.Owner, ch.after.Owner
	if prev == next && !ch.created {
		return nil
	}
	target := taskTarget(ch.after.id)
	if prev != 0 && !ch.created {
		if _, err := subscriptions.Delete(ch.tx, subKey{Target: target, Who: prev, Reason: rule.ReasonOwner}); err != nil {
			return err
		}
		if err := freeLinked(ch.tx, prev, ch.after.id, nowOf(ch.tx), reason); err != nil {
			return err
		}
	}
	if next == 0 {
		return nil
	}
	return subscriptions.Put(ch.tx, subKey{Target: target, Who: next, Reason: rule.ReasonOwner}, &subscriptionRow{})
}

// freeLinked frees holder's reservations linked to task for reason, one
// past its deadline as expired at that deadline.
func freeLinked(tx *bolttable.Tx, holder, task int64, now time.Time, reason store.FreedReason) error {
	var hs []hold
	err := holdsByHolder.Scan(tx.Read(), bolttable.Exact(ordkey.AppendInt64(nil, holder)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := holdsByHolder.Row(tx.Read(), hit)
		if found && row.Task == task {
			hs = append(hs, hold{id: hit.RowKey, reservationRow: row})
		}
		return err == nil, err
	})
	if err != nil {
		return err
	}
	for i := range hs {
		at, why := now, reason
		if !hs[i].Expires.After(now) {
			at, why = hs[i].Expires, store.FreedExpired
		}
		if err := free(tx, &hs[i], why, at); err != nil {
			return err
		}
	}
	return nil
}

// saveTask writes t at now: its revision and update instant, its needs'
// readiness, its counted project, the closed instant set once, the ready
// instant kept while it stays ready, and the exemption a closed row keeps
// while an open task or draft needs it.
func saveTask(tx *bolttable.Tx, t *keyedTask, now time.Time) error {
	r := tx.Read()
	var err error
	if t.NeedsDone, err = needsDone(r, &t.taskRow); err != nil {
		return err
	}
	if t.Counted, err = counted(r, &t.taskRow); err != nil {
		return err
	}
	t.Rev++
	t.Updated = now
	if !unfinished(t.State) && t.Closed.IsZero() {
		t.Closed = now
	}
	switch {
	case !t.ready():
		t.ReadySince = time.Time{}
	case t.ReadySince.IsZero():
		t.ReadySince = now
	}
	if t.Exempt, err = exempt(r, t); err != nil {
		return err
	}
	if err := tasks.Put(tx, t.id, &t.taskRow); err != nil {
		return err
	}
	return markTask(tx, t)
}

// markTask names the task, its home path and every path above it in
// tx's change.
func markTask(tx *bolttable.Tx, t *keyedTask) error {
	if err := tx.Mark("task:" + itoa(t.id)); err != nil {
		return err
	}
	for _, a := range ancestors(t.Path) {
		if err := tx.Mark("path:" + string(a)); err != nil {
			return err
		}
	}
	return nil
}

// exempt reports whether t is closed and an open task or draft needs it.
func exempt(r *bolttable.ReadTx, t *keyedTask) (bool, error) {
	if unfinished(t.State) {
		return false, nil
	}
	ds, err := dependants(r, t.id)
	for i := range ds {
		if unfinished(ds[i].State) {
			return true, err
		}
	}
	return false, err
}

// refreshExempt rewrites the exemption of the task id when a change to
// a task needing it moved it; it is no change to the task itself.
func refreshExempt(tx *bolttable.Tx, id int64) error {
	t, found, err := tasks.Get(tx.Read(), id)
	if err != nil || !found {
		return err
	}
	k := keyedTask{taskRow: t, id: id}
	want, err := exempt(tx.Read(), &k)
	if err != nil || want == t.Exempt {
		return err
	}
	t.Exempt = want
	return tasks.Put(tx, id, &t)
}

// propagate recomputes the readiness of every task that needs the
// changed one, posting ready for each it makes ready.
func (ch *taskChange) propagate() error {
	r, now := ch.tx.Read(), nowOf(ch.tx)
	ds, err := dependants(r, ch.after.id)
	if err != nil {
		return err
	}
	for i := range ds {
		d := &ds[i]
		done, err := needsDone(r, &d.taskRow)
		if err != nil {
			return err
		}
		if done == d.NeedsDone {
			continue
		}
		wasReady := d.ready()
		if err := saveTask(ch.tx, d, now); err != nil {
			return err
		}
		if !wasReady && d.ready() {
			if err := ch.post(d, rule.StatusReady, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// posts writes the change's status posts: the opening post of a task it
// opens, which stands for that write's ready post, else one comment per
// move it makes.
func (ch *taskChange) posts(wasReady bool) error {
	a, b := &ch.after, &ch.before
	opens := a.State == rule.Open && (ch.created || b.State == rule.Draft)
	switch {
	case ch.created && a.State == rule.Draft:
		return ch.post(a, rule.StatusDrafted, nil, nil)
	case opens:
		status := rule.StatusPromoted
		if ch.created {
			status = rule.StatusOpened
		}
		return ch.opening(status)
	case a.State != b.State:
		return ch.closing()
	}
	if err := ch.handsPost(); err != nil {
		return err
	}
	if ch.current && !ch.was {
		if err := ch.post(a, rule.StatusStarted, nil, nil); err != nil {
			return err
		}
	}
	if !wasReady && a.ready() {
		return ch.post(a, rule.StatusReady, nil, nil)
	}
	return nil
}

// closing writes the done or dropped post, naming the owners of the open
// tasks and drafts that need the task.
func (ch *taskChange) closing() error {
	status := rule.StatusDone
	if ch.after.State == rule.Dropped {
		status = rule.StatusDropped
	}
	named, err := dependantOwners(ch.tx.Read(), ch.after.id)
	if err != nil {
		return err
	}
	return ch.post(&ch.after, status, named, nil)
}

// handsPost writes the post of a change of owner: taken, given naming
// the new owner, or unowned with its reason.
func (ch *taskChange) handsPost() error {
	a, prev, next := &ch.after, ch.before.Owner, ch.after.Owner
	switch {
	case prev == next:
		return nil
	case prev == 0:
		return ch.post(a, rule.StatusTaken, nil, nil)
	case next == 0:
		return ch.post(a, rule.StatusUnowned, nil, func(m *postRow) { m.Reason = a.UnownedReason })
	}
	return ch.post(a, rule.StatusGiven, []int64{next}, func(m *postRow) { m.To = next })
}

// dependantOwners is the owners of the open tasks and drafts that need
// the task id.
func dependantOwners(r *bolttable.ReadTx, id int64) ([]int64, error) {
	ds, err := dependants(r, id)
	var out []int64
	for i := range ds {
		if unfinished(ds[i].State) && ds[i].Owner != 0 {
			out = append(out, ds[i].Owner)
		}
	}
	return sortedIDs(out), err
}

// post writes a status comment about t, naming named, its root author
// t's owner, else its creator, while that identity lives.
func (ch *taskChange) post(t *keyedTask, status rule.Status, named []int64, fill func(*postRow)) error {
	m := postRow{
		At: nowOf(ch.tx), Status: status, About: rule.AboutTask, Root: t.id, Kind: rule.ThreadPath, Path: t.Path,
		Actor: ch.actor, Task: t.id, Wake: rule.WakeNone,
	}
	if len(named) > 0 {
		m.Wake = rule.WakeNames
	}
	if fill != nil {
		fill(&m)
	}
	author, err := taskAuthor(ch.tx.Read(), &t.taskRow)
	if err != nil {
		return err
	}
	_, err = writeMessage(ch.tx, &m, named, author)
	return err
}

// taskAuthor is t's root author: its owner, else its creator, 0 once
// that identity is retired.
func taskAuthor(r *bolttable.ReadTx, t *taskRow) (int64, error) {
	who := t.Owner
	if who == 0 {
		who = t.Creator
	}
	_, found, err := identities.Get(r, who)
	if err != nil || !found {
		return 0, err
	}
	return who, nil
}

// opening writes the root post that opens the task in its home path's
// thread, waking the path's audience, and records its ref.
func (ch *taskChange) opening(status rule.Status) error {
	a := &ch.after
	m := postRow{
		At: nowOf(ch.tx), Status: status, About: rule.AboutNone, Kind: rule.ThreadPath, Path: a.Path,
		Actor: ch.actor, Opens: []int64{a.id}, Wake: rule.WakeAll,
	}
	w, err := writeMessage(ch.tx, &m, nil, 0)
	if err != nil {
		return err
	}
	ref := refOf(w.key, &m)
	ch.opened = &ref
	return nil
}

// freeTasks frees every open task who owns for reason, in tx, with
// their unowned posts: the release of a retired identity's work.
func freeTasks(tx *bolttable.Tx, who int64, reason store.FreedReason) error {
	owned, err := ownedOpen(tx.Read(), who)
	if err != nil {
		return err
	}
	for i := range owned {
		t := &owned[i]
		cur, err := current(tx.Read(), t.id)
		if err != nil {
			return err
		}
		after := *t
		after.Owner = 0
		ch := taskChange{tx: tx, before: t.taskRow, after: after, was: cur, reason: reason}
		if err := ch.commit(); err != nil {
			return err
		}
	}
	return nil
}

// ownedOpen is who's open tasks.
func ownedOpen(r *bolttable.ReadTx, who int64) ([]keyedTask, error) {
	var out []keyedTask
	err := tasksByOwner.Scan(r, bolttable.Exact(ordkey.AppendInt64(nil, who)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := tasksByOwner.Row(r, hit)
		if found && row.State == rule.Open {
			out = append(out, keyedTask{taskRow: row, id: hit.RowKey})
		}
		return err == nil, err
	})
	return out, err
}
