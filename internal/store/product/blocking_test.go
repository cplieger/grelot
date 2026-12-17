package product

import (
	"errors"
	"slices"
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func blockingOn(t *testing.T, tf *testFile, who ids.Identity) []store.Task {
	t.Helper()
	return listTasks(t, tf, store.TaskQuery{BlockingID: who, States: []rule.State{rule.Open, rule.Draft}})
}

func dependantIDs(ds []store.Dependant) []ids.Task {
	out := make([]ids.Task, len(ds))
	for i := range ds {
		out[i] = ds[i].ID
	}
	return out
}

func closeTask(t *testing.T, tf *testFile, id ids.Task, c rule.Call) {
	t.Helper()
	if _, err := tf.Tasks().Close(t.Context(), id, c, ""); err != nil {
		t.Fatalf("Close %d: %v", id, err)
	}
}

func column(t *testing.T, tf *testFile, id ids.Task) rule.Column {
	t.Helper()
	got := getTask(t, tf, id)
	return got.Rule().Column()
}

func TestTheUserBlockingView(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	t90 := openTask(t, tf, ada.ID, "/workspace/a", "decide the retry limit", true)
	if _, err := tf.Tasks().Give(t.Context(), t90.ID, ada.ID, userName); err != nil {
		t.Fatal(err)
	}
	t31 := openTask(t, tf, ada.ID, "/workspace/a", "t31", false)
	t32 := openTask(t, tf, ada.ID, "/workspace/b", "t32", false)
	t33 := openTask(t, tf, ada.ID, "/workspace/b", "t33", false)
	link(t, tf, t31.ID, t90.ID)
	link(t, tf, t32.ID, t90.ID)
	link(t, tf, t32.ID, t33.ID)
	view := blockingOn(t, tf, userID)
	if len(view) != 1 || view[0].ID != t90.ID {
		t.Fatalf("blocked on you lists %v, want T90 once", taskIDs(view))
	}
	ds := view[0].Dependants
	if !slices.Equal(dependantIDs(ds), []ids.Task{t31.ID, t32.ID}) || !ds[0].Unblocks || ds[1].Unblocks {
		t.Errorf("T90's dependants are %+v, want T31 unblocked and T32 not", ds)
	}
	if view[0].UnblocksCount != 1 || view[0].HoldsBack != 2 {
		t.Errorf("T90 reads unblocks %d, holds back %d; want 1 and 2", view[0].UnblocksCount, view[0].HoldsBack)
	}
	closeTask(t, tf, t90.ID, call(rule.ActionDone, userID))
	if got := column(t, tf, t31.ID); got != rule.ColumnAvailable {
		t.Errorf("T31 is in %s after T90's done, want available", got)
	}
	if got := column(t, tf, t32.ID); got != rule.ColumnWaiting {
		t.Errorf("T32 is in %s, want waiting on T33", got)
	}
	if got := statusesOf(statusPosts(t, tf, t31.ID)); slices.Index(got, rule.StatusReady) != len(got)-1 || countOf(got, rule.StatusReady) != 1 {
		t.Errorf("T31's status posts are %v, want one ready, last", got)
	}
	if got := blockingOn(t, tf, userID); len(got) != 0 {
		t.Errorf("the view after T90's done lists %v", taskIDs(got))
	}
}

func countOf(ss []rule.Status, s rule.Status) int {
	n := 0
	for _, v := range ss {
		if v == s {
			n++
		}
	}
	return n
}

func TestAnOwnersOwnBlockingList(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa")
	b := agent(t, tf, "bb")
	t1 := openTask(t, tf, a.ID, "/workspace/grelot", "t1", true)
	t2 := openTask(t, tf, a.ID, "/workspace/grelot", "t2", true)
	t3 := openTask(t, tf, a.ID, "/workspace/grelot", "t3", true)
	t4 := openTask(t, tf, a.ID, "/workspace/grelot", "t4", false)
	t5 := openTask(t, tf, b.ID, "/workspace/ui", "t5", true)
	t6 := draftTask(t, tf, b.ID, "/workspace/ui", "t6")
	t7 := openTask(t, tf, a.ID, "/workspace/grelot", "t7", false)
	t8 := openTask(t, tf, b.ID, "/workspace/grelot", "t8", false)
	link(t, tf, t4.ID, t1.ID)
	link(t, tf, t5.ID, t1.ID)
	link(t, tf, t6.ID, t5.ID)
	link(t, tf, t7.ID, t2.ID)
	link(t, tf, t7.ID, t8.ID)
	t9 := openTask(t, tf, b.ID, "/workspace/ui", "t9, dropped", false)
	link(t, tf, t9.ID, t3.ID)
	closeTask(t, tf, t9.ID, call(rule.ActionDrop, b.ID))
	list := blockingOn(t, tf, a.ID)
	if !slices.Equal(taskIDs(list), []ids.Task{t1.ID, t2.ID}) {
		t.Fatalf("the blocking list is %v, want T1 then T2 and not T3 %d, needed only by a dropped task", taskIDs(list), t3.ID)
	}
	if list[0].HoldsBack != 3 || list[0].UnblocksCount != 2 {
		t.Errorf("T1 reads holds back %d, unblocks %d; want 3 and 2", list[0].HoldsBack, list[0].UnblocksCount)
	}
	if d := list[0].Dependants; !slices.Equal(dependantIDs(d), []ids.Task{t4.ID, t5.ID}) || d[1].Owner != b.ID || d[0].Owner != 0 ||
		d[0].Column != rule.ColumnWaiting {
		t.Errorf("T1's dependants are %+v, want T4 unowned and waiting, T5 owned by bb", d)
	}
	if list[1].HoldsBack != 1 || list[1].UnblocksCount != 0 || len(list[1].Dependants) != 1 || list[1].Dependants[0].Unblocks {
		t.Errorf("T2 reads %+v, want holds back 1 and T7 without unblocks", list[1])
	}
	t.Run("by name and by an old name", func(t *testing.T) {
		got := listTasks(t, tf, store.TaskQuery{Blocking: "aa"})
		if !slices.Equal(taskIDs(got), []ids.Task{t1.ID, t2.ID}) {
			t.Errorf("blocking=aa lists %v", taskIDs(got))
		}
		if err := renameTo(t, tf, a.ID, "anew"); err != nil {
			t.Fatal(err)
		}
		_, err := tf.Tasks().Tasks(t.Context(), &store.TaskQuery{Blocking: "aa", Window: store.Window{Limit: 10}})
		if _, ok := errors.AsType[*store.UnknownNameError](err); !ok {
			t.Errorf("blocking=<old name> answered %v, want an unknown name", err)
		}
		if got := listTasks(t, tf, store.TaskQuery{Blocking: "anew"}); len(got) != 2 {
			t.Errorf("blocking=<current name> lists %v", taskIDs(got))
		}
	})
	t.Run("pages keep the order", func(t *testing.T) {
		q := store.TaskQuery{BlockingID: a.ID, Window: store.Window{Limit: 1}}
		first, err := tf.Tasks().Tasks(t.Context(), &q)
		if err != nil || !slices.Equal(taskIDs(first.Rows), []ids.Task{t1.ID}) || first.Next == nil {
			t.Fatalf("the first page is %v, %v", taskIDs(first.Rows), err)
		}
		q.Window.After = first.Next
		second, err := tf.Tasks().Tasks(t.Context(), &q)
		if err != nil || !slices.Equal(taskIDs(second.Rows), []ids.Task{t2.ID}) || second.Next != nil {
			t.Errorf("the second page is %v, %v", taskIDs(second.Rows), err)
		}
	})
	if got := listTasks(t, tf, store.TaskQuery{}); got[0].Dependants != nil || got[0].HoldsBack != 0 {
		t.Errorf("a plain list carries blocking fields: %+v", got[0])
	}
	closeTask(t, tf, t1.ID, call(rule.ActionDone, a.ID))
	if got := readyOrder(t, tf); !slices.Contains(got, t4.ID) {
		t.Errorf("after T1's done the ready order %v lacks T4", got)
	}
	if got := column(t, tf, t5.ID); got != rule.ColumnQueued {
		t.Errorf("T5 is in %s, want bb's queued", got)
	}
	if got := blockingOn(t, tf, a.ID); !slices.Equal(taskIDs(got), []ids.Task{t2.ID}) {
		t.Errorf("after T1's done the list is %v, want T2 alone", taskIDs(got))
	}
}
