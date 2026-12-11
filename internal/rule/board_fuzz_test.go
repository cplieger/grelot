package rule

import (
	"slices"
	"testing"
)

// FuzzTask_Column checks the board columns over any task: it lands in
// exactly one column, the one whose row it satisfies, and counts as
// remaining and claimed by that column alone.
func FuzzTask_Column(f *testing.F) {
	f.Add(uint8(0), uint8(0), false, true)
	f.Add(uint8(1), uint8(1), true, false)
	f.Add(uint8(1), uint8(1), true, true)
	f.Add(uint8(1), uint8(1), false, true)
	f.Add(uint8(1), uint8(0), false, true)
	f.Add(uint8(2), uint8(1), false, false)
	f.Fuzz(func(t *testing.T, s, owner uint8, current, needsDone bool) {
		task := Task{
			State:     allStates[int(s)%len(allStates)],
			Owner:     int64(owner % 3),
			Current:   current,
			NeedsDone: needsDone,
		}
		col := task.Column()
		if n := countColumn(col); n != 1 {
			t.Fatalf("%+v: column %q appears %d times in Values()", task, col, n)
		}
		open := task.State == Open
		rows := map[Column]bool{
			ColumnDrafts:     task.State == Draft,
			ColumnClosed:     task.State == Done || task.State == Dropped,
			ColumnWaiting:    open && !task.NeedsDone,
			ColumnInProgress: open && task.NeedsDone && task.Owner != 0 && task.Current,
			ColumnQueued:     open && task.NeedsDone && task.Owner != 0 && !task.Current,
			ColumnAvailable:  open && task.NeedsDone && task.Owner == 0,
		}
		if !rows[col] {
			t.Fatalf("%+v is in %q but does not satisfy its row", task, col)
		}
		for _, earlier := range Column("").Values() {
			if Column(earlier) == col {
				break
			}
			if rows[Column(earlier)] {
				t.Fatalf("%+v is in %q but the earlier row %q matches", task, col, earlier)
			}
		}
		if task.Remaining() != open {
			t.Fatalf("%+v: Remaining() = %v", task, task.Remaining())
		}
		if task.Claimed() != (open && task.Owner != 0) {
			t.Fatalf("%+v: Claimed() = %v", task, task.Claimed())
		}
		if task.Claimed() && !slices.Contains([]Column{ColumnWaiting, ColumnQueued, ColumnInProgress}, col) {
			t.Fatalf("claimed %+v is in %q", task, col)
		}
		if task.CurrentMark() && col != ColumnWaiting {
			t.Fatalf("%+v carries the current mark in %q", task, col)
		}
	})
}

func countColumn(c Column) int {
	n := 0
	for _, col := range Column("").Values() {
		if Column(col) == c {
			n++
		}
	}
	return n
}
