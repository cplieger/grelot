//go:build fixture

// Package fixture is the in-memory task and project store the task rows
// serve on before S4's bolttable store exists. It is compiled only under
// the fixture build tag, holds no lease, expiry, size gate or key codec,
// and keeps nothing across a restart.
package fixture

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

var (
	errTaskIDs    = errors.New("fixture: task ids are spent")
	errProjectIDs = errors.New("fixture: project ids are spent")
)

type task struct {
	store.Task
	rev uint64
}

type project struct {
	store.Project
	rev uint64
}

// Names resolves a name a call spells to the identity holding it; with
// current false a name in its old-name window resolves too.
type Names func(name wire.Name, current bool) (wire.IdentityID, bool)

// Tasks is the fixture store. The zero value is not usable; call New.
type Tasks struct {
	now      func() time.Time
	names    Names
	tasks    map[wire.TaskID]*task
	projects map[wire.ProjectID]*project
	waits    map[wire.TaskID][]wire.IdentityID
	lastTask wire.TaskID
	lastProj wire.ProjectID
	mu       sync.Mutex
	open     [8]byte
}

// New answers an empty store whose clock is now, time.Now when nil, whose
// names resolve through names under the store's lock, as S4's store
// resolves them in its transaction. Each store is its own open, so a tag
// read from another store is stale.
func New(now func() time.Time, names Names) *Tasks {
	if now == nil {
		now = time.Now
	}
	var epoch [16]byte
	_, _ = rand.Read(epoch[:]) // crypto/rand.Read never fails (Go 1.24).
	return &Tasks{
		now: now, names: names, open: httpwire.OpenToken(epoch),
		tasks: map[wire.TaskID]*task{}, projects: map[wire.ProjectID]*project{},
		waits: map[wire.TaskID][]wire.IdentityID{},
	}
}

// CreateTask records a draft or an open task, owned by c.By when c.Own.
func (f *Tasks) CreateTask(_ context.Context, c *store.TaskCreate) (store.Task, error) {
	if err := rule.CheckCreate(c.State, c.Own); err != nil {
		return store.Task{}, err
	}
	if !c.Revisit.IsZero() && c.State != rule.Draft {
		return store.Task{}, store.ErrNotDraft
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.Project != 0 && f.projects[c.Project] == nil {
		return store.Task{}, fmt.Errorf("project %d: %w", c.Project, store.ErrNotFound)
	}
	if f.lastTask == wire.MaxID {
		return store.Task{}, errTaskIDs
	}
	f.lastTask++
	now := f.now()
	t := &task{
		ID: f.lastTask, Path: c.Path, Title: c.Title, Body: c.Body, Project: c.Project,
		State: c.State, Revisit: c.Revisit, Created: now, Updated: now,
	}
	if c.Own {
		t.Owner = c.By
	}
	f.tasks[t.ID] = t
	f.touch(t, now)
	return f.view(t), nil
}

// Task answers the task id, or store.ErrNotFound.
func (f *Tasks) Task(_ context.Context, id wire.TaskID) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return store.Task{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	return f.view(t), nil
}

// Tasks answers the tasks q selects, by id ascending.
func (f *Tasks) Tasks(_ context.Context, q *store.TaskQuery) (store.Page[store.Task], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var blocking wire.IdentityID
	if q.Blocking != "" {
		id, err := f.resolve(q.Blocking, true)
		if err != nil {
			return store.Page[store.Task]{}, err
		}
		blocking = id
	}
	var ids []wire.TaskID
	for _, id := range slices.Sorted(maps.Keys(f.tasks)) {
		if f.selects(q, f.tasks[id], blocking) {
			ids = append(ids, id)
		}
	}
	return window(ids, q.Window, func(id wire.TaskID) store.Task { return f.view(f.tasks[id]) })
}

// resolve answers the identity name holds, or a *store.UnknownNameError.
func (f *Tasks) resolve(name wire.Name, current bool) (wire.IdentityID, error) {
	if f.names != nil {
		if id, ok := f.names(name, current); ok {
			return id, nil
		}
	}
	return 0, &store.UnknownNameError{Name: name}
}

func (f *Tasks) selects(q *store.TaskQuery, t *task, blocking wire.IdentityID) bool {
	switch {
	case q.Path != "" && t.Path != q.Path,
		q.Project != 0 && t.Project != q.Project,
		len(q.States) > 0 && !slices.Contains(q.States, t.State),
		len(q.Columns) > 0 && !slices.Contains(q.Columns, f.column(t)),
		q.Owner != 0 && t.Owner != q.Owner,
		q.Unowned && t.Owner != 0,
		q.Due && !f.due(t),
		blocking != 0 && !f.blocks(t, blocking),
		!q.UpdatedBefore.IsZero() && !t.Updated.Before(q.UpdatedBefore),
		!q.Since.IsZero() && t.Updated.Before(q.Since):
		return false
	}
	return true
}

// blocks reports whether t is an open task of owner that another open
// task directly needs.
func (f *Tasks) blocks(t *task, owner wire.IdentityID) bool {
	if t.State != rule.Open || t.Owner != owner {
		return false
	}
	for _, o := range f.tasks {
		if o.State == rule.Open && slices.Contains(o.Needs, t.ID) {
			return true
		}
	}
	return false
}

func (f *Tasks) due(t *task) bool {
	return t.State == rule.Draft && !t.Revisit.IsZero() && !t.Revisit.After(f.now())
}

func (f *Tasks) column(t *task) rule.Column {
	r := t.Rule()
	r.NeedsDone = f.needsDone(t)
	return r.Column()
}

// PatchTask applies p if tag is the task's current tag.
func (f *Tasks) PatchTask(_ context.Context, id wire.TaskID, tag httpwire.Tag, p *store.TaskPatch) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return store.Task{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	if tag != f.tag(t.rev) {
		return store.Task{}, store.ErrStale
	}
	var owner *wire.IdentityID
	if p.Owner != nil {
		id, err := f.resolve(*p.Owner, false)
		if err != nil {
			return store.Task{}, err
		}
		owner = &id
	}
	next, err := moved(&t.Task, p, owner)
	if err != nil {
		return store.Task{}, err
	}
	if (p.Revisit != nil || p.ClearRevisit) && next.State != rule.Draft {
		return store.Task{}, store.ErrNotDraft
	}
	switch {
	case p.ClearRevisit:
		next.Revisit = time.Time{}
	case p.Revisit != nil:
		next.Revisit = *p.Revisit
	}
	if p.Title != nil {
		next.Title = *p.Title
	}
	if p.Body != nil {
		next.Body = *p.Body
	}
	if p.Refs != nil {
		next.Refs = slices.Clone(*p.Refs)
	}
	now := f.now()
	keepLastOwner(&next, t.Owner, now)
	t.Task = next
	f.touch(t, now)
	return f.view(t), nil
}

// keepLastOwner records on t, whose owner was prev, the owner a release
// left it without, and clears the record once t has an owner again or is
// closed, as the store's writes do.
func keepLastOwner(t *store.Task, prev wire.IdentityID, now time.Time) {
	switch {
	case t.Owner != 0 || t.State == rule.Done || t.State == rule.Dropped:
		t.LastOwner, t.UnownedSince, t.UnownedReason = 0, time.Time{}, ""
	case prev != 0:
		t.LastOwner, t.UnownedSince, t.UnownedReason = prev, now, store.FreedReleased
	}
}

// moved answers t after p's state move and the move to owner, each checked
// by the rule package as the matching action row would be.
func moved(from *store.Task, p *store.TaskPatch, owner *wire.IdentityID) (store.Task, error) {
	t := *from
	if p.State != nil && *p.State != t.State {
		if !t.State.CanMoveTo(*p.State) {
			return t, &rule.RefusalError{Code: rule.CodeTransition, From: t.State, To: *p.State}
		}
		r, _, err := rule.Apply(t.Rule(), rule.Call{Action: moveAction(*p.State), Caller: uint64(p.By)})
		if err != nil {
			return t, err
		}
		t.State, t.Owner, t.Current = r.State, wire.IdentityID(r.Owner), r.Current
	}
	if owner != nil && *owner != t.Owner {
		c := rule.Call{Action: rule.ActionGive, Caller: uint64(p.By), To: uint64(*owner)}
		if *owner == p.By {
			c = rule.Call{Action: rule.ActionTake, Caller: uint64(p.By)}
		}
		r, _, err := rule.Apply(t.Rule(), c)
		if err != nil {
			return t, err
		}
		t.Owner, t.Current = wire.IdentityID(r.Owner), r.Current
	}
	return t, nil
}

// moveAction is the action PATCH's state field takes to reach to, a move
// the transition table allows.
func moveAction(to rule.State) rule.Action {
	switch to {
	case rule.Done:
		return rule.ActionDone
	case rule.Dropped:
		return rule.ActionDrop
	}
	return rule.ActionOpen
}

// Give hands by's task to the identity to names.
func (f *Tasks) Give(_ context.Context, id wire.TaskID, by wire.IdentityID, to wire.Name) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	who, err := f.resolve(to, false)
	if err != nil {
		return store.Task{}, err
	}
	return f.act(id, rule.Call{Action: rule.ActionGive, Caller: uint64(by), To: uint64(who)}, false, "")
}

// Act applies c, and with start makes the task the caller's current one.
func (f *Tasks) Act(_ context.Context, id wire.TaskID, c rule.Call, start bool) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.act(id, c, start, "")
}

// Close applies c, a done or a drop, and records a non-empty note.
func (f *Tasks) Close(_ context.Context, id wire.TaskID, c rule.Call, note string) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.act(id, c, false, note)
}

// act is Act under f.mu, recording note when the call changes the task.
func (f *Tasks) act(id wire.TaskID, c rule.Call, start bool, note string) (store.Task, error) {
	t, ok := f.tasks[id]
	if !ok {
		return store.Task{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	r, changed, err := rule.Apply(t.Rule(), c)
	if err == nil && start && c.Action != rule.ActionStart {
		var startChanged bool
		r, startChanged, err = rule.Apply(r, rule.Call{Action: rule.ActionStart, Caller: c.Caller})
		changed = changed || startChanged
	}
	if err != nil {
		return store.Task{}, err
	}
	if !changed {
		return f.view(t), nil
	}
	now := f.now()
	if r.Current && !t.Current {
		for _, o := range f.tasks {
			if o.ID != id && o.Owner == wire.IdentityID(r.Owner) && o.Current {
				o.Current = false
				f.touch(o, now)
			}
		}
	}
	prev := t.Owner
	t.State, t.Owner, t.Current = r.State, wire.IdentityID(r.Owner), r.Current
	keepLastOwner(&t.Task, prev, now)
	if note != "" {
		t.Note = note
	}
	f.touch(t, now)
	return f.view(t), nil
}

// Wait records who's wait on an open or draft task.
func (f *Tasks) Wait(_ context.Context, id wire.TaskID, who wire.IdentityID) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return store.Task{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	if t.State != rule.Open && t.State != rule.Draft {
		return store.Task{}, &rule.RefusalError{Code: rule.CodeClosed}
	}
	if !slices.Contains(f.waits[id], who) {
		f.waits[id] = append(f.waits[id], who)
	}
	return f.view(t), nil
}

// Link records that id needs needs, refusing a link that closes a loop.
func (f *Tasks) Link(_ context.Context, id, needs wire.TaskID) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, n := f.tasks[id], f.tasks[needs]
	if t == nil || n == nil {
		return store.Task{}, fmt.Errorf("link %d to %d: %w", id, needs, store.ErrNotFound)
	}
	if slices.Contains(t.Needs, needs) {
		return f.view(t), nil
	}
	if err := rule.CheckLink(graph{f}, rule.Link{Task: key(id), Needs: key(needs)}); err != nil {
		return store.Task{}, err
	}
	t.Needs = append(t.Needs, needs)
	slices.Sort(t.Needs)
	f.touch(t, f.now())
	return f.view(t), nil
}

// Unlink removes the link id needs needs, if there is one.
func (f *Tasks) Unlink(_ context.Context, id, needs wire.TaskID) (store.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.tasks[id]
	if t == nil {
		return store.Task{}, fmt.Errorf("task %d: %w", id, store.ErrNotFound)
	}
	if i := slices.Index(t.Needs, needs); i >= 0 {
		t.Needs = slices.Delete(t.Needs, i, i+1)
		f.touch(t, f.now())
	}
	return f.view(t), nil
}

// CreateProject records p's name, paths and outcome under a new id.
func (f *Tasks) CreateProject(_ context.Context, p *store.Project) (store.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lastProj == wire.MaxID {
		return store.Project{}, errProjectIDs
	}
	f.lastProj++
	r := &project{ID: f.lastProj, Name: p.Name, Paths: slices.Clone(p.Paths), Outcome: p.Outcome, rev: 1}
	f.projects[r.ID] = r
	return f.projectView(r), nil
}

// Projects answers the projects by id ascending.
func (f *Tasks) Projects(_ context.Context, w store.Window) (store.Page[store.Project], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := slices.Sorted(maps.Keys(f.projects))
	return window(ids, w, func(id wire.ProjectID) store.Project { return f.projectView(f.projects[id]) })
}

// PatchProject applies p if tag is the project's current tag.
func (f *Tasks) PatchProject(_ context.Context, id wire.ProjectID, tag httpwire.Tag, p store.ProjectPatch) (store.Project, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.projects[id]
	if !ok {
		return store.Project{}, fmt.Errorf("project %d: %w", id, store.ErrNotFound)
	}
	if tag != f.tag(r.rev) {
		return store.Project{}, store.ErrStale
	}
	if p.Name != nil {
		r.Name = *p.Name
	}
	if p.Paths != nil {
		r.Paths = slices.Clone(*p.Paths)
	}
	if p.Outcome != nil {
		r.Outcome = *p.Outcome
	}
	r.rev++
	return f.projectView(r), nil
}

func (f *Tasks) tag(rev uint64) httpwire.Tag { return httpwire.Tag{Open: f.open, Rev: rev} }

// touch records a write to t at now: its revision, the closed instant set
// once, and the ready-since instant kept while it stays ready.
func (f *Tasks) touch(t *task, now time.Time) {
	t.rev++
	t.Updated = now
	if t.State != rule.Open && t.State != rule.Draft && t.Closed.IsZero() {
		t.Closed = now
	}
	if f.ready(t) {
		if t.ReadySince.IsZero() {
			t.ReadySince = now
		}
	} else {
		t.ReadySince = time.Time{}
	}
}

func (f *Tasks) ready(t *task) bool { return f.column(t) == rule.ColumnAvailable }

func (f *Tasks) needsDone(t *task) bool {
	states := make([]rule.State, 0, len(t.Needs))
	for _, n := range t.Needs {
		states = append(states, f.tasks[n].State)
	}
	return rule.NeedsDone(states)
}

// view answers a copy of t with its derived fields, so a caller holds no
// slice the store later changes.
func (f *Tasks) view(t *task) store.Task {
	v := t.Task
	v.Tag = f.tag(t.rev)
	v.Needs = slices.Clone(t.Needs)
	v.Refs = slices.Clone(t.Refs)
	v.NeedsDone = f.needsDone(t)
	v.NeededBy = nil
	for _, id := range slices.Sorted(maps.Keys(f.tasks)) {
		if slices.Contains(f.tasks[id].Needs, t.ID) {
			v.NeededBy = append(v.NeededBy, id)
		}
	}
	return v
}

func (f *Tasks) projectView(r *project) store.Project {
	v := r.Project
	v.Tag = f.tag(r.rev)
	v.Paths = slices.Clone(r.Paths)
	for _, t := range f.tasks {
		if t.Project != r.ID {
			continue
		}
		switch t.State {
		case rule.Open:
			v.Remaining++
			if f.ready(t) {
				v.Ready++
			}
		case rule.Draft:
			v.Drafts++
			if f.due(t) {
				v.Due++
			}
		}
	}
	return v
}

type graph struct{ f *Tasks }

func (g graph) Needs(id string) ([]string, error) {
	t, err := g.task(id)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(t.Needs))
	for _, n := range t.Needs {
		out = append(out, key(n))
	}
	return out, nil
}

func (g graph) NeededBy(id string) ([]string, error) {
	t, err := g.task(id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, o := range g.f.tasks {
		if slices.Contains(o.Needs, t.ID) {
			out = append(out, key(o.ID))
		}
	}
	return out, nil
}

func (g graph) task(id string) (*task, error) {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil || g.f.tasks[wire.TaskID(n)] == nil {
		return nil, fmt.Errorf("task %q: %w", id, store.ErrNotFound)
	}
	return g.f.tasks[wire.TaskID(n)], nil
}

func key(id wire.TaskID) string { return strconv.FormatUint(uint64(id), 10) }

// window answers the page of ids, ascending, that w selects; a position
// is the row's id as 8 big-endian bytes.
func window[K ~uint64, T any](ids []K, w store.Window, row func(K) T) (store.Page[T], error) {
	if w.Limit < 1 {
		return store.Page[T]{}, fmt.Errorf("fixture: a window of %d rows", w.Limit)
	}
	lo, hi := 0, len(ids)
	if w.After != nil {
		if len(w.After) != 8 {
			return store.Page[T]{}, fmt.Errorf("fixture: a position of %d bytes", len(w.After))
		}
		at := K(binary.BigEndian.Uint64(w.After))
		if w.Back {
			hi, _ = slices.BinarySearch(ids, at)
		} else {
			lo, _ = slices.BinarySearch(ids, at+1)
		}
	}
	if w.Back {
		lo = max(lo, hi-w.Limit)
	} else {
		hi = min(hi, lo+w.Limit)
	}
	p := store.Page[T]{Rows: make([]T, 0, hi-lo), Offset: int64(lo), Total: int64(len(ids))}
	for _, id := range ids[lo:hi] {
		p.Rows = append(p.Rows, row(id))
	}
	if hi < len(ids) && hi > lo {
		p.Next = binary.BigEndian.AppendUint64(nil, uint64(ids[hi-1]))
	}
	if lo > 0 && hi > lo {
		p.Prev = binary.BigEndian.AppendUint64(nil, uint64(ids[lo]))
	}
	return p, nil
}
