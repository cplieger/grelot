package product

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// CreateProject records p's name, paths and outcome under a new id, and
// moves every task and draft its paths now count in the same write.
func (s *Tasks) CreateProject(ctx context.Context, p *store.Project) (store.Project, error) {
	var out store.Project
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		id, err := nextID(tx, projects, "work.projects")
		if err != nil {
			return err
		}
		row := projectRow{Name: p.Name, Outcome: p.Outcome, Paths: slices.Clone(p.Paths), Rev: 1}
		err = projects.Insert(tx, id, &row)
		if err != nil {
			return err
		}
		err = recount(tx)
		if err != nil {
			return err
		}
		out, err = s.projectSaved(tx, id, &row)
		return err
	})
	return out, err
}

// Projects answers the projects by id ascending, each with its counts,
// in one read.
func (s *Tasks) Projects(ctx context.Context, w store.Window) (store.Page[store.Project], error) {
	var out store.Page[store.Project]
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var rows []store.Project
		err := projects.Scan(r, bolttable.Range{}, func(id int64, v *projectRow) (bool, error) {
			p, err := projectView(r, id, v, s.f.live.Epoch(), now)
			rows = append(rows, p)
			return err == nil, err
		})
		if err != nil {
			return err
		}
		out, err = paged(s.f, r, w, now, rows, func(p *store.Project) []byte { return ordkey.AppendInt64(nil, int64(p.ID)) })
		return err
	})
	return out, err
}

// UpdateProject applies u if tag is the project's current tag, and moves
// every task and draft a change of its paths moves in the same write.
func (s *Tasks) UpdateProject(ctx context.Context, id ids.Project, tag string, u *store.ProjectUpdate) (store.Project, error) {
	var out store.Project
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		row, found, err := projects.Get(tx.Read(), int64(id))
		switch {
		case err != nil:
			return err
		case !found:
			return fmt.Errorf("project %d: %w", id, store.ErrNotFound)
		case tag != tagOf(s.f.live.Epoch(), row.Rev):
			return store.ErrStale
		}
		changed, moved := row.edit(u)
		if !changed {
			out, err = projectView(tx.Read(), int64(id), &row, s.f.live.Epoch(), nowOf(tx))
			return err
		}
		err = projects.Put(tx, int64(id), &row)
		if err != nil {
			return err
		}
		if moved {
			err = recount(tx)
			if err != nil {
				return err
			}
		}
		out, err = s.projectSaved(tx, int64(id), &row)
		return err
	})
	return out, err
}

// edit applies u to p, advancing its revision only when that changed p,
// and reports whether it changed and whether its paths moved.
func (p *projectRow) edit(u *store.ProjectUpdate) (changed, moved bool) {
	name, outcome := p.Name, p.Outcome
	moved = u.Paths != nil && !slices.Equal(*u.Paths, p.Paths)
	if u.Name != nil {
		p.Name = *u.Name
	}
	if u.Paths != nil {
		p.Paths = slices.Clone(*u.Paths)
	}
	switch {
	case u.ClearOutcome:
		p.Outcome = ""
	case u.Outcome != nil:
		p.Outcome = *u.Outcome
	}
	if changed = moved || p.Name != name || p.Outcome != outcome; changed {
		p.Rev++
	}
	return changed, moved
}

// projectSaved names the project in tx's change and answers its view.
func (s *Tasks) projectSaved(tx *bolttable.Tx, id int64, row *projectRow) (store.Project, error) {
	if err := tx.Mark("project:" + itoa(id)); err != nil {
		return store.Project{}, err
	}
	return projectView(tx.Read(), id, row, s.f.live.Epoch(), nowOf(tx))
}

// projectView is the project id with its counts over the tasks and
// drafts counted in it, read in r at now.
func projectView(r *bolttable.ReadTx, id int64, row *projectRow, epoch [16]byte, now time.Time) (store.Project, error) {
	v := store.Project{
		Name: row.Name, Outcome: row.Outcome, Tag: tagOf(epoch, row.Rev), Paths: slices.Clone(row.Paths), ID: ids.Project(id),
	}
	err := tasksByProject.Scan(r, bolttable.Exact(ordkey.AppendInt64(nil, id)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		t, found, err := tasksByProject.Row(r, hit)
		if err != nil || !found {
			return err == nil, err
		}
		switch t.State {
		case rule.Open:
			v.Remaining++
			if t.ready() {
				v.Ready++
			}
		case rule.Draft:
			v.Drafts++
			if due(&store.Task{State: t.State, Revisit: t.Revisit}, now) {
				v.Due++
			}
		case rule.Done, rule.Dropped:
			// A closed task counts in neither.
		}
		return true, nil
	})
	return v, err
}

// projectList is every project, by id, with its paths.
func projectList(r *bolttable.ReadTx) ([]store.Project, error) {
	var out []store.Project
	err := projects.Scan(r, bolttable.Range{}, func(id int64, v *projectRow) (bool, error) {
		out = append(out, store.Project{ID: ids.Project(id), Paths: slices.Clone(v.Paths)})
		return true, nil
	})
	return out, err
}

// projectExists refuses a project id no row holds with store.ErrNotFound;
// 0, no project, passes.
func projectExists(r *bolttable.ReadTx, id ids.Project) error {
	if id == 0 {
		return nil
	}
	_, err := projectAt(r, id)
	return err
}

// projectAt is the project id, store.ErrNotFound when no row holds it.
func projectAt(r *bolttable.ReadTx, id ids.Project) (store.Project, error) {
	row, found, err := projects.Get(r, int64(id))
	switch {
	case err != nil:
		return store.Project{}, err
	case !found:
		return store.Project{}, fmt.Errorf("project %d: %w", id, store.ErrNotFound)
	}
	return store.Project{ID: id, Paths: row.Paths}, nil
}

// counted is the project t counts in among the file's projects.
func counted(r *bolttable.ReadTx, t *taskRow) (int64, error) {
	ps, err := projectList(r)
	return int64(store.CountedIn(t.Path, ids.Project(t.Project), ps)), err
}

// recount rewrites the counted project of every task a project write
// moved. It is no change to the task itself, so its tag stays.
func recount(tx *bolttable.Tx) error {
	r := tx.Read()
	ps, err := projectList(r)
	if err != nil {
		return err
	}
	var moved []keyedTask
	err = tasks.Scan(r, bolttable.Range{}, func(id int64, v *taskRow) (bool, error) {
		if c := int64(store.CountedIn(v.Path, ids.Project(v.Project), ps)); c != v.Counted {
			t := keyedTask{taskRow: *v, id: id}
			t.Counted = c
			moved = append(moved, t)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	for i := range moved {
		if err := tasks.Put(tx, moved[i].id, &moved[i].taskRow); err != nil {
			return err
		}
		if err := markTask(tx, &moved[i]); err != nil {
			return err
		}
	}
	return nil
}
