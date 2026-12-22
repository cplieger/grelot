package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// project creates a project named name over paths as ada.
func (ps *productServer) project(t *testing.T, name string, paths ...string) ProjectRow {
	t.Helper()
	rec := ps.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": name, "paths": paths})
	if rec.Code != http.StatusCreated {
		t.Fatalf("project %s: %d %s", name, rec.Code, rec.Body)
	}
	return decode[ProjectRow](t, rec)
}

// projectRow is project id's row in GET /api/projects as who reads it.
func (ps *productServer) projectRow(t *testing.T, who string, id wire.ProjectID) ProjectRow {
	t.Helper()
	rec := ps.call(t, who, http.MethodGet, "/api/projects", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("projects: %d %s", rec.Code, rec.Body)
	}
	for _, p := range decode[httpwire.List[ProjectRow]](t, rec).Items {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("GET /api/projects lists no project %d", id)
	return ProjectRow{}
}

// task is task id's row as who reads it.
func (ps *productServer) task(t *testing.T, who string, id wire.TaskID) TaskRow {
	t.Helper()
	rec := ps.call(t, who, http.MethodGet, taskURL(id, ""), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("task %d: %d %s", id, rec.Code, rec.Body)
	}
	return decode[TaskRow](t, rec)
}

// countedIn is the project a task row counts in, or 0 for none.
func countedIn(r *TaskRow) wire.ProjectID {
	if r.Project == nil {
		return 0
	}
	return *r.Project
}

func projectUpdateURL(id wire.ProjectID) string {
	return "/api/projects/" + strconv.FormatInt(int64(id), 10) + "/update"
}

// Two clients each take one project's tag from GET /api/projects: the
// first update with it succeeds, the second answers 412 stale_version
// with every task's counted project and the project's counts unchanged.
func TestProductTwoClientsUpdateAProject(t *testing.T) {
	ps := newProductServer(t).people(t)
	p := ps.project(t, "v2", "/workspace/grelot")
	tasks := []TaskRow{
		ps.create(t, map[string]any{"title": "at the root"}),
		ps.create(t, map[string]any{"title": "deeper", "path": "/workspace/grelot/internal"}),
	}
	adas, bobs := ps.projectRow(t, asAda, p.ID), ps.projectRow(t, asBob, p.ID)
	if adas.Tag != bobs.Tag || adas.Remaining != 2 {
		t.Fatalf("the clients read %+v and %+v, want one tag and 2 remaining", adas, bobs)
	}
	for _, task := range tasks {
		row := ps.task(t, asBob, task.ID)
		if got := countedIn(&row); got != p.ID {
			t.Fatalf("task %d counts in %d before the updates, want %d", task.ID, got, p.ID)
		}
	}
	rec := ps.update(t, asAda, projectUpdateURL(p.ID), adas.Tag, map[string]any{"name": "v2.0"})
	if rec.Code != http.StatusOK {
		t.Fatalf("the first update: %d %s", rec.Code, rec.Body)
	}
	won := decode[ProjectRow](t, rec)
	wantCode(t, ps.update(t, asBob, projectUpdateURL(p.ID), bobs.Tag, map[string]any{"paths": []string{"/workspace/other"}}),
		http.StatusPreconditionFailed, "stale_version")
	after := ps.projectRow(t, asBob, p.ID)
	if after.Tag != won.Tag || after.Name != "v2.0" || !slices.Equal(after.Paths, p.Paths) || after.Remaining != 2 || after.Ready != 2 {
		t.Errorf("after the stale update the project reads %+v, want the first update's tag and name, its paths and 2 remaining, 2 ready", after)
	}
	for _, task := range tasks {
		row := ps.task(t, asBob, task.ID)
		if got := countedIn(&row); got != p.ID {
			t.Errorf("task %d counts in %d after the stale update, want %d", task.ID, got, p.ID)
		}
	}
}

// The same for POST /api/tasks/{id}/update from a task row's tag: the
// stale update moves no field and no count, its project included.
func TestProductTwoClientsUpdateATask(t *testing.T) {
	ps := newProductServer(t).people(t)
	p := ps.project(t, "v2", "/workspace/grelot")
	q := ps.project(t, "elsewhere", "/workspace/other")
	task := ps.create(t, map[string]any{"title": "t"})
	adas, bobs := ps.task(t, asAda, task.ID), ps.task(t, asBob, task.ID)
	if adas.Tag != bobs.Tag || countedIn(&adas) != p.ID {
		t.Fatalf("the clients read %+v and %+v, want one tag, counted in %d", adas, bobs, p.ID)
	}
	rec := ps.update(t, asAda, taskURL(task.ID, "update"), adas.Tag, map[string]any{"title": "ada's"})
	if rec.Code != http.StatusOK {
		t.Fatalf("the first update: %d %s", rec.Code, rec.Body)
	}
	won := decode[TaskRow](t, rec)
	wantCode(t, ps.update(t, asBob, taskURL(task.ID, "update"), bobs.Tag, map[string]any{"title": "bob's", "project": q.ID}),
		http.StatusPreconditionFailed, "stale_version")
	if got := ps.task(t, asBob, task.ID); got.Tag != won.Tag || got.Title != "ada's" || countedIn(&got) != p.ID {
		t.Errorf("after the stale update the task reads %+v, want the first update's tag and title, counted in %d", got, p.ID)
	}
	if got := ps.projectRow(t, asBob, q.ID); got.Remaining != 0 {
		t.Errorf("the stale update counted the task in %+v", got)
	}
}

// taskStore names Tasks for embedding: a field named Tasks would hide
// the interface's Tasks method.
type taskStore = Tasks

// overlapTasks holds the first n Act calls until all n have reached the
// store, so they are in flight together; later calls pass at once. A call
// missing after 10 s fails the test and lets the others through.
type overlapTasks struct {
	taskStore
	arrived chan struct{}
	release chan struct{}
}

func overlapping(t *testing.T, ps *productServer, n int) {
	t.Helper()
	o := &overlapTasks{taskStore: ps.stores.Tasks, arrived: make(chan struct{}, n), release: make(chan struct{})}
	go func() {
		defer close(o.release)
		for range n {
			select {
			case <-o.arrived:
			case <-time.After(10 * time.Second):
				t.Errorf("fewer than %d calls reached the store together", n)
				return
			}
		}
	}()
	ps.stores.Tasks = o
	ps.restart(t)
}

func (o *overlapTasks) Act(ctx context.Context, id ids.Task, c rule.Call, start bool) (store.Task, error) {
	select {
	case o.arrived <- struct{}{}:
	default:
	}
	<-o.release
	return o.taskStore.Act(ctx, id, c, start)
}

// takeAll serves every request at once, each on its own goroutine, and
// answers the recorders in the requests' order.
func (ps *productServer) takeAll(rs []*http.Request) []*httptest.ResponseRecorder {
	recs := make([]*httptest.ResponseRecorder, len(rs))
	var wg sync.WaitGroup
	for i, r := range rs {
		wg.Go(func() { recs[i] = ps.serve(r) })
	}
	wg.Wait()
	return recs
}

// asReq is a request served as who, one of the as* callers.
func asReq(t *testing.T, who, method, target string, body any) *http.Request {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	return req(t, method, target, p, session, body)
}

// "Two agents taking at once" through the take row: one take wins, the
// other answers task_taken naming the winner, and only the winner's
// current task moves.
func TestProductTwoAgentsTakingAtOnce(t *testing.T) {
	ps := newProductServer(t).people(t)
	task := ps.create(t, map[string]any{"title": "contested"})
	overlapping(t, ps, 2)
	who := []string{asAda, asBob}
	rs := make([]*http.Request, len(who))
	for i, w := range who {
		rs[i] = asReq(t, w, http.MethodPost, taskURL(task.ID, "take"), map[string]any{"start": true})
	}
	recs := ps.takeAll(rs)
	owner := ps.task(t, asAda, task.ID).Owner
	if owner == nil {
		t.Fatalf("no take won: %d %s, %d %s", recs[0].Code, recs[0].Body, recs[1].Code, recs[1].Body)
	}
	wins := 0
	for i, rec := range recs {
		me := decode[MeAnswer](t, ps.call(t, who[i], http.MethodGet, "/api/me", nil))
		switch rec.Code {
		case http.StatusOK:
			wins++
			if me.Current == nil || *me.Current != task.ID {
				t.Errorf("the winner's current task is %v, want %d", me.Current, task.ID)
			}
		case http.StatusConflict:
			if env := envelope(t, rec); string(env.Code) != string(rule.CodeTaken) || !strings.Contains(env.Message, "@"+string(owner.Name)) {
				t.Errorf("the losing take answered %s %q, want task_taken naming @%s", env.Code, env.Message, owner.Name)
			}
			if me.Current != nil {
				t.Errorf("the loser's current task is %d, want none", *me.Current)
			}
		default:
			t.Errorf("a take answered %d %s, want 200 or 409", rec.Code, rec.Body)
		}
	}
	if wins != 1 {
		t.Errorf("%d takes won, want 1", wins)
	}
}

// Five workers, three ready tasks, the plain take row (take-next's keyed
// row waits for its replay table): each worker takes the tasks by id in
// one order, moving to the next on task_taken, so three end owning one
// task each and two own none.
func TestProductFiveWorkersOnThreeTasks(t *testing.T) {
	ps := newProductServer(t).people(t)
	workers := []string{asAda, asBob}
	for _, name := range []wire.Name{"cyd", "dan", "eve"} {
		key, session := "k-"+string(name), "test:s-"+string(name)
		ps.register(t, key, session, name)
		workers = append(workers, "key "+key+"|"+session)
	}
	var order []wire.TaskID
	for _, title := range []string{"one", "two", "three"} {
		order = append(order, ps.create(t, map[string]any{"title": title}).ID)
	}
	overlapping(t, ps, len(workers))
	took := make([]wire.TaskID, len(workers))
	refused := make([][]string, len(workers))
	var wg sync.WaitGroup
	for i := range workers {
		p, session, _ := strings.Cut(workers[i], "|")
		rs := make([]*http.Request, len(order))
		for j, id := range order {
			rs[j] = req(t, http.MethodPost, taskURL(id, "take"), p, session, map[string]any{})
		}
		wg.Go(func() {
			for j, r := range rs {
				rec := ps.serve(r)
				if rec.Code == http.StatusOK {
					took[i] = order[j]
					return
				}
				var env httpwire.Envelope
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusConflict {
					refused[i] = append(refused[i], strconv.Itoa(rec.Code)+" "+rec.Body.String())
					continue
				}
				refused[i] = append(refused[i], string(env.Code))
			}
		})
	}
	wg.Wait()
	owners := map[wire.TaskID]int{}
	for i, id := range took {
		for _, code := range refused[i] {
			if code != string(rule.CodeTaken) {
				t.Errorf("worker %d was refused %s, want only task_taken", i, code)
			}
		}
		if id == 0 {
			if len(refused[i]) != len(order) {
				t.Errorf("worker %d took nothing after %d refusals, want %d", i, len(refused[i]), len(order))
			}
			continue
		}
		owners[id]++
		if got := ps.task(t, asAda, id).Owner; got == nil || got.Name != ps.nameOf(t, workers[i]) {
			t.Errorf("task %d is owned by %v, want worker %d", id, got, i)
		}
	}
	if len(owners) != len(order) {
		t.Errorf("the workers took %v, want each of %v once", owners, order)
	}
	for id, n := range owners {
		if n != 1 {
			t.Errorf("task %d answered %d takes, want 1", id, n)
		}
	}
}

// nameOf is the name who acts as.
func (ps *productServer) nameOf(t *testing.T, who string) wire.Name {
	t.Helper()
	me := decode[MeAnswer](t, ps.call(t, who, http.MethodGet, "/api/me", nil))
	if me.Identity == nil {
		t.Fatalf("%s acts as nobody", who)
	}
	return me.Identity.Name
}

// "Competing starts and retries" through the begin row: a begin of
// another's task or of an unowned one is refused task_not_owner and
// leaves the caller's current task, a second begin of the current task
// changes nothing, and an edit of it writes no second started post.
func TestProductCompetingStartsAndRetries(t *testing.T) {
	ps := newProductServer(t).people(t)
	owned := ps.create(t, map[string]any{"title": "ada's", "own": true})
	free := ps.create(t, map[string]any{"title": "nobody's"})
	rec := ps.call(t, asBob, http.MethodPost, "/api/tasks", map[string]any{"title": "bob's", "path": "/workspace/b", "own": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bob's task: %d %s", rec.Code, rec.Body)
	}
	mine := decode[TaskRow](t, rec)
	if rec := ps.call(t, asBob, http.MethodPost, taskURL(mine.ID, "begin"), nil); rec.Code != http.StatusOK {
		t.Fatalf("bob's begin: %d %s", rec.Code, rec.Body)
	}
	wantCode(t, ps.call(t, asBob, http.MethodPost, taskURL(owned.ID, "begin"), nil), http.StatusConflict, string(rule.CodeNotOwner))
	for _, who := range []string{asAda, asBob} {
		wantCode(t, ps.call(t, who, http.MethodPost, taskURL(free.ID, "begin"), nil), http.StatusConflict, string(rule.CodeNotOwner))
	}
	if me := decode[MeAnswer](t, ps.call(t, asBob, http.MethodGet, "/api/me", nil)); me.Current == nil || *me.Current != mine.ID {
		t.Errorf("after the refused begins bob's current task is %v, want %d", me.Current, mine.ID)
	}
	started := decode[TaskRow](t, ps.call(t, asAda, http.MethodPost, taskURL(owned.ID, "begin"), nil))
	again := decode[TaskRow](t, ps.call(t, asAda, http.MethodPost, taskURL(owned.ID, "begin"), nil))
	if again.Tag != started.Tag {
		t.Error("beginning the current task again changed it")
	}
	if rec := ps.update(t, asAda, taskURL(owned.ID, "update"), again.Tag, map[string]any{"title": "edited while current"}); rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body)
	}
	rec = ps.call(t, asAda, http.MethodGet, "/api/history?about=task:"+strconv.FormatInt(int64(owned.ID), 10), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history: %d %s", rec.Code, rec.Body)
	}
	n := 0
	for _, m := range decode[HistoryPage](t, rec).Items {
		if m.Status != nil && *m.Status == rule.StatusStarted {
			n++
		}
		if m.Status != nil && m.Sender != nil {
			t.Errorf("the server post %s names sender %+v, want none", m.Ref, *m.Sender)
		}
	}
	if n != 1 {
		t.Errorf("two begins and an edit wrote %d started posts, want 1", n)
	}
}

// The task and project rows' answers over the product file stay inside
// each row's declared shapes, as TestContract checks them over the
// fixture.
func TestProductTaskContract(t *testing.T) {
	ps := newProductServer(t).people(t)
	a := ps.create(t, map[string]any{"title": "a"})
	b := ps.create(t, map[string]any{"title": "b"})
	c := ps.create(t, map[string]any{"title": "c"})
	d := ps.create(t, map[string]any{"title": "d", "state": "draft", "revisit": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	project := ps.project(t, "p", "/workspace/grelot")
	ada := func(m, target string, body any) *http.Request { return req(t, m, target, "key k1", "test:s-ada", body) }
	tagged := func(r *http.Request, tag string) *http.Request {
		r.Header.Set("If-Match", `"`+tag+`"`)
		return r
	}
	cases := []httpwiretest.Case{
		{Row: "tasks.create", Request: ada(http.MethodPost, "/api/tasks", map[string]any{"title": "e", "path": "/workspace/grelot"})},
		{Row: "tasks.list", Request: ada(http.MethodGet, "/api/tasks?limit=2", nil)},
		{Row: "overview.get", Request: ada(http.MethodGet, "/api/overview?path=/workspace/grelot", nil)},
		{Row: "tasks.get", Request: ada(http.MethodGet, taskURL(a.ID, ""), nil)},
		{Row: "tasks.update", Request: tagged(ada(http.MethodPost, taskURL(a.ID, "update"), map[string]any{"title": "a2"}), a.Tag)},
		{Row: "tasks.take", Request: ada(http.MethodPost, taskURL(a.ID, "take"), map[string]any{})},
		{Row: "tasks.give", Request: ada(http.MethodPost, taskURL(a.ID, "give"), map[string]any{"to": "bob"})},
		{Row: "tasks.release", Request: req(t, http.MethodPost, taskURL(a.ID, "release"), "key k2", "test:s-bob", nil)},
		{Row: "tasks.begin", Request: ada(http.MethodPost, taskURL(b.ID, "begin"), nil)},
		{Row: "tasks.link", Request: ada(http.MethodPost, taskURL(c.ID, "link"), map[string]any{"needs": b.ID})},
		{Row: "tasks.unlink", Request: ada(http.MethodPost, taskURL(c.ID, "unlink"), map[string]any{"needs": b.ID})},
		{Row: "tasks.wait", Request: ada(http.MethodPost, taskURL(c.ID, "wait"), nil)},
		{Row: "tasks.done", Request: ada(http.MethodPost, taskURL(b.ID, "done"), map[string]any{})},
		{Row: "tasks.drop", Request: ada(http.MethodPost, taskURL(c.ID, "drop"), map[string]any{})},
		{Row: "tasks.open", Request: ada(http.MethodPost, taskURL(d.ID, "open"), nil)},
		{Row: "tasks.take_next", Request: ada(http.MethodPost, "/api/tasks/take-next", map[string]any{"path": "/workspace/grelot"})},
		{Row: "projects.create", Request: ada(http.MethodPost, "/api/projects", map[string]any{"name": "q", "paths": []string{"/workspace/grelot/internal"}})},
		{Row: "projects.list", Request: ada(http.MethodGet, "/api/projects", nil)},
		{Row: "projects.update", Request: tagged(ada(http.MethodPost, projectUpdateURL(project.ID), map[string]any{"outcome": "shipped"}), project.Tag)},
	}
	httpwiretest.Contract(t, ps.api, cases)
}
