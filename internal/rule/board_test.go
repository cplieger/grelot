package rule

import "testing"

func TestTask_Column(t *testing.T) {
	for _, tc := range []struct {
		name string
		task Task
		want Column
		mark bool
	}{
		{name: "draft", task: Task{State: Draft, NeedsDone: true}, want: ColumnDrafts},
		{name: "draft with a need not done", task: Task{State: Draft}, want: ColumnDrafts},
		{name: "done", task: Task{State: Done, Owner: w1, NeedsDone: true}, want: ColumnClosed},
		{name: "dropped with a need not done", task: Task{State: Dropped}, want: ColumnClosed},
		{name: "unowned with a need not done", task: Task{State: Open}, want: ColumnWaiting},
		{name: "owned with a need not done", task: Task{State: Open, Owner: w1}, want: ColumnWaiting},
		{name: "current with a need not done", task: Task{State: Open, Owner: w1, Current: true}, want: ColumnWaiting, mark: true},
		{name: "current every need done", task: Task{State: Open, Owner: w1, Current: true, NeedsDone: true}, want: ColumnInProgress},
		{name: "owned not current every need done", task: Task{State: Open, Owner: w1, NeedsDone: true}, want: ColumnQueued},
		{name: "unowned every need done", task: Task{State: Open, NeedsDone: true}, want: ColumnAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.task.Column(); got != tc.want {
				t.Errorf("Column() = %q; want %q", got, tc.want)
			}
			if got := tc.task.CurrentMark(); got != tc.mark {
				t.Errorf("CurrentMark() = %v; want %v", got, tc.mark)
			}
		})
	}
}

func TestTask_RemainingAndClaimed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		task      Task
		remaining bool
		claimed   bool
	}{
		{name: "draft", task: Task{State: Draft, NeedsDone: true}},
		{name: "done", task: Task{State: Done, Owner: w1, NeedsDone: true}},
		{name: "dropped", task: Task{State: Dropped, Owner: w1}},
		{name: "available", task: Task{State: Open, NeedsDone: true}, remaining: true},
		{name: "unowned waiting", task: Task{State: Open}, remaining: true},
		{name: "owned waiting", task: Task{State: Open, Owner: w1}, remaining: true, claimed: true},
		{name: "current waiting", task: Task{State: Open, Owner: w1, Current: true}, remaining: true, claimed: true},
		{name: "queued", task: Task{State: Open, Owner: w1, NeedsDone: true}, remaining: true, claimed: true},
		{name: "in progress", task: Task{State: Open, Owner: w1, Current: true, NeedsDone: true}, remaining: true, claimed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.task.Remaining(); got != tc.remaining {
				t.Errorf("Remaining() = %v; want %v", got, tc.remaining)
			}
			if got := tc.task.Claimed(); got != tc.claimed {
				t.Errorf("Claimed() = %v; want %v", got, tc.claimed)
			}
		})
	}
}

func TestColumns(t *testing.T) {
	want := []Column{
		ColumnDrafts, ColumnClosed, ColumnWaiting,
		ColumnInProgress, ColumnQueued, ColumnAvailable,
	}
	got := Columns()
	if len(got) != len(want) {
		t.Fatalf("Columns() = %q; want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Columns()[%d] = %q; want %q", i, got[i], want[i])
		}
	}
	got[0] = ColumnAvailable
	if Columns()[0] != ColumnDrafts {
		t.Error("Columns shares its slice with callers")
	}
}

// TestBoard_moves is the rule half of design section 10 "The board".
func TestBoard_moves(t *testing.T) {
	apply := func(t *testing.T, task Task, c Call) Task {
		t.Helper()
		next, _, err := Apply(task, c)
		if err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		return next
	}
	available := Task{State: Open, NeedsDone: true}

	t.Run("taking an available card queues it", func(t *testing.T) {
		got := apply(t, available, Call{Action: ActionTake, Caller: w1})
		if got.Column() != ColumnQueued {
			t.Errorf("column = %q; want queued", got.Column())
		}
	})
	t.Run("take with start goes straight to in progress", func(t *testing.T) {
		got := apply(t, apply(t, available, Call{Action: ActionTake, Caller: w1}), Call{Action: ActionStart, Caller: w1})
		if got.Column() != ColumnInProgress {
			t.Errorf("column = %q; want in_progress", got.Column())
		}
	})
	t.Run("moving the pointer away returns the card by its needs", func(t *testing.T) {
		ready := Task{State: Open, Owner: w1, NeedsDone: true}
		waiting := Task{State: Open, Owner: w1}
		if got := ready.Column(); got != ColumnQueued {
			t.Errorf("every need done: column = %q; want queued", got)
		}
		if got := waiting.Column(); got != ColumnWaiting || waiting.CurrentMark() {
			t.Errorf("a need not done: column = %q, mark = %v; want waiting, no mark", got, waiting.CurrentMark())
		}
	})
	t.Run("a new unfinished need moves in progress to waiting and back", func(t *testing.T) {
		inProgress := Task{State: Open, Owner: w1, Current: true, NeedsDone: true}
		linked := inProgress
		linked.NeedsDone = false
		if linked.Column() != ColumnWaiting || !linked.CurrentMark() || linked.Owner != w1 {
			t.Errorf("after the link: %q, mark %v, owner %d; want waiting, mark, w1", linked.Column(), linked.CurrentMark(), linked.Owner)
		}
		if !linked.Remaining() || !linked.Claimed() {
			t.Error("a current waiting task is not remaining and claimed")
		}
		linked.NeedsDone = true
		if linked.Column() != ColumnInProgress {
			t.Errorf("after the need is done: %q; want in_progress", linked.Column())
		}
	})
}

// TestBoard_blockedCurrentTask is the rule half of design section 10 "A
// blocked current task".
func TestBoard_blockedCurrentTask(t *testing.T) {
	t32 := Task{State: Open, Owner: w1, Current: true}
	t33 := Task{State: Open, Owner: w1, NeedsDone: true}

	// T90 is done; T32 still needs T33.
	if t32.Column() != ColumnWaiting || !t32.CurrentMark() || t32.Owner != w1 {
		t.Fatalf("T32 = %q, mark %v; want waiting with the current mark", t32.Column(), t32.CurrentMark())
	}
	if t33.Column() != ColumnQueued {
		t.Fatalf("T33 = %q; want queued", t33.Column())
	}

	t33, _, err := Apply(t33, Call{Action: ActionStart, Caller: w1})
	if err != nil {
		t.Fatal(err)
	}
	t32.Current = false
	if t33.Column() != ColumnInProgress {
		t.Errorf("started T33 = %q; want in_progress", t33.Column())
	}
	if t32.Column() != ColumnWaiting || t32.CurrentMark() {
		t.Errorf("T32 = %q, mark %v; want waiting without the mark", t32.Column(), t32.CurrentMark())
	}

	t33, _, err = Apply(t33, Call{Action: ActionDone, Caller: w1})
	if err != nil {
		t.Fatal(err)
	}
	t32.NeedsDone = true
	if t33.Column() != ColumnClosed {
		t.Errorf("done T33 = %q; want closed", t33.Column())
	}
	if t32.Column() != ColumnQueued {
		t.Fatalf("T32 after T33 done = %q; want queued", t32.Column())
	}
	t32, _, err = Apply(t32, Call{Action: ActionStart, Caller: w1})
	if err != nil {
		t.Fatal(err)
	}
	if t32.Column() != ColumnInProgress {
		t.Errorf("started T32 = %q; want in_progress", t32.Column())
	}
}
