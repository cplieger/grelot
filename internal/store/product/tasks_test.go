package product

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// openTask is by's open task at p, owned by by when own.
func openTask(t *testing.T, tf *testFile, by ids.Identity, p ids.WorkPath, title string, own bool) store.Task {
	t.Helper()
	got, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: p, Title: title, Body: "body of " + title, State: rule.Open, By: by, Own: own})
	if err != nil {
		t.Fatalf("CreateTask %q: %v", title, err)
	}
	return got
}

func draftTask(t *testing.T, tf *testFile, by ids.Identity, p ids.WorkPath, title string) store.Task {
	t.Helper()
	got, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: p, Title: title, State: rule.Draft, By: by})
	if err != nil {
		t.Fatalf("CreateTask draft %q: %v", title, err)
	}
	return got
}

func call(a rule.Action, by ids.Identity) rule.Call { return rule.Call{Action: a, Caller: int64(by)} }

func mustAct(t *testing.T, tf *testFile, id ids.Task, c rule.Call, start bool) store.Task {
	t.Helper()
	got, err := tf.Tasks().Act(t.Context(), id, c, start)
	if err != nil {
		t.Fatalf("Act %s on %d: %v", c.Action, id, err)
	}
	return got
}

func getTask(t *testing.T, tf *testFile, id ids.Task) store.Task {
	t.Helper()
	got, err := tf.Tasks().Task(t.Context(), id)
	if err != nil {
		t.Fatalf("Task %d: %v", id, err)
	}
	return got
}

func link(t *testing.T, tf *testFile, id, needs ids.Task) store.Task {
	t.Helper()
	got, err := tf.Tasks().Link(t.Context(), id, needs)
	if err != nil {
		t.Fatalf("Link %d needs %d: %v", id, needs, err)
	}
	return got
}

// statusPosts is the task's status posts, oldest first.
func statusPosts(t *testing.T, tf *testFile, id ids.Task) []store.Message {
	t.Helper()
	page := history(t, tf, &store.HistoryQuery{About: store.About{Kind: rule.AboutTask, ID: int64(id)}, Reader: userID, Window: store.Window{Limit: 100}})
	var out []store.Message
	for _, m := range slices.Backward(page.Rows) {
		if m.Status != "" {
			out = append(out, m)
		}
	}
	return out
}

func statusesOf(ms []store.Message) []rule.Status {
	out := make([]rule.Status, len(ms))
	for i := range ms {
		out[i] = ms[i].Status
	}
	return out
}

// lastStatus is the task's newest status post, failing unless it is want.
func lastStatus(t *testing.T, tf *testFile, id ids.Task, want rule.Status) store.Message {
	t.Helper()
	ms := statusPosts(t, tf, id)
	if len(ms) == 0 || ms[len(ms)-1].Status != want {
		t.Fatalf("task %d's status posts are %v, want the last %s", id, statusesOf(ms), want)
	}
	return ms[len(ms)-1]
}

func refusal(t *testing.T, err error, want rule.Code) *rule.RefusalError {
	t.Helper()
	r, ok := errors.AsType[*rule.RefusalError](err)
	if !ok || r.Code != want {
		t.Fatalf("answered %v, want refusal %s", err, want)
	}
	return r
}

func taskIDs(ts []store.Task) []ids.Task {
	out := make([]ids.Task, len(ts))
	for i := range ts {
		out[i] = ts[i].ID
	}
	return out
}

func listTasks(t *testing.T, tf *testFile, q store.TaskQuery) []store.Task {
	t.Helper()
	q.Window.Limit = 100
	p, err := tf.Tasks().Tasks(t.Context(), &q)
	if err != nil {
		t.Fatalf("Tasks %+v: %v", q, err)
	}
	if p.Next != nil {
		t.Errorf("the last page answered a next position")
	}
	return p.Rows
}

// readyOrder is the ready tasks in the order take-next offers them.
func readyOrder(t *testing.T, tf *testFile) []ids.Task {
	t.Helper()
	var out []ids.Task
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		return readyByAge.Scan(r, bolttable.Range{}, func(hit bolttable.IndexHit[int64]) (bool, error) {
			out = append(out, ids.Task(hit.RowKey))
			return true, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func taskRowOf(t *testing.T, tf *testFile, id ids.Task) taskRow {
	t.Helper()
	var row taskRow
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		row, _, err = tasks.Get(r, int64(id))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func messageRef(m *store.Message) ids.MessageRef {
	return ids.MessageRef{Kind: ids.MessagePost, ID: m.ID}
}

func TestAnUnownedBugOpenedFromAnotherRepoAndTaken(t *testing.T) {
	tf := newFile(t, nil)
	reporter := agent(t, tf, "reporter", "/workspace/app")
	lib := agent(t, tf, "lib", "/workspace/lib")
	bug := openTask(t, tf, reporter.ID, "/workspace/lib", "retry loops forever", false)
	if bug.Owner != 0 || bug.Opened == nil || !bug.NeedsDone || bug.ReadySince.IsZero() || bug.Rule().Column() != rule.ColumnAvailable {
		t.Fatalf("the new task reads %+v, want unowned, available, with its opening post", bug)
	}
	t.Run("the opening post wakes the home path", func(t *testing.T) {
		got := woken(t, tf, *bug.Opened)
		if !got[lib.ID] || got[reporter.ID] {
			t.Errorf("the opening post reached %v, want lib woken and not its actor", got)
		}
		row := postRowOf(t, tf, bug.Opened.ID)
		if row.Status != rule.StatusOpened || !slices.Equal(row.Opens, []int64{int64(bug.ID)}) || row.Actor != int64(reporter.ID) {
			t.Errorf("the opening post is %+v", row)
		}
	})
	t.Run("the creator follows it", func(t *testing.T) {
		if _, ok := subscriptionsOfWho(t, tf, reporter.ID)[subKey{Target: taskTarget(int64(bug.ID)), Who: int64(reporter.ID), Reason: rule.ReasonFollow}]; !ok {
			t.Error("the creator holds no follow of the task")
		}
	})
	t.Run("taken", func(t *testing.T) {
		got := mustAct(t, tf, bug.ID, call(rule.ActionTake, lib.ID), false)
		if got.Owner != lib.ID || !got.ReadySince.IsZero() || got.Rule().Column() != rule.ColumnQueued || got.Tag == bug.Tag {
			t.Errorf("after the take the task reads %+v", got)
		}
		taken := lastStatus(t, tf, bug.ID, rule.StatusTaken)
		if taken.Actor != lib.ID || taken.Task != bug.ID || taken.Target.Path != "/workspace/lib" {
			t.Errorf("the taken post is %+v", taken)
		}
		if _, ok := subscriptionsOfWho(t, tf, lib.ID)[subKey{Target: taskTarget(int64(bug.ID)), Who: int64(lib.ID), Reason: rule.ReasonOwner}]; !ok {
			t.Error("the owner holds no owner subscription")
		}
		if !woken(t, tf, messageRef(&taken))[reporter.ID] {
			t.Error("the taken post did not wake the creator, a follower")
		}
	})
}

func TestTwoTasksWaitingOnOneDeployTask(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada", "/workspace/lib")
	cli := agent(t, tf, "cli")
	web := agent(t, tf, "web")
	follow(t, tf, pathFollow(cli.ID, "/workspace/cli", rule.LevelTasks))
	follow(t, tf, pathFollow(web.ID, "/workspace/web", rule.LevelTasks))
	deploy := openTask(t, tf, ada.ID, "/workspace/lib", "deploy lib", true)
	a := openTask(t, tf, ada.ID, "/workspace/cli", "use the new lib", false)
	b := openTask(t, tf, ada.ID, "/workspace/web", "use it on the web", false)
	for _, id := range []ids.Task{a.ID, b.ID} {
		if got := link(t, tf, id, deploy.ID); got.NeedsDone || got.Rule().Column() != rule.ColumnWaiting || !got.ReadySince.IsZero() {
			t.Errorf("task %d after its link reads %+v, want waiting", id, got)
		}
	}
	if got := getTask(t, tf, deploy.ID); !slices.Equal(got.NeededBy, []ids.Task{a.ID, b.ID}) {
		t.Errorf("deploy is needed by %v, want %v", got.NeededBy, []ids.Task{a.ID, b.ID})
	}
	if _, err := tf.Tasks().Close(t.Context(), deploy.ID, call(rule.ActionDone, ada.ID), "shipped"); err != nil {
		t.Fatal(err)
	}
	if got := readyOrder(t, tf); !slices.Equal(got, []ids.Task{a.ID, b.ID}) {
		t.Errorf("the ready order is %v, want %v", got, []ids.Task{a.ID, b.ID})
	}
	for _, c := range []struct {
		task ids.Task
		who  ids.Identity
	}{{a.ID, cli.ID}, {b.ID, web.ID}} {
		ready := lastStatus(t, tf, c.task, rule.StatusReady)
		if !woken(t, tf, messageRef(&ready))[c.who] {
			t.Errorf("task %d's ready post did not wake its project's follower %d", c.task, c.who)
		}
	}
	done := getTask(t, tf, deploy.ID)
	if done.Note != "shipped" || done.Closed.IsZero() || done.Owner != ada.ID {
		t.Errorf("the deploy reads %+v", done)
	}
}

func TestTwoAgentsTakingAtOnce(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	task := openTask(t, tf, ada.ID, "/workspace/lib", "contested", false)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, who := range []ids.Identity{ada.ID, bob.ID} {
		wg.Go(func() { _, errs[i] = tf.Tasks().Act(t.Context(), task.ID, call(rule.ActionTake, who), true) })
	}
	wg.Wait()
	winner := getTask(t, tf, task.ID).Owner
	if winner == 0 || (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("the takes answered %v, owner %d; want one winner", errs, winner)
	}
	for _, err := range errs {
		if err != nil && refusal(t, err, rule.CodeTaken).Owner != int64(winner) {
			t.Errorf("the losing take names %v, want the winner %d", err, winner)
		}
	}
	if got := me(t, tf, winner).Current; got != task.ID {
		t.Errorf("the winner's current task is %d, want %d", got, task.ID)
	}
	loser := ada.ID
	if winner == ada.ID {
		loser = bob.ID
	}
	if got := me(t, tf, loser).Current; got != 0 {
		t.Errorf("the loser's current task is %d, want none", got)
	}
}

func TestADroppedDependency(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	need := openTask(t, tf, ada.ID, "/workspace/lib", "the need", false)
	dep := openTask(t, tf, bob.ID, "/workspace/app", "the dependant", true)
	link(t, tf, dep.ID, need.ID)
	if _, err := tf.Tasks().Close(t.Context(), need.ID, call(rule.ActionDrop, ada.ID), "not needed"); err != nil {
		t.Fatal(err)
	}
	if got := getTask(t, tf, dep.ID); got.NeedsDone || got.Rule().Column() != rule.ColumnWaiting {
		t.Errorf("the dependant of a dropped need reads %+v, want waiting", got)
	}
	dropped := lastStatus(t, tf, need.ID, rule.StatusDropped)
	if !woken(t, tf, messageRef(&dropped))[bob.ID] {
		t.Error("the drop post did not wake the dependant's owner")
	}
	if !taskRowOf(t, tf, need.ID).Exempt {
		t.Error("the dropped need lost its exemption while an open task needs it")
	}
	t.Run("unlinking a dropped task", func(t *testing.T) {
		mustAct(t, tf, dep.ID, call(rule.ActionRelease, bob.ID), false)
		got, err := tf.Tasks().Unlink(t.Context(), dep.ID, need.ID)
		if err != nil || !got.NeedsDone || got.Rule().Column() != rule.ColumnAvailable || got.ReadySince.IsZero() {
			t.Fatalf("after the unlink the dependant reads %+v, %v; want available", got, err)
		}
		lastStatus(t, tf, dep.ID, rule.StatusReady)
		if taskRowOf(t, tf, need.ID).Exempt {
			t.Error("the dropped need kept its exemption with nothing needing it")
		}
	})
}

func TestACycleIsRefused(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	a := openTask(t, tf, ada.ID, "/workspace/a", "a", false)
	b := openTask(t, tf, ada.ID, "/workspace/b", "b", false)
	c := openTask(t, tf, ada.ID, "/workspace/c", "c", false)
	link(t, tf, a.ID, b.ID)
	link(t, tf, b.ID, c.ID)
	before := getTask(t, tf, c.ID)
	for _, l := range [][2]ids.Task{{c.ID, a.ID}, {a.ID, a.ID}} {
		_, err := tf.Tasks().Link(t.Context(), l[0], l[1])
		refusal(t, err, rule.CodeCycle)
	}
	if got := getTask(t, tf, c.ID); got.Tag != before.Tag || len(got.Needs) != 0 {
		t.Errorf("a refused link changed the task: %+v", got)
	}
	if _, err := tf.Tasks().Link(t.Context(), a.ID, 999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a link to a missing task answered %v, want ErrNotFound", err)
	}
	if got := link(t, tf, a.ID, b.ID); got.Tag != getTask(t, tf, a.ID).Tag || len(got.Needs) != 1 {
		t.Errorf("a repeated link changed the task: %+v", got)
	}
}

func TestADraftNeverHasAnOwner(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	_, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/workspace/a", Title: "x", State: rule.Draft, By: ada.ID, Own: true})
	refusal(t, err, rule.CodeDraft)
	if got := listTasks(t, tf, store.TaskQuery{}); len(got) != 0 {
		t.Fatalf("a refused create wrote %v", taskIDs(got))
	}
	d := draftTask(t, tf, ada.ID, "/workspace/a", "an idea")
	for _, c := range []rule.Call{
		call(rule.ActionTake, bob.ID), call(rule.ActionStart, ada.ID), call(rule.ActionRelease, ada.ID), call(rule.ActionDone, bob.ID),
		{Action: rule.ActionGive, Caller: int64(ada.ID), To: int64(bob.ID)},
	} {
		t.Run(string(c.Action), func(t *testing.T) {
			_, err := tf.Tasks().Act(t.Context(), d.ID, c, false)
			refusal(t, err, rule.CodeDraft)
		})
	}
	t.Run("take and start", func(t *testing.T) {
		_, err := tf.Tasks().Act(t.Context(), d.ID, call(rule.ActionTake, ada.ID), true)
		refusal(t, err, rule.CodeDraft)
	})
	t.Run("give", func(t *testing.T) {
		_, err := tf.Tasks().Give(t.Context(), d.ID, ada.ID, "bob")
		refusal(t, err, rule.CodeDraft)
	})
	t.Run("update", func(t *testing.T) {
		_, err := tf.Tasks().UpdateTask(t.Context(), d.ID, d.Tag, &store.TaskUpdate{By: ada.ID, Owner: new(ids.Name("bob"))})
		refusal(t, err, rule.CodeDraft)
	})
	if got := getTask(t, tf, d.ID); got.Owner != 0 || got.Tag != d.Tag || slices.Contains(readyOrder(t, tf), d.ID) {
		t.Errorf("after the refusals the draft reads %+v", got)
	}
	if got := statusesOf(statusPosts(t, tf, d.ID)); !slices.Equal(got, []rule.Status{rule.StatusDrafted}) {
		t.Errorf("the draft's status posts are %v, want drafted alone", got)
	}
}

func TestADraftIsNeverTakenByNext(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	d := draftTask(t, tf, ada.ID, "/workspace/a", "an idea")
	ready := openTask(t, tf, ada.ID, "/workspace/a", "real work", false)
	if got := readyOrder(t, tf); !slices.Equal(got, []ids.Task{ready.ID}) {
		t.Errorf("the ready order is %v, want only %d, never the draft %d", got, ready.ID, d.ID)
	}
}

func TestPromotionKeepsTheRecord(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	need := openTask(t, tf, ada.ID, "/workspace/a", "need", false)
	revisit := testStart.Add(48 * time.Hour)
	d, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/workspace/a", Title: "idea", Body: "the quote", State: rule.Draft, By: ada.ID, Revisit: revisit})
	if err != nil {
		t.Fatal(err)
	}
	link(t, tf, d.ID, need.ID)
	if _, err := tf.Tasks().UpdateTask(t.Context(), d.ID, getTask(t, tf, d.ID).Tag, &store.TaskUpdate{By: ada.ID, Refs: &[]string{"design.md"}}); err != nil {
		t.Fatal(err)
	}
	tf.clock.advance(10 * time.Minute)
	got := mustAct(t, tf, d.ID, call(rule.ActionOpenOwn, ada.ID), false)
	if got.ID != d.ID || got.Body != "the quote" || !slices.Equal(got.Needs, []ids.Task{need.ID}) || !slices.Equal(got.Refs, []string{"design.md"}) ||
		!got.Created.Equal(d.Created) || got.Owner != ada.ID || got.State != rule.Open || !got.Revisit.IsZero() {
		t.Errorf("the promoted task reads %+v", got)
	}
	opening, ok := lastOpening(t, tf, d.ID)
	if !ok || opening.Status != rule.StatusPromoted {
		t.Errorf("the promotion wrote %+v, want a promoted opening post", opening)
	}
	follows := 0
	for k := range subscriptionsOfWho(t, tf, ada.ID) {
		if k.Target == taskTarget(int64(d.ID)) && k.Reason == rule.ReasonFollow {
			follows++
		}
	}
	if follows != 1 {
		t.Errorf("after the promotion the creator holds %d follows of the task, want 1", follows)
	}
	again, err := tf.Tasks().Act(t.Context(), d.ID, call(rule.ActionOpen, ada.ID), false)
	if err != nil || again.Tag != got.Tag {
		t.Errorf("a second bare promotion answered %+v, %v; want the task unchanged", again, err)
	}
	_, err = tf.Tasks().Act(t.Context(), d.ID, call(rule.ActionOpenOwn, ada.ID), false)
	refusal(t, err, rule.CodeAlreadyOpen)
}

// lastOpening is the opening post of the task id, from its about read.
func lastOpening(t *testing.T, tf *testFile, id ids.Task) (store.Message, bool) {
	t.Helper()
	got, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: store.About{Kind: rule.AboutTask, ID: int64(id)}, Reader: userID, Window: store.Window{Limit: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Root == nil || got.Root.Task != id {
		t.Fatalf("the about read of task %d answered root %+v", id, got.Root)
	}
	if got.Root.Opened == nil {
		return store.Message{}, false
	}
	return *got.Root.Opened, true
}

func TestTheQuoteOutlivesTheThread(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	d := draftTask(t, tf, ada.ID, "/workspace/a", "keep this")
	post(t, tf, on(ada.ID, store.About{Kind: rule.AboutTask, ID: int64(d.ID)}, rule.WakeNone))
	thread := statusPosts(t, tf, d.ID)[0].Thread
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: thread, By: userID}); err != nil {
		t.Fatal(err)
	}
	if got := getTask(t, tf, d.ID); got.Title != "keep this" || got.State != rule.Draft {
		t.Errorf("after its thread's delete the draft reads %+v", got)
	}
	mustAct(t, tf, d.ID, call(rule.ActionOpen, ada.ID), false)
	if opening, ok := lastOpening(t, tf, d.ID); !ok || opening.Thread == thread {
		t.Errorf("the promotion's opening post is %+v, want one in a new thread", opening)
	}
}

func TestRevisitDueReads(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	mk := func(title string, revisit time.Time) store.Task {
		got, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/workspace/a", Title: title, State: rule.Draft, By: ada.ID, Revisit: revisit})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	past := mk("past", testStart.Add(-time.Hour))
	later := mk("later", testStart.Add(time.Hour))
	mk("none", time.Time{})
	if got := taskIDs(listTasks(t, tf, store.TaskQuery{Due: true})); !slices.Equal(got, []ids.Task{past.ID}) {
		t.Errorf("due reads %v, want %v", got, []ids.Task{past.ID})
	}
	tf.clock.advance(2 * time.Hour)
	if got := taskIDs(listTasks(t, tf, store.TaskQuery{Due: true})); !slices.Equal(got, []ids.Task{past.ID, later.ID}) {
		t.Errorf("after the clock moves due reads %v", got)
	}
	if ms := statusPosts(t, tf, later.ID); len(ms) != 1 {
		t.Errorf("a draft coming due posted %v; the reminder is the sweep's", statusesOf(ms))
	}
	_, err := tf.Tasks().CreateTask(t.Context(), &store.TaskCreate{Path: "/workspace/a", Title: "x", State: rule.Open, By: ada.ID, Revisit: testStart})
	if !errors.Is(err, store.ErrNotDraft) {
		t.Errorf("an open task with a revisit answered %v, want ErrNotDraft", err)
	}
}

func TestAnEditKeepsWhatItDidNotSend(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	task := openTask(t, tf, ada.ID, "/workspace/a", "title", false)
	link(t, tf, task.ID, openTask(t, tf, ada.ID, "/workspace/a", "need", false).ID)
	task = getTask(t, tf, task.ID)
	got, err := tf.Tasks().UpdateTask(t.Context(), task.ID, task.Tag, &store.TaskUpdate{By: ada.ID, Title: new("new title"), SecretWarnedTitle: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "new title" || got.Body != task.Body || !slices.Equal(got.Needs, task.Needs) || !got.SecretWarnedTitle || got.Tag == task.Tag {
		t.Errorf("after a title edit the task reads %+v", got)
	}
	if _, err := tf.Tasks().UpdateTask(t.Context(), task.ID, task.Tag, &store.TaskUpdate{By: ada.ID, ClearBody: true}); !errors.Is(err, store.ErrStale) {
		t.Errorf("an edit with the old tag answered %v, want ErrStale", err)
	}
	cleared, err := tf.Tasks().UpdateTask(t.Context(), task.ID, got.Tag, &store.TaskUpdate{By: ada.ID, ClearBody: true})
	if err != nil || cleared.Body != "" || cleared.Title != "new title" {
		t.Errorf("after a body clear the task reads %+v, %v", cleared, err)
	}
	same, err := tf.Tasks().UpdateTask(t.Context(), task.ID, cleared.Tag, &store.TaskUpdate{By: ada.ID})
	if err != nil || same.Tag != cleared.Tag {
		t.Errorf("an empty edit answered %+v, %v; want the task unchanged", same, err)
	}
}

func TestABlockedCurrentTask(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	need := openTask(t, tf, ada.ID, "/workspace/a", "need", false)
	task := openTask(t, tf, ada.ID, "/workspace/a", "work", true)
	link(t, tf, task.ID, need.ID)
	got := mustAct(t, tf, task.ID, call(rule.ActionStart, ada.ID), false)
	if !got.Current || got.Rule().Column() != rule.ColumnWaiting || !got.Rule().CurrentMark() {
		t.Errorf("a started task with an unfinished need reads %+v, want waiting with the current mark", got)
	}
	if _, err := tf.Tasks().Close(t.Context(), need.ID, call(rule.ActionDone, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	if got := getTask(t, tf, task.ID); got.Rule().Column() != rule.ColumnInProgress {
		t.Errorf("after its need is done the current task is %s, want in progress", got.Rule().Column())
	}
}

func TestClaimOrderSurvivesPostsAndRebuilds(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	first := openTask(t, tf, ada.ID, "/workspace/a", "first", false)
	tf.clock.advance(time.Minute)
	second := openTask(t, tf, ada.ID, "/workspace/a", "second", false)
	tf.clock.advance(time.Minute)
	post(t, tf, on(ada.ID, store.About{Kind: rule.AboutTask, ID: int64(first.ID)}, rule.WakeNone))
	if _, err := tf.Tasks().UpdateTask(t.Context(), first.ID, getTask(t, tf, first.ID).Tag, &store.TaskUpdate{By: ada.ID, Title: new("edited")}); err != nil {
		t.Fatal(err)
	}
	if got := getTask(t, tf, first.ID); !got.ReadySince.Equal(first.ReadySince) {
		t.Errorf("an edit moved ready_since from %v to %v", first.ReadySince, got.ReadySince)
	}
	tf.reopen(t)
	if got := readyOrder(t, tf); !slices.Equal(got, []ids.Task{first.ID, second.ID}) {
		t.Errorf("after a restart the ready order is %v, want %v", got, []ids.Task{first.ID, second.ID})
	}
	if _, err := tf.Tasks().UpdateTask(t.Context(), first.ID, first.Tag, &store.TaskUpdate{By: ada.ID}); !errors.Is(err, store.ErrStale) {
		t.Errorf("a tag from an earlier open answered %v, want ErrStale", err)
	}
	mustAct(t, tf, first.ID, call(rule.ActionTake, ada.ID), false)
	tf.clock.advance(time.Minute)
	mustAct(t, tf, first.ID, call(rule.ActionRelease, ada.ID), false)
	if got := readyOrder(t, tf); !slices.Equal(got, []ids.Task{second.ID, first.ID}) {
		t.Errorf("a released task queues behind the ready ones: the order is %v", got)
	}
}

func TestOneCurrentTaskPerIdentity(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	a := openTask(t, tf, ada.ID, "/workspace/a", "a", true)
	b := openTask(t, tf, ada.ID, "/workspace/a", "b", true)
	startedA := mustAct(t, tf, a.ID, call(rule.ActionStart, ada.ID), false)
	mustAct(t, tf, b.ID, call(rule.ActionStart, ada.ID), false)
	if ga, gb := getTask(t, tf, a.ID), getTask(t, tf, b.ID); ga.Current || !gb.Current || ga.Rule().Column() != rule.ColumnQueued || ga.Tag == startedA.Tag {
		t.Errorf("after starting b, a reads %+v and b %+v; want a queued under a new tag", ga, gb)
	}
	if got := me(t, tf, ada.ID).Current; got != b.ID {
		t.Errorf("ada's current task is %d, want %d", got, b.ID)
	}
	for _, c := range []struct {
		name string
		do   func() error
	}{
		{"done", func() error {
			_, err := tf.Tasks().Close(t.Context(), b.ID, call(rule.ActionDone, ada.ID), "")
			return err
		}},
	} {
		if err := c.do(); err != nil {
			t.Fatal(err)
		}
		if got := me(t, tf, ada.ID).Current; got != 0 {
			t.Errorf("after %s the pointer is %d, want none", c.name, got)
		}
	}
	for _, c := range []struct {
		name string
		end  func(id ids.Task) error
	}{
		{"release", func(id ids.Task) error {
			_, err := tf.Tasks().Act(t.Context(), id, call(rule.ActionRelease, ada.ID), false)
			return err
		}},
		{"give", func(id ids.Task) error {
			agent(t, tf, "bob")
			_, err := tf.Tasks().Give(t.Context(), id, ada.ID, "bob")
			return err
		}},
		{"drop", func(id ids.Task) error {
			_, err := tf.Tasks().Close(t.Context(), id, call(rule.ActionDrop, ada.ID), "")
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			task := openTask(t, tf, ada.ID, "/workspace/a", c.name, true)
			mustAct(t, tf, task.ID, call(rule.ActionStart, ada.ID), false)
			if err := c.end(task.ID); err != nil {
				t.Fatal(err)
			}
			if got := me(t, tf, ada.ID).Current; got != 0 {
				t.Errorf("after %s the pointer is %d, want none", c.name, got)
			}
		})
	}
}

func TestCompetingStartsAndRetries(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	owned := openTask(t, tf, ada.ID, "/workspace/a", "ada's", true)
	free := openTask(t, tf, ada.ID, "/workspace/a", "nobody's", false)
	mine := openTask(t, tf, bob.ID, "/workspace/b", "bob's", true)
	mustAct(t, tf, mine.ID, call(rule.ActionStart, bob.ID), false)
	_, err := tf.Tasks().Act(t.Context(), owned.ID, call(rule.ActionStart, bob.ID), false)
	refusal(t, err, rule.CodeNotOwner)
	for _, who := range []ids.Identity{ada.ID, bob.ID} {
		_, err := tf.Tasks().Act(t.Context(), free.ID, call(rule.ActionStart, who), false)
		refusal(t, err, rule.CodeNotOwner)
	}
	if got := me(t, tf, bob.ID).Current; got != mine.ID {
		t.Errorf("a failed start moved bob's pointer to %d, want %d", got, mine.ID)
	}
	started := mustAct(t, tf, owned.ID, call(rule.ActionStart, ada.ID), false)
	again := mustAct(t, tf, owned.ID, call(rule.ActionStart, ada.ID), false)
	if again.Tag != started.Tag {
		t.Error("starting the current task again changed it")
	}
	if _, err := tf.Tasks().UpdateTask(t.Context(), owned.ID, again.Tag, &store.TaskUpdate{By: ada.ID, Title: new("edited while current")}); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range statusPosts(t, tf, owned.ID) {
		if m.Status == rule.StatusStarted {
			n++
		}
	}
	if n != 1 {
		t.Errorf("two starts wrote %d started posts, want 1", n)
	}
}

func TestIndexesWithAbsentFields(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	draftTask(t, tf, ada.ID, "/workspace/a", "no revisit")
	owned := openTask(t, tf, ada.ID, "/workspace/a", "owned", true)
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		for name, ix := range map[string]*bolttable.Index[int64, taskRow]{"ready_by_age": readyByAge, "drafts_by_revisit": draftsByRevisit, "needed_by": tasksNeededBy} {
			n := 0
			if err := ix.Scan(r, bolttable.Range{}, func(bolttable.IndexHit[int64]) (bool, error) { n++; return true, nil }); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("%s holds %d entries for tasks with no such field", name, n)
			}
		}
		_, found, err := byCurrentTask.Lookup(r, ordkey.AppendInt64(nil, int64(owned.ID)))
		if found {
			t.Error("by_current_task holds a task nobody started")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAClosedTaskKeepsItsClosedInstant(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", false)
	closed, err := tf.Tasks().Close(t.Context(), task.ID, call(rule.ActionDone, ada.ID), "")
	if err != nil {
		t.Fatal(err)
	}
	tf.clock.advance(10 * time.Minute)
	edited, err := tf.Tasks().UpdateTask(t.Context(), task.ID, closed.Tag, &store.TaskUpdate{By: ada.ID, Title: new("renamed")})
	if err != nil {
		t.Fatal(err)
	}
	post(t, tf, on(ada.ID, store.About{Kind: rule.AboutTask, ID: int64(task.ID)}, rule.WakeNone))
	if !edited.Closed.Equal(closed.Closed) || !edited.Updated.After(closed.Updated) {
		t.Errorf("closed moved from %v to %v, or updated stayed at %v", closed.Closed, edited.Closed, edited.Updated)
	}
}

func TestADraftKeepsADroppedNeedsExemption(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	need := openTask(t, tf, ada.ID, "/workspace/a", "need", false)
	d := draftTask(t, tf, ada.ID, "/workspace/a", "idea")
	link(t, tf, d.ID, need.ID)
	if _, err := tf.Tasks().Close(t.Context(), need.ID, call(rule.ActionDrop, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	if !taskRowOf(t, tf, need.ID).Exempt {
		t.Error("a dropped need of a draft has no exemption")
	}
	if _, err := tf.Tasks().Close(t.Context(), d.ID, call(rule.ActionDrop, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	if taskRowOf(t, tf, need.ID).Exempt {
		t.Error("the need kept its exemption after its dependant was dropped")
	}
}

func TestByeAndTasks(t *testing.T) {
	t.Run("refused while owning a task and holding a reservation", func(t *testing.T) {
		tf := newFile(t, nil)
		ada := agent(t, tf, "ada")
		task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
		r := mustReserve(t, tf, ada.ID, "/workspace/a/f.go")
		if err := tf.Agents().Retire(t.Context(), ada.ID); !errors.Is(err, store.ErrHoldsWork) {
			t.Fatalf("Retire answered %v, want ErrHoldsWork", err)
		}
		if got := getTask(t, tf, task.ID); got.Owner != ada.ID {
			t.Errorf("the refused bye freed the task: %+v", got)
		}
		if err := tf.Reservations().Release(t.Context(), r.ID, ada.ID); err != nil {
			t.Fatal(err)
		}
		if err := tf.Agents().Retire(t.Context(), ada.ID); !errors.Is(err, store.ErrHoldsWork) {
			t.Errorf("Retire with the task alone answered %v, want ErrHoldsWork", err)
		}
	})
	t.Run("after a give and a release", func(t *testing.T) {
		tf := newFile(t, nil)
		ada := agent(t, tf, "ada")
		agent(t, tf, "bob")
		given := openTask(t, tf, ada.ID, "/workspace/a", "given", true)
		released := openTask(t, tf, ada.ID, "/workspace/a", "released", true)
		if _, err := tf.Tasks().Give(t.Context(), given.ID, ada.ID, "bob"); err != nil {
			t.Fatal(err)
		}
		mustAct(t, tf, released.ID, call(rule.ActionRelease, ada.ID), false)
		if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
			t.Fatalf("Retire: %v", err)
		}
		got := getTask(t, tf, released.ID)
		named, err := tf.Identities().Names(t.Context(), []ids.Identity{got.LastOwner})
		if err != nil || got.LastOwner != ada.ID || named[ada.ID] != (store.Named{Name: "ada", Retired: store.FreedReleased}) {
			t.Errorf("the released task's last owner reads %d as %+v, %v; want ada, retired", got.LastOwner, named, err)
		}
	})
	t.Run("a take racing the bye", func(t *testing.T) {
		for _, takeFirst := range []bool{true, false} {
			tf := newFile(t, nil)
			ada := agent(t, tf, "ada")
			task := openTask(t, tf, ada.ID, "/workspace/a", "t", false)
			take := func() error {
				_, err := tf.Tasks().Act(t.Context(), task.ID, call(rule.ActionTake, ada.ID), false)
				return err
			}
			bye := func() error { return tf.Agents().Retire(t.Context(), ada.ID) }
			if takeFirst {
				if err := take(); err != nil {
					t.Fatal(err)
				}
				if err := bye(); !errors.Is(err, store.ErrHoldsWork) {
					t.Errorf("a bye after the take answered %v, want ErrHoldsWork", err)
				}
				continue
			}
			if err := bye(); err != nil {
				t.Fatal(err)
			}
			if err := take(); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a take after the bye answered %v, want ErrNotFound", err)
			}
			if got := getTask(t, tf, task.ID); got.Owner != 0 {
				t.Errorf("a retired identity took the task: %+v", got)
			}
		}
	})
}

func TestThePreviousOwnersPresence(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
	tf.clock.advance(time.Minute)
	got := mustAct(t, tf, task.ID, call(rule.ActionRelease, ada.ID), false)
	if got.LastOwner != ada.ID || got.UnownedReason != store.FreedReleased || !got.UnownedSince.Equal(tf.now()) {
		t.Fatalf("the released task reads %+v", got)
	}
	ms := statusPosts(t, tf, task.ID)
	if got := statusesOf(ms[len(ms)-2:]); !slices.Equal(got, []rule.Status{rule.StatusUnowned, rule.StatusReady}) {
		t.Fatalf("the release wrote %v, want unowned then ready", got)
	}
	if ms[len(ms)-2].Reason != store.FreedReleased {
		t.Errorf("the unowned post's reason is %q", ms[len(ms)-2].Reason)
	}
	if got := readyOrder(t, tf); !slices.Equal(got, []ids.Task{task.ID}) {
		t.Errorf("the ready order is %v", got)
	}
	for _, c := range []struct {
		name string
		do   func(id ids.Task) (store.Task, error)
	}{
		{"take", func(id ids.Task) (store.Task, error) {
			return tf.Tasks().Act(t.Context(), id, call(rule.ActionTake, bob.ID), false)
		}},
		{"done", func(id ids.Task) (store.Task, error) {
			return tf.Tasks().Close(t.Context(), id, call(rule.ActionDone, bob.ID), "")
		}},
		{"drop", func(id ids.Task) (store.Task, error) {
			return tf.Tasks().Close(t.Context(), id, call(rule.ActionDrop, bob.ID), "")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := task.ID
			if c.name != "take" {
				id = openTask(t, tf, ada.ID, "/workspace/a", c.name, true).ID
				mustAct(t, tf, id, call(rule.ActionRelease, ada.ID), false)
			}
			got, err := c.do(id)
			if err != nil || got.LastOwner != 0 || !got.UnownedSince.IsZero() || got.UnownedReason != "" {
				t.Errorf("after %s the task reads %+v, %v; want the three fields clear", c.name, got, err)
			}
		})
	}
}

func TestAReservationLinkedToATask(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
	link := func(id ids.Task) (store.Reserved, error) {
		return tf.Reservations().Reserve(t.Context(), &store.Reservation{Expires: tf.now().Add(time.Hour), Path: "/workspace/a/f.go", Reason: "t", Holder: ada.ID, Task: id})
	}
	if _, err := link(999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a reservation for a missing task answered %v, want ErrNotFound", err)
	}
	r, err := link(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reserve(t, tf, bob.ID, r.Reservation.Path)
	if held, ok := errors.AsType[*store.ReservationHeldError](err); !ok || held.Task != task.ID || held.Holder != "ada" {
		t.Errorf("a reservation over the task's answered %v, want the holder ada and task %d named", err, task.ID)
	}
	if _, err := tf.Tasks().Give(t.Context(), task.ID, ada.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	got := onPath(t, tf, r.Reservation.Path)
	if len(got.Held.Rows) != 0 || len(got.Released) != 1 || got.Released[0].Reason != store.FreedReleased || got.Released[0].Task != task.ID {
		t.Errorf("after the give the path reads %+v, want the linked reservation released", got)
	}
}

func TestAPostNeverFollowsItsTask(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	cat := agent(t, tf, "cat")
	t.Run("an open task owned by another", func(t *testing.T) {
		task := openTask(t, tf, ada.ID, "/workspace/a", "open", false)
		mustAct(t, tf, task.ID, call(rule.ActionTake, bob.ID), false)
		about := store.About{Kind: rule.AboutTask, ID: int64(task.ID)}
		first := post(t, tf, on(cat.ID, about, rule.WakeNone))
		if first.Following || first.FollowHint != nil {
			t.Errorf("a non-follower's comment answered following %v, hint %+v", first.Following, first.FollowHint)
		}
		if !woken(t, tf, first.Message.Ref())[ada.ID] {
			t.Error("the creator's follow did not reach it with a comment")
		}
		if err := tf.Messages().Unfollow(t.Context(), store.Follow{Target: taskTarget(int64(task.ID)), Who: ada.ID}); err != nil {
			t.Fatal(err)
		}
		quiet := post(t, tf, on(cat.ID, about, rule.WakeNone))
		if _, reached := woken(t, tf, quiet.Message.Ref())[ada.ID]; reached {
			t.Error("after unfollowing, a comment naming no one still reached the creator")
		}
		named := post(t, tf, on(cat.ID, about, rule.WakeNames, "ada"))
		if !woken(t, tf, named.Message.Ref())[ada.ID] {
			t.Error("a comment naming the creator did not wake it")
		}
	})
	t.Run("a draft", func(t *testing.T) {
		d := draftTask(t, tf, ada.ID, "/workspace/a", "draft")
		c := post(t, tf, on(cat.ID, store.About{Kind: rule.AboutTask, ID: int64(d.ID)}, rule.WakeNone))
		if !woken(t, tf, c.Message.Ref())[ada.ID] {
			t.Error("a draft's comment did not wake its creator, its author")
		}
		if !post(t, tf, on(ada.ID, store.About{Kind: rule.AboutTask, ID: int64(d.ID)}, rule.WakeNone)).Following {
			t.Error("the creator's own comment answered following false")
		}
	})
}

func TestTaskCommentsReachTheOwnerAndFollowers(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	cat := agent(t, tf, "cat", "/workspace/a")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", false)
	mustAct(t, tf, task.ID, call(rule.ActionTake, bob.ID), false)
	c := post(t, tf, on(cat.ID, store.About{Kind: rule.AboutTask, ID: int64(task.ID)}, rule.WakeNone))
	got := woken(t, tf, c.Message.Ref())
	if !got[bob.ID] || !got[ada.ID] {
		t.Errorf("a comment reached %v, want the owner bob and the follower ada woken", got)
	}
	if c.Message.About.Subject != "t" {
		t.Errorf("a task comment's about reads %+v, want the task's title", c.Message.About)
	}
}

func TestRestartKeepsTasks(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	need := openTask(t, tf, ada.ID, "/workspace/a", "need", false)
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
	link(t, tf, task.ID, need.ID)
	mustAct(t, tf, task.ID, call(rule.ActionStart, ada.ID), false)
	tf.reopen(t)
	got := getTask(t, tf, task.ID)
	if got.Owner != ada.ID || !got.Current || !slices.Equal(got.Needs, []ids.Task{need.ID}) || !slices.Equal(getTask(t, tf, need.ID).NeededBy, []ids.Task{task.ID}) {
		t.Errorf("after a restart the task reads %+v", got)
	}
}

func TestTaskCodecGolden(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bolttabletest.GoldenValues(t, taskCodec, "testdata/task.golden", map[string]taskRow{
		"open": {
			Created: at, Updated: at, ReadySince: at, Path: "/workspace/lib", Title: "retry", Body: "b", State: rule.Open,
			Refs: []string{"design.md"}, Needs: []int64{3}, Rev: 2, Creator: 2, NeedsDone: true, SecretWarnedBody: true,
		},
		"released": {
			Created: at, Updated: at, UnownedSince: at, UnownedReason: store.FreedReleased, Path: "/workspace/lib", Title: "t",
			State: rule.Open, Rev: 3, Creator: 2, LastOwner: 4, NeedsDone: true,
		},
		"closed": {Created: at, Updated: at, Closed: at, Path: "/workspace/lib", Title: "t", Note: "n", State: rule.Dropped, Rev: 4, Creator: 2, Owner: 3, Exempt: true},
		"draft":  {Created: at, Updated: at, Revisit: at, Path: "/workspace/lib", Title: "t", State: rule.Draft, Rev: 1, Creator: 2, Project: 5, NeedsDone: true},
	})
}

func TestWaitOnATask(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	task := openTask(t, tf, ada.ID, "/workspace/a", "t", true)
	before := getTask(t, tf, task.ID)
	for range 2 {
		if got, err := tf.Tasks().Wait(t.Context(), task.ID, bob.ID); err != nil || got.Tag != before.Tag {
			t.Fatalf("Wait answered %+v, %v; want the task unchanged", got, err)
		}
	}
	if _, err := tf.Tasks().Close(t.Context(), task.ID, call(rule.ActionDone, ada.ID), ""); err != nil {
		t.Fatal(err)
	}
	done := lastStatus(t, tf, task.ID, rule.StatusDone)
	if !woken(t, tf, messageRef(&done))[bob.ID] {
		t.Error("the done post did not wake the waiter")
	}
	_, err := tf.Tasks().Wait(t.Context(), task.ID, bob.ID)
	refusal(t, err, rule.CodeClosed)
}

func TestEndingADelegateFreesItsTasks(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	for _, c := range []struct {
		end    func(t *testing.T, tf *testFile, parent ids.Identity) error
		name   string
		reason store.FreedReason
	}{
		{name: "revoke", reason: store.FreedDelegateRevoked, end: func(t *testing.T, tf *testFile, parent ids.Identity) error {
			_, err := tf.Agents().Revoke(t.Context(), parent, "review")
			return err
		}},
		{name: "the parent's session end", reason: store.FreedSessionEnded, end: func(t *testing.T, tf *testFile, parent ids.Identity) error {
			return tf.Hooks().Lifecycle(t.Context(), parent, store.EventSessionEnd, "")
		}},
		{name: "the parent's transfer", reason: store.FreedParentTransferred, end: func(t *testing.T, tf *testFile, parent ids.Identity) error {
			cur := listed(t, tf, parent)
			_, err := tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: cur.Name, ID: parent, Generation: cur.Generation, OldKey: cur.KeyID, NewKey: "k2"})
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newFile(t, nil)
			ada := register(t, tf, "k1", "s-ada", "ada")
			sub := spawnDelegate(t, tf, &ada, "review")
			task := openTask(t, tf, sub.ID, "/workspace/a", "t", true)
			mustAct(t, tf, task.ID, call(rule.ActionStart, sub.ID), false)
			if err := c.end(t, tf, ada.ID); err != nil {
				t.Fatal(err)
			}
			got := getTask(t, tf, task.ID)
			if got.Owner != 0 || got.Current || got.LastOwner != sub.ID || got.UnownedReason != c.reason || got.Rule().Column() != rule.ColumnAvailable {
				t.Errorf("after the delegate's end the task reads %+v, want available, last owned by the delegate for %s", got, c.reason)
			}
			ms := statusPosts(t, tf, task.ID)
			if got := statusesOf(ms[len(ms)-2:]); !slices.Equal(got, []rule.Status{rule.StatusUnowned, rule.StatusReady}) || ms[len(ms)-2].Reason != c.reason {
				t.Errorf("the end wrote %v, want unowned for %s then ready", got, c.reason)
			}
		})
	}
}
