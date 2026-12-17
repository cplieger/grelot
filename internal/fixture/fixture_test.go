//go:build fixture

package fixture

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

const alice, bob ids.Identity = 1, 2

// people resolves alice and bob, the fixture tests' identities.
func people(name ids.Name, _ bool) (ids.Identity, bool) {
	id, ok := map[ids.Name]ids.Identity{"alice": alice, "bob": bob}[name]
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

// An edit that sends the current values, or empties refs a task has
// none of, changes nothing and keeps the tag, as in the product store.
func TestANoOpEditKeepsTheTag(t *testing.T) {
	f := New(nil, people, nil)
	p, err := f.CreateProject(t.Context(), &store.Project{Name: "p", Paths: []ids.WorkPath{"/workspace/x"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []store.ProjectUpdate{{}, {Name: new("p")}, {Paths: &[]ids.WorkPath{"/workspace/x"}}, {ClearOutcome: true}} {
		got, err := f.UpdateProject(t.Context(), p.ID, p.Tag, &u)
		if err != nil || got.Tag != p.Tag {
			t.Errorf("the no-op edit %+v answered tag %q, %v; want %q", u, got.Tag, err, p.Tag)
		}
	}
	if got, err := f.UpdateProject(t.Context(), p.ID, p.Tag, &store.ProjectUpdate{Name: new("q")}); err != nil || got.Tag == p.Tag {
		t.Errorf("a rename answered tag %q, %v; want a new tag", got.Tag, err)
	}
	task := create(t, f, store.TaskCreate{Title: "t"})
	none := []string{}
	same, err := f.UpdateTask(t.Context(), task.ID, task.Tag, &store.TaskUpdate{By: alice, Refs: &none})
	if err != nil || same.Tag != task.Tag {
		t.Errorf("emptying refs the task has none of answered tag %q, %v; want %q", same.Tag, err, task.Tag)
	}
	d := create(t, f, store.TaskCreate{Title: "d", State: rule.Draft})
	revisit := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	dated, err := f.UpdateTask(t.Context(), d.ID, d.Tag, &store.TaskUpdate{By: alice, Revisit: &revisit})
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := revisit.In(time.FixedZone("UTC+2", 2*60*60))
	again, err := f.UpdateTask(t.Context(), d.ID, dated.Tag, &store.TaskUpdate{By: alice, Revisit: &elsewhere})
	if err != nil || again.Tag != dated.Tag {
		t.Errorf("the same revisit in another offset answered tag %q, %v; want %q", again.Tag, err, dated.Tag)
	}
}

func TestDraftNeverOwned(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	t.Run("create", func(t *testing.T) {
		_, err := f.CreateTask(ctx, &store.TaskCreate{By: alice, Path: "/workspace/x", Title: "d", State: rule.Draft, Own: true})
		if refusal(err) != rule.CodeDraft {
			t.Errorf("draft create with own = %v, want task_draft", err)
		}
		if page, _ := f.Tasks(ctx, &store.TaskQuery{Window: store.Window{Limit: 10}}); len(page.Rows) != 0 {
			t.Errorf("a refused create wrote %d rows", len(page.Rows))
		}
	})
	d := create(t, f, store.TaskCreate{Title: "idea", State: rule.Draft})
	for _, a := range []rule.Action{rule.ActionTake, rule.ActionGive, rule.ActionStart, rule.ActionRelease, rule.ActionDone} {
		t.Run(string(a), func(t *testing.T) {
			_, err := f.Act(ctx, d.ID, rule.Call{Action: a, Caller: int64(alice), To: int64(bob)}, false)
			if refusal(err) != rule.CodeDraft {
				t.Errorf("%s on a draft = %v, want task_draft", a, err)
			}
			if got, _ := f.Task(ctx, d.ID); got.Owner != 0 || got.Tag != d.Tag {
				t.Errorf("%s on a draft changed it: owner %d, tag %s", a, got.Owner, got.Tag)
			}
		})
	}
	t.Run("take with start", func(t *testing.T) {
		if _, err := f.Act(ctx, d.ID, rule.Call{Action: rule.ActionTake, Caller: int64(alice)}, true); refusal(err) != rule.CodeDraft {
			t.Errorf("take start on a draft = %v, want task_draft", err)
		}
	})
}

func TestPromotionKeepsTheRecord(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	p, err := f.CreateProject(ctx, &store.Project{Name: "v2", Paths: []ids.WorkPath{"/workspace/grelot"}})
	if err != nil {
		t.Fatal(err)
	}
	need := create(t, f, store.TaskCreate{Title: "need"})
	d := create(t, f, store.TaskCreate{Title: "idea", Body: "quoted words", Project: p.ID, State: rule.Draft, Revisit: time.Now()})
	d, err = f.Link(ctx, d.ID, need.ID)
	if err != nil {
		t.Fatal(err)
	}
	refs := []string{"PR 12"}
	if d, err = f.UpdateTask(ctx, d.ID, d.Tag, &store.TaskUpdate{By: alice, Refs: &refs}); err != nil {
		t.Fatal(err)
	}
	got, err := f.Act(ctx, d.ID, rule.Call{Action: rule.ActionOpenOwn, Caller: int64(bob)}, false)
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
		_, err := f.Act(ctx, d.ID, rule.Call{Action: rule.ActionOpenOwn, Caller: int64(alice)}, false)
		if refusal(err) != rule.CodeAlreadyOpen {
			t.Errorf("open own on an open task = %v, want task_already_open", err)
		}
		same, err := f.Act(ctx, d.ID, rule.Call{Action: rule.ActionOpen, Caller: int64(alice)}, false)
		if err != nil || same.Tag != got.Tag {
			t.Errorf("open on an open task = %v, tag %s, want a no-op at %s", err, same.Tag, got.Tag)
		}
	})
}

func TestUpdateTag(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	task := create(t, f, store.TaskCreate{Title: "a"})
	title := "b"
	moved, err := f.UpdateTask(ctx, task.ID, task.Tag, &store.TaskUpdate{By: alice, Title: &title})
	if err != nil || moved.Title != "b" || moved.Tag == task.Tag {
		t.Fatalf("UpdateTask = %+v, %v; want title b under a new tag", moved, err)
	}
	cases := map[string]string{
		"old revision": task.Tag,
		"other open":   New(nil, people, nil).tag(f.tasks[task.ID].rev),
	}
	for name, tag := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := f.UpdateTask(ctx, task.ID, tag, &store.TaskUpdate{By: alice, Title: &title}); !errors.Is(err, store.ErrStale) {
				t.Errorf("UpdateTask under %s = %v, want ErrStale", tag, err)
			}
		})
	}
	t.Run("revisit on open", func(t *testing.T) {
		at := time.Now()
		if _, err := f.UpdateTask(ctx, task.ID, moved.Tag, &store.TaskUpdate{By: alice, Revisit: &at}); !errors.Is(err, store.ErrNotDraft) {
			t.Errorf("revisit on an open task = %v, want ErrNotDraft", err)
		}
	})
	t.Run("state along the table", func(t *testing.T) {
		done := rule.Done
		got, err := f.UpdateTask(ctx, task.ID, moved.Tag, &store.TaskUpdate{By: bob, State: &done})
		if err != nil || got.State != rule.Done || got.Closed.IsZero() {
			t.Errorf("update state done = %+v, %v; want done with closed set", got, err)
		}
		open := rule.Open
		if _, err := f.UpdateTask(ctx, task.ID, got.Tag, &store.TaskUpdate{By: bob, State: &open}); refusal(err) != rule.CodeTransition {
			t.Errorf("update done to open = %v, want task_transition", err)
		}
	})
	t.Run("clears and keeps", func(t *testing.T) {
		p, err := f.CreateProject(ctx, &store.Project{Name: "v2", Paths: []ids.WorkPath{"/x"}})
		if err != nil {
			t.Fatal(err)
		}
		d := create(t, f, store.TaskCreate{Title: "idea", Body: "words", State: rule.Draft, Revisit: time.Now()})
		d, err = f.UpdateTask(ctx, d.ID, d.Tag, &store.TaskUpdate{By: alice, Project: &p.ID})
		if err != nil || d.Project != p.ID || d.Body != "words" || d.Revisit.IsZero() {
			t.Fatalf("set project = %+v, %v; want the project, body and revisit kept", d, err)
		}
		d, err = f.UpdateTask(ctx, d.ID, d.Tag, &store.TaskUpdate{By: alice, ClearBody: true, ClearProject: true, ClearRevisit: true})
		if err != nil || d.Body != "" || d.Project != 0 || !d.Revisit.IsZero() || d.Title != "idea" {
			t.Errorf("clear = %+v, %v; want body, project and revisit cleared, title kept", d, err)
		}
		if _, err := f.UpdateTask(ctx, d.ID, d.Tag, &store.TaskUpdate{By: alice, Project: new(ids.Project(99))}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("update to no project = %v, want ErrNotFound", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := f.UpdateTask(ctx, 99, moved.Tag, &store.TaskUpdate{By: alice}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("UpdateTask on no task = %v, want ErrNotFound", err)
		}
	})
}

// The secret flags are stored per field, kept by an update that leaves
// the field, set from the new text's match by one that replaces it, and
// dropped by a clear.
func TestSecretFlags(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	task := create(t, f, store.TaskCreate{Title: "a", Body: "b", SecretWarnedBody: true})
	if !task.SecretWarnedBody || task.SecretWarnedTitle {
		t.Fatalf("created %+v, want the body flagged alone", task)
	}
	title := "t"
	got, err := f.UpdateTask(ctx, task.ID, task.Tag, &store.TaskUpdate{By: alice, Title: &title, SecretWarnedTitle: true})
	if err != nil || !got.SecretWarnedTitle || !got.SecretWarnedBody {
		t.Fatalf("title update = %+v, %v; want both flagged", got, err)
	}
	got, err = f.UpdateTask(ctx, task.ID, got.Tag, &store.TaskUpdate{By: alice, Title: &title})
	if err != nil || got.SecretWarnedTitle || !got.SecretWarnedBody {
		t.Fatalf("clean title = %+v, %v; want the title's flag dropped, the body's kept", got, err)
	}
	got, err = f.UpdateTask(ctx, task.ID, got.Tag, &store.TaskUpdate{By: alice, ClearBody: true})
	if err != nil || got.SecretWarnedBody {
		t.Errorf("clear body = %+v, %v; want the body's flag dropped", got, err)
	}
}

func TestStartMovesThePointer(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	a := create(t, f, store.TaskCreate{Title: "a"})
	b := create(t, f, store.TaskCreate{Title: "b"})
	if _, err := f.Act(ctx, a.ID, rule.Call{Action: rule.ActionTake, Caller: int64(alice)}, true); err != nil {
		t.Fatal(err)
	}
	got, err := f.Act(ctx, b.ID, rule.Call{Action: rule.ActionTake, Caller: int64(alice)}, true)
	if err != nil || !got.Current || got.Owner != alice {
		t.Fatalf("take start b = %+v, %v", got, err)
	}
	if first, _ := f.Task(ctx, a.ID); first.Current || first.Owner != alice {
		t.Errorf("a after starting b: current %v owner %d, want owned and not current", first.Current, first.Owner)
	}
	if _, err := f.Act(ctx, b.ID, rule.Call{Action: rule.ActionTake, Caller: int64(bob)}, false); refusal(err) != rule.CodeTaken {
		t.Errorf("take of another's task = %v, want task_taken", err)
	}
}

func TestLinks(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	a := create(t, f, store.TaskCreate{Title: "a"})
	b := create(t, f, store.TaskCreate{Title: "b"})
	if _, err := f.Link(ctx, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Link(ctx, b.ID, a.ID); refusal(err) != rule.CodeCycle {
		t.Errorf("reciprocal link = %v, want task_cycle", err)
	}
	got, _ := f.Task(ctx, a.ID)
	if got.NeedsDone || got.ReadySince != (time.Time{}) {
		t.Errorf("a needs an open b: needs_done %v ready_since %v", got.NeedsDone, got.ReadySince)
	}
	if nb, _ := f.Task(ctx, b.ID); len(nb.NeededBy) != 1 || nb.NeededBy[0] != a.ID {
		t.Errorf("b.NeededBy = %v, want [%d]", nb.NeededBy, a.ID)
	}
	if got, err := f.Unlink(ctx, a.ID, b.ID); err != nil || len(got.Needs) != 0 || !got.NeedsDone {
		t.Errorf("Unlink = %+v, %v", got, err)
	}
	if _, err := f.Link(ctx, a.ID, 99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("link to no task = %v, want ErrNotFound", err)
	}
}

func TestProjectCounts(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	p, _ := f.CreateProject(ctx, &store.Project{Name: "v2", Outcome: "shipped"})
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
	renamed, err := f.UpdateProject(ctx, p.ID, p.Tag, &store.ProjectUpdate{Name: &name})
	if err != nil || renamed.Outcome != p.Outcome || renamed.Name != "v3" {
		t.Fatalf("rename = %+v, %v; want the name set and the outcome kept", renamed, err)
	}
	if cleared, err := f.UpdateProject(ctx, p.ID, renamed.Tag, &store.ProjectUpdate{ClearOutcome: true}); err != nil || cleared.Outcome != "" || cleared.Name != "v3" {
		t.Errorf("clear outcome = %+v, %v; want no outcome and the name kept", cleared, err)
	}
	if _, err := f.UpdateProject(ctx, p.ID, p.Tag, &store.ProjectUpdate{Name: &name}); !errors.Is(err, store.ErrStale) {
		t.Errorf("UpdateProject under the old tag = %v, want ErrStale", err)
	}
	if _, err := f.CreateTask(ctx, &store.TaskCreate{By: alice, Path: "/x", Title: "t", State: rule.Open, Project: 99}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("task in no project = %v, want ErrNotFound", err)
	}
}

func TestWindow(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	for range 5 {
		create(t, f, store.TaskCreate{Title: "t"})
	}
	var seen []ids.Task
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

func taskIDs(rows []store.Task) []ids.Task {
	out := make([]ids.Task, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

func TestQueryFilters(t *testing.T) {
	ctx := t.Context()
	at := time.Unix(1000, 0)
	f := New(func() time.Time { return at }, people, nil)
	need := create(t, f, store.TaskCreate{Title: "need", Own: true}) // 1: alice, needed by 2
	waiting := create(t, f, store.TaskCreate{Title: "waiting"})      // 2: needs 1
	free := create(t, f, store.TaskCreate{Title: "free"})            // 3: available
	due := create(t, f, store.TaskCreate{Title: "due", State: rule.Draft, Revisit: at.Add(-time.Minute)})
	later := create(t, f, store.TaskCreate{Title: "later", State: rule.Draft, Revisit: at.Add(2 * time.Hour)})
	if _, err := f.Link(ctx, waiting.ID, need.ID); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Hour)
	if _, err := f.Act(ctx, free.ID, rule.Call{Action: rule.ActionTake, Caller: int64(bob)}, true); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		q    store.TaskQuery
		want []ids.Task
	}{
		{"waiting column", store.TaskQuery{Columns: []rule.Column{rule.ColumnWaiting}}, []ids.Task{waiting.ID}},
		{"queued column", store.TaskQuery{Columns: []rule.Column{rule.ColumnQueued}}, []ids.Task{need.ID}},
		{"in progress column", store.TaskQuery{Columns: []rule.Column{rule.ColumnInProgress}}, []ids.Task{free.ID}},
		{"due", store.TaskQuery{Due: true}, []ids.Task{due.ID}},
		{"blocking alice", store.TaskQuery{Blocking: "alice"}, []ids.Task{need.ID}},
		{"blocking bob", store.TaskQuery{Blocking: "bob"}, nil},
		{"updated before", store.TaskQuery{UpdatedBefore: at}, []ids.Task{need.ID, waiting.ID, due.ID, later.ID}},
		{"since", store.TaskQuery{Since: at}, []ids.Task{free.ID}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.q.Window = store.Window{Limit: 10}
			p, err := f.Tasks(ctx, &c.q)
			if err != nil {
				t.Fatal(err)
			}
			if got := taskIDs(p.Rows); !slices.Equal(got, c.want) {
				t.Errorf("Tasks(%s) = %v, want %v", c.name, got, c.want)
			}
		})
	}
}

func TestPatchOwner(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	open := create(t, f, store.TaskCreate{Title: "open"})
	got, err := f.UpdateTask(ctx, open.ID, open.Tag, &store.TaskUpdate{By: alice, Owner: new(ids.Name("alice"))})
	if err != nil || got.Owner != alice {
		t.Fatalf("patch owner to the caller = %+v, %v; want owned by alice", got, err)
	}
	got, err = f.UpdateTask(ctx, open.ID, got.Tag, &store.TaskUpdate{By: alice, Owner: new(ids.Name("bob"))})
	if err != nil || got.Owner != bob {
		t.Fatalf("patch owner to bob = %+v, %v; want owned by bob", got, err)
	}
	if _, err = f.UpdateTask(ctx, open.ID, got.Tag, &store.TaskUpdate{By: alice, Owner: new(ids.Name("alice"))}); refusal(err) != rule.CodeTaken {
		t.Errorf("patch owner of bob's task = %v, want task_taken", err)
	}
	d := create(t, f, store.TaskCreate{Title: "idea", State: rule.Draft})
	if _, err = f.UpdateTask(ctx, d.ID, d.Tag, &store.TaskUpdate{By: alice, Owner: new(ids.Name("alice"))}); refusal(err) != rule.CodeDraft {
		t.Errorf("patch owner of a draft = %v, want task_draft", err)
	}
	if after, _ := f.Task(ctx, d.ID); after.Owner != 0 || after.Tag != d.Tag {
		t.Errorf("a refused owner patch changed the draft: %+v", after)
	}
}

func TestWait(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	open := create(t, f, store.TaskCreate{Title: "open"})
	for range 2 {
		got, err := f.Wait(ctx, open.ID, bob)
		if err != nil || got.Tag != open.Tag {
			t.Fatalf("Wait = %+v, %v; want the task unchanged", got, err)
		}
	}
	if got := f.waits[open.ID]; !slices.Equal(got, []ids.Identity{bob}) {
		t.Errorf("waits = %v, want [bob] once", got)
	}
	if _, err := f.Act(ctx, open.ID, rule.Call{Action: rule.ActionDrop, Caller: int64(alice)}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Wait(ctx, open.ID, alice); refusal(err) != rule.CodeClosed {
		t.Errorf("Wait on a dropped task = %v, want task_closed", err)
	}
	if _, err := f.Wait(ctx, 99, alice); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Wait on a missing task = %v, want ErrNotFound", err)
	}
}

func TestPatchStateFollowsTheTable(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	open := create(t, f, store.TaskCreate{Title: "open"})
	if _, err := f.UpdateTask(ctx, open.ID, open.Tag, &store.TaskUpdate{By: alice, State: new(rule.Draft)}); refusal(err) != rule.CodeTransition {
		t.Errorf("patch an open task to draft = %v, want refusal transition", err)
	}
	got, err := f.UpdateTask(ctx, open.ID, open.Tag, &store.TaskUpdate{By: alice, State: new(rule.Dropped)})
	if err != nil || got.State != rule.Dropped {
		t.Errorf("patch an open task to dropped = %+v, %v; want dropped", got, err)
	}
}

func TestNamesResolveInTheCall(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	open := create(t, f, store.TaskCreate{Title: "open", Own: true, By: alice})
	got, err := f.Give(ctx, open.ID, alice, "bob")
	if err != nil || got.Owner != bob {
		t.Fatalf("give to bob = %+v, %v; want owned by bob", got, err)
	}
	var unknown *store.UnknownNameError
	if _, err := f.Give(ctx, open.ID, bob, "nobody"); !errors.As(err, &unknown) || unknown.Name != "nobody" {
		t.Errorf("give to nobody = %v, want an UnknownNameError naming nobody", err)
	}
	if _, err := f.UpdateTask(ctx, open.ID, got.Tag, &store.TaskUpdate{By: bob, Owner: new(ids.Name("nobody"))}); !errors.As(err, &unknown) {
		t.Errorf("patch owner to nobody = %v, want an UnknownNameError", err)
	}
	if _, err := f.Tasks(ctx, &store.TaskQuery{Blocking: "nobody"}); !errors.As(err, &unknown) {
		t.Errorf("blocking nobody = %v, want an UnknownNameError", err)
	}
}

// A release records the owner the task lost, and a take, a done or a drop
// clears the record.
func TestReleaseKeepsTheLastOwner(t *testing.T) {
	ctx := t.Context()
	f := New(nil, people, nil)
	task := create(t, f, store.TaskCreate{Title: "r", Own: true})
	released, err := f.Act(ctx, task.ID, rule.Call{Action: rule.ActionRelease, Caller: int64(alice)}, false)
	if err != nil || released.Owner != 0 || released.LastOwner != alice || released.UnownedReason != store.FreedReleased || released.UnownedSince.IsZero() {
		t.Fatalf("release = %+v, %v; want alice as the last owner, released", released, err)
	}
	taken, err := f.Act(ctx, task.ID, rule.Call{Action: rule.ActionTake, Caller: int64(bob)}, false)
	if err != nil || taken.LastOwner != 0 || !taken.UnownedSince.IsZero() || taken.UnownedReason != "" {
		t.Errorf("take = %+v, %v; want the last owner cleared", taken, err)
	}
	if _, err := f.Act(ctx, task.ID, rule.Call{Action: rule.ActionRelease, Caller: int64(bob)}, false); err != nil {
		t.Fatal(err)
	}
	dropped, err := f.Close(ctx, task.ID, rule.Call{Action: rule.ActionDrop, Caller: int64(bob)}, "")
	if err != nil || dropped.LastOwner != 0 {
		t.Errorf("drop = %+v, %v; want the last owner cleared", dropped, err)
	}
}

// blockingFixture is alice's tasks as a blocking read sees them: tie
// (hb 2, uc 2), both (hb 2, uc 1), chain (hb 2, uc 1, a later id) and
// draft (hb 1, uc 1, its one dependant a draft); closed's only dependant
// is dropped, so it blocks nothing.
type blockingFixture struct {
	f                              *Tasks
	tie, both, chain, draft, other store.Task
}

func newBlockingFixture(t *testing.T) *blockingFixture {
	t.Helper()
	ctx := t.Context()
	f := New(nil, people, nil)
	b := &blockingFixture{f: f}
	link := func(task, needs store.Task) {
		t.Helper()
		if _, err := f.Link(ctx, task.ID, needs.ID); err != nil {
			t.Fatal(err)
		}
	}
	b.both = create(t, f, store.TaskCreate{Title: "both", Own: true})
	b.chain = create(t, f, store.TaskCreate{Title: "chain", Own: true})
	b.draft = create(t, f, store.TaskCreate{Title: "draft", Own: true})
	closed := create(t, f, store.TaskCreate{Title: "closed", Own: true})
	b.tie = create(t, f, store.TaskCreate{Title: "tie", Own: true})
	b.other = create(t, f, store.TaskCreate{Title: "other"})
	alone := create(t, f, store.TaskCreate{Title: "alone"})
	link(alone, b.both)
	shared := create(t, f, store.TaskCreate{Title: "shared"})
	link(shared, b.both)
	link(shared, b.other)
	middle := create(t, f, store.TaskCreate{Title: "middle", Own: true, By: bob})
	link(middle, b.chain)
	link(create(t, f, store.TaskCreate{Title: "end"}), middle)
	link(create(t, f, store.TaskCreate{Title: "idea", State: rule.Draft}), b.draft)
	gone := create(t, f, store.TaskCreate{Title: "gone"})
	link(gone, closed)
	if _, err := f.Close(ctx, gone.ID, rule.Call{Action: rule.ActionDrop, Caller: int64(alice)}, ""); err != nil {
		t.Fatal(err)
	}
	link(create(t, f, store.TaskCreate{Title: "one"}), b.tie)
	link(create(t, f, store.TaskCreate{Title: "two"}), b.tie)
	return b
}

func TestBlockingRead(t *testing.T) {
	ctx := t.Context()
	b := newBlockingFixture(t)
	read := func(q store.TaskQuery) []store.Task {
		t.Helper()
		q.Window = store.Window{Limit: 10}
		p, err := b.f.Tasks(ctx, &q)
		if err != nil {
			t.Fatal(err)
		}
		return p.Rows
	}
	rows := read(store.TaskQuery{Blocking: "alice"})
	want := []ids.Task{b.tie.ID, b.both.ID, b.chain.ID, b.draft.ID}
	if got := taskIDs(rows); !slices.Equal(got, want) {
		t.Fatalf("blocking alice = %v, want %v", got, want)
	}
	t.Run("counts", func(t *testing.T) {
		for i, c := range [][2]int{{2, 2}, {2, 1}, {2, 1}, {1, 1}} {
			if rows[i].HoldsBack != c[0] || rows[i].UnblocksCount != c[1] {
				t.Errorf("%s: holds back %d, unblocks %d; want %d and %d", rows[i].Title, rows[i].HoldsBack, rows[i].UnblocksCount, c[0], c[1])
			}
		}
	})
	t.Run("dependants", func(t *testing.T) {
		both := rows[1].Dependants
		if len(both) != 2 || both[0].Title != "alone" || !both[0].Unblocks || both[0].Column != rule.ColumnWaiting ||
			both[1].Title != "shared" || both[1].Unblocks || both[1].Owner != 0 {
			t.Errorf("both's dependants = %+v, want alone (unblocks, waiting) then shared", both)
		}
		if chain := rows[2].Dependants; len(chain) != 1 || chain[0].Owner != bob || !chain[0].Unblocks {
			t.Errorf("chain's dependants = %+v, want bob's middle, unblocked by it", chain)
		}
		if draft := rows[3].Dependants; len(draft) != 1 || draft[0].Column != rule.ColumnDrafts || !draft[0].Unblocks {
			t.Errorf("draft's dependants = %+v, want the draft idea", draft)
		}
	})
	t.Run("by id", func(t *testing.T) {
		if got := taskIDs(read(store.TaskQuery{BlockingID: alice})); !slices.Equal(got, want) {
			t.Errorf("blocking id alice = %v, want %v", got, want)
		}
	})
	t.Run("not blocking", func(t *testing.T) {
		for _, r := range read(store.TaskQuery{}) {
			if r.Dependants != nil || r.HoldsBack != 0 || r.UnblocksCount != 0 {
				t.Errorf("%s outside a blocking read carries %d dependants, holds back %d", r.Title, len(r.Dependants), r.HoldsBack)
			}
		}
	})
	t.Run("dropped need", func(t *testing.T) {
		if _, err := b.f.Close(ctx, b.other.ID, rule.Call{Action: rule.ActionDrop, Caller: int64(alice)}, ""); err != nil {
			t.Fatal(err)
		}
		if shared := read(store.TaskQuery{Blocking: "alice"})[1].Dependants[1]; shared.Unblocks {
			t.Errorf("shared with a dropped need = %+v, want no unblocks: a dropped need never satisfies", shared)
		}
	})
}

func TestBlockingWindow(t *testing.T) {
	ctx := t.Context()
	b := newBlockingFixture(t)
	var fwd []ids.Task
	w := store.Window{Limit: 3}
	var last store.Page[store.Task]
	for {
		p, err := b.f.Tasks(ctx, &store.TaskQuery{Blocking: "alice", Window: w})
		if err != nil {
			t.Fatal(err)
		}
		fwd, last = append(fwd, taskIDs(p.Rows)...), p
		if p.Next == nil {
			break
		}
		if len(p.Next) != 24 {
			t.Errorf("a blocking position of %d bytes, want 24", len(p.Next))
		}
		w.After = p.Next
	}
	if want := []ids.Task{b.tie.ID, b.both.ID, b.chain.ID, b.draft.ID}; !slices.Equal(fwd, want) {
		t.Errorf("forward = %v, want %v", fwd, want)
	}
	back, err := b.f.Tasks(ctx, &store.TaskQuery{Blocking: "alice", Window: store.Window{After: last.Prev, Back: true, Limit: 2}})
	if got := taskIDs(back.Rows); err != nil || !slices.Equal(got, []ids.Task{b.both.ID, b.chain.ID}) || back.Offset != 1 {
		t.Errorf("back from the last page = %v at %d, %v; want both and chain at 1", got, back.Offset, err)
	}
	if _, err := b.f.Tasks(ctx, &store.TaskQuery{Blocking: "alice", Window: store.Window{After: make([]byte, 8), Limit: 2}}); err == nil {
		t.Error("an id position was accepted by a blocking read")
	}
}
