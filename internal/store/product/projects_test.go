package product

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func newProject(t *testing.T, tf *testFile, name string, paths ...ids.WorkPath) store.Project {
	t.Helper()
	got, err := tf.Tasks().CreateProject(t.Context(), &store.Project{Name: name, Paths: paths})
	if err != nil {
		t.Fatalf("CreateProject %q: %v", name, err)
	}
	return got
}

// An edit that sends the current values, or empties refs a task has
// none of, changes nothing and keeps the tag.
func TestANoOpEditKeepsTheTag(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	p := newProject(t, tf, "p", "/workspace/x")
	for _, u := range []store.ProjectUpdate{{}, {Name: new("p")}, {Paths: &[]ids.WorkPath{"/workspace/x"}}, {ClearOutcome: true}} {
		got, err := tf.Tasks().UpdateProject(t.Context(), p.ID, p.Tag, &u)
		if err != nil || got.Tag != p.Tag {
			t.Errorf("the no-op edit %+v answered tag %q, %v; want %q", u, got.Tag, err, p.Tag)
		}
	}
	got, err := tf.Tasks().UpdateProject(t.Context(), p.ID, p.Tag, &store.ProjectUpdate{Name: new("q")})
	if err != nil || got.Tag == p.Tag {
		t.Errorf("a rename answered tag %q, %v; want a new tag", got.Tag, err)
	}
	task := openTask(t, tf, ada.ID, "/workspace/x", "t", false)
	none := []string{}
	same, err := tf.Tasks().UpdateTask(t.Context(), task.ID, task.Tag, &store.TaskUpdate{By: ada.ID, Refs: &none})
	if err != nil || same.Tag != task.Tag {
		t.Errorf("emptying refs the task has none of answered tag %q, %v; want %q", same.Tag, err, task.Tag)
	}
	d := draftTask(t, tf, ada.ID, "/workspace/x", "d")
	revisit := testStart.Add(time.Hour)
	dated, err := tf.Tasks().UpdateTask(t.Context(), d.ID, d.Tag, &store.TaskUpdate{By: ada.ID, Revisit: &revisit})
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := revisit.In(time.FixedZone("UTC+2", 2*60*60))
	again, err := tf.Tasks().UpdateTask(t.Context(), d.ID, dated.Tag, &store.TaskUpdate{By: ada.ID, Revisit: &elsewhere})
	if err != nil || again.Tag != dated.Tag {
		t.Errorf("the same revisit in another offset answered tag %q, %v; want %q", again.Tag, err, dated.Tag)
	}
}

func projectByID(t *testing.T, tf *testFile, id ids.Project) store.Project {
	t.Helper()
	p, err := tf.Tasks().Projects(t.Context(), store.Window{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no project %d in %+v", id, p.Rows)
	return store.Project{}
}

// counts is a project's remaining, ready, drafts and due counts.
func counts(p *store.Project) [4]int { return [4]int{p.Remaining, p.Ready, p.Drafts, p.Due} }

func TestAProjectCreatedOrEditedOverExistingWork(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	p := newProject(t, tf, "outer", "/a")
	task := openTask(t, tf, ada.ID, "/a/b", "task", false)
	d := draftTask(t, tf, ada.ID, "/a/b/c", "draft")
	named, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/a/b", Title: "named", State: rule.Open, By: ada.ID, Project: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := counts(new(projectByID(t, tf, p.ID))); got != [4]int{2, 2, 1, 0} {
		t.Fatalf("P counts %v, want 2 remaining, 2 ready, 1 draft", got)
	}
	q := newProject(t, tf, "inner", "/a/b")
	t.Run("creating Q moves the work it now counts", func(t *testing.T) {
		for _, id := range []ids.Task{task.ID, d.ID} {
			if got := getTask(t, tf, id); got.Counted != q.ID {
				t.Errorf("task %d counts in %d, want Q %d", id, got.Counted, q.ID)
			}
		}
		if got := getTask(t, tf, named.ID); got.Counted != p.ID || got.Project != p.ID {
			t.Errorf("the task naming P reads project %d, counted %d", got.Project, got.Counted)
		}
		if got := counts(&q); got != [4]int{1, 1, 1, 0} {
			t.Errorf("Q's create answered counts %v", got)
		}
		if got := counts(new(projectByID(t, tf, p.ID))); got != [4]int{1, 1, 0, 0} {
			t.Errorf("P counts %v after Q, want the named task alone", got)
		}
		if got := getTask(t, tf, task.ID); got.Tag != task.Tag {
			t.Error("a recount moved the task's tag")
		}
	})
	t.Run("a stale tag changes nothing", func(t *testing.T) {
		_, err := tf.Tasks().UpdateProject(t.Context(), q.ID, "stale", &store.ProjectUpdate{Paths: &[]ids.WorkPath{"/c"}})
		if !errors.Is(err, store.ErrStale) {
			t.Fatalf("a stale edit answered %v, want ErrStale", err)
		}
		if got := getTask(t, tf, task.ID); got.Counted != q.ID {
			t.Errorf("after a refused edit the task counts in %d", got.Counted)
		}
	})
	t.Run("removing the path moves it back", func(t *testing.T) {
		got, err := tf.Tasks().UpdateProject(t.Context(), q.ID, projectByID(t, tf, q.ID).Tag, &store.ProjectUpdate{Paths: &[]ids.WorkPath{"/c"}})
		if err != nil {
			t.Fatal(err)
		}
		if counts(&got) != [4]int{} || got.Tag == q.Tag {
			t.Errorf("Q after the edit reads %+v", got)
		}
		for _, id := range []ids.Task{task.ID, d.ID} {
			if got := getTask(t, tf, id); got.Counted != p.ID {
				t.Errorf("task %d counts in %d, want P %d again", id, got.Counted, p.ID)
			}
		}
	})
	t.Run("the older of two equal projects counts", func(t *testing.T) {
		same := newProject(t, tf, "twin", "/a")
		if got := getTask(t, tf, task.ID); got.Counted != p.ID {
			t.Errorf("with a twin the task counts in %d, want the older P %d", got.Counted, p.ID)
		}
		if got := counts(&same); got != [4]int{} {
			t.Errorf("the younger twin counts %v", got)
		}
	})
	t.Run("an edit keeping its paths keeps every count", func(t *testing.T) {
		cur := projectByID(t, tf, p.ID)
		got, err := tf.Tasks().UpdateProject(t.Context(), p.ID, cur.Tag, &store.ProjectUpdate{Name: new("renamed"), Outcome: new("shipped")})
		if err != nil || got.Name != "renamed" || got.Outcome != "shipped" || counts(&got) != counts(&cur) {
			t.Errorf("a name edit answered %+v, %v", got, err)
		}
		got, err = tf.Tasks().UpdateProject(t.Context(), p.ID, got.Tag, &store.ProjectUpdate{ClearOutcome: true})
		if err != nil || got.Outcome != "" {
			t.Errorf("clearing the outcome answered %+v, %v", got, err)
		}
	})
	t.Run("a missing project", func(t *testing.T) {
		_, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/a", Title: "x", State: rule.Open, By: ada.ID, Project: 99})
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a create naming no project answered %v", err)
		}
		_, err = tf.Tasks().UpdateProject(t.Context(), 99, "", &store.ProjectUpdate{})
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("an edit of no project answered %v", err)
		}
	})
}

func TestProjectsOverlap(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	outer := newProject(t, tf, "outer", "/a")
	inner := newProject(t, tf, "inner", "/a/b", "/x")
	task := openTask(t, tf, ada.ID, "/a/b/c", "task", false)
	d := draftTask(t, tf, ada.ID, "/a/b", "draft")
	if got := counts(new(projectByID(t, tf, inner.ID))); got != [4]int{1, 1, 1, 0} {
		t.Errorf("the counting project reads %v", got)
	}
	if got := counts(new(projectByID(t, tf, outer.ID))); got != [4]int{} {
		t.Errorf("the other project counts %v, want none", got)
	}
	for _, p := range []ids.Project{outer.ID, inner.ID} {
		if got := taskIDs(listTasks(t, tf, store.TaskQuery{Project: p})); !slices.Equal(got, []ids.Task{task.ID, d.ID}) {
			t.Errorf("project %d lists %v, want both as members", p, got)
		}
	}
	t.Run("a task naming the outer project", func(t *testing.T) {
		u, err := tf.Tasks().UpdateTask(t.Context(), task.ID, getTask(t, tf, task.ID).Tag, &store.TaskUpdate{By: ada.ID, Project: &outer.ID})
		if err != nil || u.Counted != outer.ID {
			t.Fatalf("naming outer answered %+v, %v", u, err)
		}
		if got := taskIDs(listTasks(t, tf, store.TaskQuery{Project: inner.ID})); !slices.Equal(got, []ids.Task{d.ID}) {
			t.Errorf("inner lists %v once the task names outer", got)
		}
		if got := counts(new(projectByID(t, tf, outer.ID))); got != [4]int{1, 1, 0, 0} {
			t.Errorf("outer counts %v", got)
		}
		u, err = tf.Tasks().UpdateTask(t.Context(), task.ID, u.Tag, &store.TaskUpdate{By: ada.ID, ClearProject: true})
		if err != nil || u.Counted != inner.ID || u.Project != 0 {
			t.Errorf("clearing the project answered %+v, %v", u, err)
		}
	})
	if got := listTasks(t, tf, store.TaskQuery{Project: 99}); len(got) != 0 {
		t.Errorf("a project no row holds lists %v", taskIDs(got))
	}
}

func TestTheDoneColumn(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	p := newProject(t, tf, "p", "/a")
	open := openTask(t, tf, ada.ID, "/a", "open", false)
	d := draftTask(t, tf, ada.ID, "/a", "draft")
	done := openTask(t, tf, ada.ID, "/a", "done", false)
	dropped := openTask(t, tf, ada.ID, "/a", "dropped", false)
	if _, err := tf.Tasks().Close(t.Context(), done.ID, call(rule.ActionDone, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := tf.Tasks().Close(t.Context(), dropped.ID, call(rule.ActionDrop, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	openTask(t, tf, ada.ID, "/elsewhere", "outside", false)
	for _, scope := range []store.TaskQuery{{Project: p.ID}, {Path: "/a"}} {
		for _, c := range []struct {
			name   string
			states []rule.State
			want   []ids.Task
		}{
			{"done", []rule.State{rule.Done}, []ids.Task{done.ID}},
			{"closed", []rule.State{rule.Done, rule.Dropped}, []ids.Task{done.ID, dropped.ID}},
			{"default", []rule.State{rule.Open, rule.Draft}, []ids.Task{open.ID, d.ID}},
		} {
			q := scope
			q.States = c.states
			if got := taskIDs(listTasks(t, tf, q)); !slices.Equal(got, c.want) {
				t.Errorf("%+v %s lists %v, want %v", scope, c.name, got, c.want)
			}
		}
	}
	if got := counts(new(projectByID(t, tf, p.ID))); got != [4]int{1, 1, 1, 0} {
		t.Errorf("the project counts %v, closed tasks in neither", got)
	}
}

func TestProjectsPageAndSurviveARestart(t *testing.T) {
	tf := newFile(t, nil)
	a := newProject(t, tf, "a", "/a")
	b := newProject(t, tf, "b", "/b")
	first, err := tf.Tasks().Projects(t.Context(), store.Window{Limit: 1})
	if err != nil || len(first.Rows) != 1 || first.Rows[0].ID != a.ID || first.Next == nil {
		t.Fatalf("the first page is %+v, %v", first, err)
	}
	second, err := tf.Tasks().Projects(t.Context(), store.Window{Limit: 1, After: first.Next})
	if err != nil || len(second.Rows) != 1 || second.Rows[0].ID != b.ID || second.Next != nil {
		t.Errorf("the second page is %+v, %v", second, err)
	}
	tf.reopen(t)
	if got := projectByID(t, tf, b.ID); got.Name != "b" || !slices.Equal(got.Paths, []ids.WorkPath{"/b"}) || got.Tag == b.Tag {
		t.Errorf("after a restart project b reads %+v, want its row under a new open's tag", got)
	}
}

func TestProjectCodecGolden(t *testing.T) {
	bolttabletest.GoldenValues(t, projectCodec, "testdata/project.golden", map[string]projectRow{
		"project": {Name: "retry hardening", Outcome: "no loop on 503", Paths: []ids.WorkPath{"/workspace/lib", "/workspace/app"}, Rev: 2},
		"bare":    {Name: "p", Paths: []ids.WorkPath{"/a"}, Rev: 1},
	})
}
