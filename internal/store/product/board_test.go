package product

import (
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// claimed is the project's tasks that are owned and open, by column.
func claimed(t *testing.T, tf *testFile, p ids.Project) map[ids.Task]rule.Column {
	t.Helper()
	out := map[ids.Task]rule.Column{}
	for _, task := range listTasks(t, tf, store.TaskQuery{Project: p, States: []rule.State{rule.Open}}) {
		if task.Owner != 0 {
			out[task.ID] = task.Rule().Column()
		}
	}
	return out
}

func TestTheBoard(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	p := newProject(t, tf, "p", "/a")
	first := openTask(t, tf, ada.ID, "/a", "first", false)
	second := openTask(t, tf, ada.ID, "/a", "second", false)
	need := openTask(t, tf, ada.ID, "/a", "need", false)
	if got := column(t, tf, first.ID); got != rule.ColumnAvailable {
		t.Fatalf("a new unowned task is in %s", got)
	}
	t.Run("a take queues it", func(t *testing.T) {
		if got := mustAct(t, tf, first.ID, call(rule.ActionTake, ada.ID), false); got.Rule().Column() != rule.ColumnQueued {
			t.Errorf("after the take it is in %s", got.Rule().Column())
		}
	})
	t.Run("a take with start puts it in progress in one commit", func(t *testing.T) {
		got := mustAct(t, tf, second.ID, call(rule.ActionTake, ada.ID), true)
		if got.Rule().Column() != rule.ColumnInProgress || !got.Current {
			t.Errorf("after take --start it reads %s, current %v", got.Rule().Column(), got.Current)
		}
	})
	t.Run("moving the pointer returns the old card by its needs", func(t *testing.T) {
		link(t, tf, second.ID, need.ID)
		mustAct(t, tf, first.ID, call(rule.ActionStart, ada.ID), false)
		if got := getTask(t, tf, second.ID); got.Rule().Column() != rule.ColumnWaiting || got.Current {
			t.Errorf("the old card with an unfinished need reads %s, current %v", got.Rule().Column(), got.Current)
		}
		mustAct(t, tf, second.ID, call(rule.ActionStart, ada.ID), false)
		if got := column(t, tf, first.ID); got != rule.ColumnQueued {
			t.Errorf("the old card with no need is in %s, want queued", got)
		}
	})
	t.Run("an owned current task with an unfinished need waits once", func(t *testing.T) {
		got := getTask(t, tf, second.ID)
		if got.Rule().Column() != rule.ColumnWaiting || !got.Current || got.Owner != ada.ID {
			t.Errorf("it reads %s, current %v, owner %d", got.Rule().Column(), got.Current, got.Owner)
		}
		if pr := projectByID(t, tf, p.ID); pr.Remaining != 3 || pr.Ready != 1 {
			t.Errorf("the project counts %d remaining, %d ready; want each open task once and the unowned need ready", pr.Remaining, pr.Ready)
		}
	})
	t.Run("linking an unfinished need to the task in progress", func(t *testing.T) {
		closeTask(t, tf, need.ID, call(rule.ActionDone, ada.ID))
		if got := column(t, tf, second.ID); got != rule.ColumnInProgress {
			t.Fatalf("with its need done it is in %s", got)
		}
		later := openTask(t, tf, ada.ID, "/a", "later", false)
		link(t, tf, second.ID, later.ID)
		if got := getTask(t, tf, second.ID); got.Rule().Column() != rule.ColumnWaiting || !got.Current {
			t.Errorf("after the link it reads %s, current %v", got.Rule().Column(), got.Current)
		}
		closeTask(t, tf, later.ID, call(rule.ActionDone, ada.ID))
		if got := column(t, tf, second.ID); got != rule.ColumnInProgress {
			t.Errorf("with the new need done it is in %s", got)
		}
	})
	t.Run("claimed is the owned open tasks", func(t *testing.T) {
		mustAct(t, tf, first.ID, call(rule.ActionRelease, ada.ID), false)
		third := openTask(t, tf, ada.ID, "/a", "third", true)
		blocker := openTask(t, tf, ada.ID, "/a", "blocker", false)
		link(t, tf, third.ID, blocker.ID)
		want := map[ids.Task]rule.Column{second.ID: rule.ColumnInProgress, third.ID: rule.ColumnWaiting}
		got := claimed(t, tf, p.ID)
		if len(got) != len(want) || got[second.ID] != want[second.ID] || got[third.ID] != want[third.ID] {
			t.Errorf("claimed is %v, want %v", got, want)
		}
	})
}
