//go:build fixture

package fixture

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

const alice, bob wire.IdentityID = 1, 2

// inc is the history every test store is built under.
const inc wire.Incarnation = "inc-1"

// people resolves alice and bob, the fixture tests' identities.
func people(name wire.Name, _ bool) (wire.IdentityID, bool) {
	id, ok := map[wire.Name]wire.IdentityID{"alice": alice, "bob": bob}[name]
	return id, ok
}

func create(t *testing.T, f *Tasks, c store.TaskCreate) store.Task {
	t.Helper()
	if c.Path == "" {
		c.Path = "/workspace/grelot"
	}
	if c.State == "" {
		c.State = rule.Open
	}
	if c.By == 0 {
		c.By = alice
	}
	task, err := f.CreateTask(t.Context(), &c)
	if err != nil {
		t.Fatalf("CreateTask(%+v): %v", c, err)
	}
	return task
}

func refusal(err error) rule.Code {
	if r, ok := errors.AsType[*rule.RefusalError](err); ok {
		return r.Code
	}
	return ""
}

func TestDraftNeverOwned(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	t.Run("create", func(t *testing.T) {
		_, err := f.CreateTask(ctx, &store.TaskCreate{By: alice, Path: "/workspace/x", Title: "d", State: rule.Draft, Own: true})
		if refusal(err) != rule.CodeDraft {
			t.Errorf("draft create with own = %v, want refusal draft", err)
		}
		if page, _ := f.Tasks(ctx, &store.TaskQuery{Window: store.Window{Limit: 10}}); len(page.Rows) != 0 {
			t.Errorf("a refused create wrote %d rows", len(page.Rows))
		}
	})
	d := create(t, f, store.TaskCreate{Title: "idea", State: rule.Draft})
	for _, a := range []rule.Action{rule.ActionTake, rule.ActionGive, rule.ActionStart, rule.ActionRelease, rule.ActionDone} {
		t.Run(string(a), func(t *testing.T) {
			_, err := f.Act(ctx, d.ID, inc, rule.Call{Action: a, Caller: uint64(alice), To: uint64(bob)}, false)
			if refusal(err) != rule.CodeDraft {
				t.Errorf("%s on a draft = %v, want refusal draft", a, err)
			}
			if got, _ := f.Task(ctx, d.ID); got.Owner != 0 || got.Tag != d.Tag {
				t.Errorf("%s on a draft changed it: owner %d, tag %s", a, got.Owner, got.Tag)
			}
		})
	}
	t.Run("take with start", func(t *testing.T) {
		if _, err := f.Act(ctx, d.ID, inc, rule.Call{Action: rule.ActionTake, Caller: uint64(alice)}, true); refusal(err) != rule.CodeDraft {
			t.Errorf("take start on a draft = %v, want refusal draft", err)
		}
	})
}

func TestPromotionKeepsTheRecord(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	p, err := f.CreateProject(ctx, &store.Project{Name: "v2", Paths: []wire.WorkPath{"/workspace/grelot"}})
	if err != nil {
		t.Fatal(err)
	}
	need := create(t, f, store.TaskCreate{Title: "need"})
	d := create(t, f, store.TaskCreate{Title: "idea", Body: "quoted words", Project: p.ID, State: rule.Draft, Revisit: time.Now()})
	d, err = f.Link(ctx, d.ID, inc, need.ID)
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{"PR 12"}
	if d, err = f.PatchTask(ctx, d.ID, d.Tag, &store.TaskPatch{By: alice, Refs: &refs}); err != nil {
		t.Fatal(err)
	}
	got, err := f.Act(ctx, d.ID, inc, rule.Call{Action: rule.ActionOpenOwn, Caller: uint64(bob)}, false)
	if err != nil {
		t.Fatalf("open own: %v", err)
	}
	if got.ID != d.ID || got.Body != d.Body || got.Project != p.ID || !got.Created.Equal(d.Created) ||
		len(got.Needs) != 1 || got.Needs[0] != need.ID || len(got.Refs) != 1 || got.Refs[0] != "PR 12" {
		t.Errorf("promotion lost the record: got %+v, from %+v", got, d)
	}
	if got.State != rule.Open || got.Owner != bob {
		t.Errorf("open own = state %s owner %d, want open owned by %d", got.State, got.Owner, bob)
	}
	t.Run("already open", func(t *testing.T) {
		_, err := f.Act(ctx, d.ID, inc, rule.Call{Action: rule.ActionOpenOwn, Caller: uint64(alice)}, false)
		if refusal(err) != rule.CodeAlreadyOpen {
			t.Errorf("open own on an open task = %v, want already_open", err)
		}
		same, err := f.Act(ctx, d.ID, inc, rule.Call{Action: rule.ActionOpen, Caller: uint64(alice)}, false)
		if err != nil || same.Tag != got.Tag {
			t.Errorf("open on an open task = %v, tag %s, want a no-op at %s", err, same.Tag, got.Tag)
		}
	})
}

func TestPatchTag(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	task := create(t, f, store.TaskCreate{Title: "a"})
	title := "b"
	moved, err := f.PatchTask(ctx, task.ID, task.Tag, &store.TaskPatch{By: alice, Title: &title})
	if err != nil || moved.Title != "b" || moved.Tag == task.Tag {
		t.Fatalf("PatchTask = %+v, %v; want title b under a new tag", moved, err)
	}
	cases := map[string]httpwire.Tag{
		"old revision": task.Tag,
		"other open":   New(nil, people, inc).tag(moved.Tag.Rev),
	}
	for name, tag := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := f.PatchTask(ctx, task.ID, tag, &store.TaskPatch{By: alice, Title: &title}); !errors.Is(err, store.ErrStale) {
				t.Errorf("PatchTask under %s = %v, want ErrStale", tag, err)
			}
		})
	}
	t.Run("revisit on open", func(t *testing.T) {
		at := time.Now()
		if _, err := f.PatchTask(ctx, task.ID, moved.Tag, &store.TaskPatch{By: alice, Revisit: &at}); !errors.Is(err, store.ErrNotDraft) {
			t.Errorf("revisit on an open task = %v, want ErrNotDraft", err)
		}
	})
	t.Run("state along the table", func(t *testing.T) {
		done := rule.Done
		got, err := f.PatchTask(ctx, task.ID, moved.Tag, &store.TaskPatch{By: bob, State: &done})
		if err != nil || got.State != rule.Done || got.Closed.IsZero() {
			t.Errorf("PATCH state done = %+v, %v; want done with closed set", got, err)
		}
		open := rule.Open
		if _, err := f.PatchTask(ctx, task.ID, got.Tag, &store.TaskPatch{By: bob, State: &open}); refusal(err) != rule.CodeTransition {
			t.Errorf("PATCH done to open = %v, want transition", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := f.PatchTask(ctx, 99, moved.Tag, &store.TaskPatch{By: alice}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("PatchTask on no task = %v, want ErrNotFound", err)
		}
	})
}

func TestStartMovesThePointer(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	a := create(t, f, store.TaskCreate{Title: "a"})
	b := create(t, f, store.TaskCreate{Title: "b"})
	if _, err := f.Act(ctx, a.ID, inc, rule.Call{Action: rule.ActionTake, Caller: uint64(alice)}, true); err != nil {
		t.Fatal(err)
	}
	got, err := f.Act(ctx, b.ID, inc, rule.Call{Action: rule.ActionTake, Caller: uint64(alice)}, true)
	if err != nil || !got.Current || got.Owner != alice {
		t.Fatalf("take start b = %+v, %v", got, err)
	}
	if first, _ := f.Task(ctx, a.ID); first.Current || first.Owner != alice {
		t.Errorf("a after starting b: current %v owner %d, want owned and not current", first.Current, first.Owner)
	}
	if _, err := f.Act(ctx, b.ID, inc, rule.Call{Action: rule.ActionTake, Caller: uint64(bob)}, false); refusal(err) != rule.CodeTaken {
		t.Errorf("take of another's task = %v, want taken", err)
	}
}

func TestLinks(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	a := create(t, f, store.TaskCreate{Title: "a"})
	b := create(t, f, store.TaskCreate{Title: "b"})
	if _, err := f.Link(ctx, a.ID, inc, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Link(ctx, b.ID, inc, a.ID); refusal(err) != rule.CodeCycle {
		t.Errorf("reciprocal link = %v, want cycle", err)
	}
	got, _ := f.Task(ctx, a.ID)
	if got.NeedsDone || got.ReadySince != (time.Time{}) {
		t.Errorf("a needs an open b: needs_done %v ready_since %v", got.NeedsDone, got.ReadySince)
	}
	if nb, _ := f.Task(ctx, b.ID); len(nb.NeededBy) != 1 || nb.NeededBy[0] != a.ID {
		t.Errorf("b.NeededBy = %v, want [%d]", nb.NeededBy, a.ID)
	}
	if got, err := f.Unlink(ctx, a.ID, inc, b.ID); err != nil || len(got.Needs) != 0 || !got.NeedsDone {
		t.Errorf("Unlink = %+v, %v", got, err)
	}
	if _, err := f.Link(ctx, a.ID, inc, 99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("link to no task = %v, want ErrNotFound", err)
	}
}

func TestProjectCounts(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	p, _ := f.CreateProject(ctx, &store.Project{Name: "v2"})
	create(t, f, store.TaskCreate{Title: "ready", Project: p.ID})
	create(t, f, store.TaskCreate{Title: "owned", Project: p.ID, Own: true})
	create(t, f, store.TaskCreate{Title: "due", Project: p.ID, State: rule.Draft, Revisit: time.Now().Add(-time.Hour)})
	create(t, f, store.TaskCreate{Title: "later", Project: p.ID, State: rule.Draft, Revisit: time.Now().Add(time.Hour)})
	page, err := f.Projects(ctx, store.Window{Limit: 10})
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("Projects = %+v, %v", page, err)
	}
	got := page.Rows[0]
	if got.Remaining != 2 || got.Ready != 1 || got.Drafts != 2 || got.Due != 1 {
		t.Errorf("counts = remaining %d ready %d drafts %d due %d, want 2 1 2 1", got.Remaining, got.Ready, got.Drafts, got.Due)
	}
	name := "v3"
	if _, err := f.PatchProject(ctx, p.ID, p.Tag, store.ProjectPatch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PatchProject(ctx, p.ID, p.Tag, store.ProjectPatch{Name: &name}); !errors.Is(err, store.ErrStale) {
		t.Errorf("PatchProject under the old tag = %v, want ErrStale", err)
	}
	if _, err := f.CreateTask(ctx, &store.TaskCreate{By: alice, Path: "/x", Title: "t", State: rule.Open, Project: 99}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("task in no project = %v, want ErrNotFound", err)
	}
}

func TestWindow(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	for range 5 {
		create(t, f, store.TaskCreate{Title: "t"})
	}
	var seen []wire.TaskID
	var last []byte
	w := store.Window{Limit: 2}
	for {
		page, err := f.Tasks(ctx, &store.TaskQuery{Window: w})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Rows {
			seen = append(seen, r.ID)
		}
		if page.Next == nil {
			last = page.Prev
			break
		}
		w.After = page.Next
	}
	if len(seen) != 5 || seen[0] != 1 || seen[4] != 5 {
		t.Errorf("forward walk = %v, want 1..5", seen)
	}
	back, err := f.Tasks(ctx, &store.TaskQuery{Window: store.Window{After: last, Back: true, Limit: 2}})
	if err != nil || len(back.Rows) != 2 || back.Rows[0].ID != 3 || back.Rows[1].ID != 4 {
		t.Errorf("back from the last page = %+v, %v; want 3 and 4", back.Rows, err)
	}
	if _, err := f.Tasks(ctx, &store.TaskQuery{Window: store.Window{}}); err == nil {
		t.Error("a zero-row window was accepted")
	}
}

func ids(rows []store.Task) []wire.TaskID {
	out := make([]wire.TaskID, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

func TestQueryFilters(t *testing.T) {
	ctx := t.Context()
	at := time.Unix(1000, 0)
	f := New(func() time.Time { return at }, people, inc)
	need := create(t, f, store.TaskCreate{Title: "need", Own: true}) // 1: alice, needed by 2
	waiting := create(t, f, store.TaskCreate{Title: "waiting"})      // 2: needs 1
	free := create(t, f, store.TaskCreate{Title: "free"})            // 3: available
	due := create(t, f, store.TaskCreate{Title: "due", State: rule.Draft, Revisit: at.Add(-time.Minute)})
	later := create(t, f, store.TaskCreate{Title: "later", State: rule.Draft, Revisit: at.Add(2 * time.Hour)})
	if _, err := f.Link(ctx, waiting.ID, inc, need.ID); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Hour)
	if _, err := f.Act(ctx, free.ID, inc, rule.Call{Action: rule.ActionTake, Caller: uint64(bob)}, true); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		q    store.TaskQuery
		want []wire.TaskID
	}{
		{"waiting column", store.TaskQuery{Columns: []rule.Column{rule.ColumnWaiting}}, []wire.TaskID{waiting.ID}},
		{"queued column", store.TaskQuery{Columns: []rule.Column{rule.ColumnQueued}}, []wire.TaskID{need.ID}},
		{"in progress column", store.TaskQuery{Columns: []rule.Column{rule.ColumnInProgress}}, []wire.TaskID{free.ID}},
		{"due", store.TaskQuery{Due: true}, []wire.TaskID{due.ID}},
		{"blocking alice", store.TaskQuery{Blocking: "alice"}, []wire.TaskID{need.ID}},
		{"blocking bob", store.TaskQuery{Blocking: "bob"}, nil},
		{"updated before", store.TaskQuery{UpdatedBefore: at}, []wire.TaskID{need.ID, waiting.ID, due.ID, later.ID}},
		{"since", store.TaskQuery{Since: at}, []wire.TaskID{free.ID}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.q.Window = store.Window{Limit: 10}
			p, err := f.Tasks(ctx, &c.q)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(p.Rows); !slices.Equal(got, c.want) {
				t.Errorf("Tasks(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

func TestPatchOwner(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	open := create(t, f, store.TaskCreate{Title: "open"})
	got, err := f.PatchTask(ctx, open.ID, open.Tag, &store.TaskPatch{By: alice, Owner: new(wire.Name("alice"))})
	if err != nil || got.Owner != alice {
		t.Fatalf("patch owner to the caller = %+v, %v; want owned by alice", got, err)
	}
	got, err = f.PatchTask(ctx, open.ID, got.Tag, &store.TaskPatch{By: alice, Owner: new(wire.Name("bob"))})
	if err != nil || got.Owner != bob {
		t.Fatalf("patch owner to bob = %+v, %v; want owned by bob", got, err)
	}
	if _, err = f.PatchTask(ctx, open.ID, got.Tag, &store.TaskPatch{By: alice, Owner: new(wire.Name("alice"))}); refusal(err) != rule.CodeTaken {
		t.Errorf("patch owner of bob's task = %v, want refusal taken", err)
	}
	d := create(t, f, store.TaskCreate{Title: "idea", State: rule.Draft})
	if _, err = f.PatchTask(ctx, d.ID, d.Tag, &store.TaskPatch{By: alice, Owner: new(wire.Name("alice"))}); refusal(err) != rule.CodeDraft {
		t.Errorf("patch owner of a draft = %v, want refusal draft", err)
	}
	if after, _ := f.Task(ctx, d.ID); after.Owner != 0 || after.Tag != d.Tag {
		t.Errorf("a refused owner patch changed the draft: %+v", after)
	}
}

func TestWait(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	open := create(t, f, store.TaskCreate{Title: "open"})
	for range 2 {
		got, err := f.Wait(ctx, open.ID, inc, bob)
		if err != nil || got.Tag != open.Tag {
			t.Fatalf("Wait = %+v, %v; want the task unchanged", got, err)
		}
	}
	if got := f.waits[open.ID]; !slices.Equal(got, []wire.IdentityID{bob}) {
		t.Errorf("waits = %v, want [bob] once", got)
	}
	if _, err := f.Act(ctx, open.ID, inc, rule.Call{Action: rule.ActionDrop, Caller: uint64(alice)}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Wait(ctx, open.ID, inc, alice); refusal(err) != rule.CodeClosed {
		t.Errorf("Wait on a dropped task = %v, want refusal closed", err)
	}
	if _, err := f.Wait(ctx, 99, inc, alice); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Wait on a missing task = %v, want ErrNotFound", err)
	}
}

func TestPatchStateFollowsTheTable(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	open := create(t, f, store.TaskCreate{Title: "open"})
	if _, err := f.PatchTask(ctx, open.ID, open.Tag, &store.TaskPatch{By: alice, State: new(rule.Draft)}); refusal(err) != rule.CodeTransition {
		t.Errorf("patch an open task to draft = %v, want refusal transition", err)
	}
	got, err := f.PatchTask(ctx, open.ID, open.Tag, &store.TaskPatch{By: alice, State: new(rule.Dropped)})
	if err != nil || got.State != rule.Dropped {
		t.Errorf("patch an open task to dropped = %+v, %v; want dropped", got, err)
	}
}

func TestNamesResolveInTheCall(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	open := create(t, f, store.TaskCreate{Title: "open", Own: true, By: alice})
	got, err := f.Give(ctx, open.ID, inc, alice, "bob")
	if err != nil || got.Owner != bob {
		t.Fatalf("give to bob = %+v, %v; want owned by bob", got, err)
	}
	var unknown *store.UnknownNameError
	if _, err := f.Give(ctx, open.ID, inc, bob, "nobody"); !errors.As(err, &unknown) || unknown.Name != "nobody" {
		t.Errorf("give to nobody = %v, want an UnknownNameError naming nobody", err)
	}
	if _, err := f.PatchTask(ctx, open.ID, got.Tag, &store.TaskPatch{By: bob, Owner: new(wire.Name("nobody"))}); !errors.As(err, &unknown) {
		t.Errorf("patch owner to nobody = %v, want an UnknownNameError", err)
	}
	if _, err := f.Tasks(ctx, &store.TaskQuery{Blocking: "nobody"}); !errors.As(err, &unknown) {
		t.Errorf("blocking nobody = %v, want an UnknownNameError", err)
	}
}

func TestActionsRefuseAnotherHistory(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, inc)
	a, err := f.CreateTask(ctx, &store.TaskCreate{Title: "a", Path: "/workspace/grelot", State: rule.Open})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.CreateTask(ctx, &store.TaskCreate{Title: "b", Path: "/workspace/grelot", State: rule.Open})
	if err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func(wire.Incarnation) error{
		"act": func(i wire.Incarnation) error {
			_, err := f.Act(ctx, a.ID, i, rule.Call{Action: rule.ActionTake, Caller: uint64(alice)}, true)
			return err
		},
		"give":   func(i wire.Incarnation) error { _, err := f.Give(ctx, a.ID, i, alice, "bob"); return err },
		"wait":   func(i wire.Incarnation) error { _, err := f.Wait(ctx, a.ID, i, bob); return err },
		"link":   func(i wire.Incarnation) error { _, err := f.Link(ctx, a.ID, i, b.ID); return err },
		"unlink": func(i wire.Incarnation) error { _, err := f.Unlink(ctx, a.ID, i, b.ID); return err },
	} {
		for _, other := range []wire.Incarnation{"", "inc-0"} {
			if err := call(other); !errors.Is(err, store.ErrIncarnationChanged) {
				t.Errorf("%s under %q: %v, want ErrIncarnationChanged", name, other, err)
			}
		}
	}
	got, err := f.Task(ctx, a.ID)
	if err != nil || got.Owner != 0 || got.Current || len(got.Needs) != 0 || got.Tag.Rev != a.Tag.Rev {
		t.Errorf("after refused actions: %+v %v, want task %d unchanged", got, err, a.ID)
	}
	if len(f.waits[a.ID]) != 0 {
		t.Errorf("waits %v, want none", f.waits[a.ID])
	}
}
