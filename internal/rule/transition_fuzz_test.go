package rule

import (
	"errors"
	"testing"
)

// FuzzApply checks the enforcement invariants of design section 0 over any
// task and call: state moves only along the table, a draft never has an
// owner, the draft check runs first, and a current task is open and owned.
func FuzzApply(f *testing.F) {
	f.Add(uint8(0), uint8(2), uint8(0), uint8(1), uint8(0), false, true)
	f.Add(uint8(1), uint8(3), uint8(1), uint8(2), uint8(2), true, true)
	f.Add(uint8(1), uint8(4), uint8(1), uint8(1), uint8(0), false, false)
	f.Add(uint8(2), uint8(6), uint8(1), uint8(1), uint8(0), false, true)
	f.Add(uint8(0), uint8(2), uint8(0), uint8(0), uint8(0), false, false)
	f.Fuzz(func(t *testing.T, s, a, owner, caller, to uint8, current, needsDone bool) {
		task := Task{
			State:     allStates[int(s)%len(allStates)],
			Owner:     uint64(owner % 3),
			Current:   current,
			NeedsDone: needsDone,
		}
		if task.State == Draft {
			task.Owner, task.Current = 0, false
		}
		if task.Owner == 0 || task.State != Open {
			task.Current = false
		}
		call := Call{
			Action: allActions[int(a)%len(allActions)],
			Caller: uint64(caller % 3),
			To:     uint64(to % 3),
		}
		next, changed, err := Apply(task, call)
		if err != nil {
			if next != task || changed {
				t.Fatalf("a refused call changed %+v to %+v", task, next)
			}
			var r *RefusalError
			if call.Caller == 0 {
				if !errors.Is(err, ErrBadCall) {
					t.Fatalf("%s with no caller: err = %v; want ErrBadCall", call.Action, err)
				}
				return
			}
			if task.State == Draft && ownerOrDone(call.Action) && (!errors.As(err, &r) || r.Code != CodeDraft) {
				t.Fatalf("%s on a draft: err = %v; want code draft", call.Action, err)
			}
			return
		}
		if call.Caller == 0 {
			t.Fatalf("%s with no caller was accepted", call.Action)
		}
		if changed == (next == task) {
			t.Fatalf("changed = %v for %+v to %+v", changed, task, next)
		}
		if next.State != task.State && !task.State.CanMoveTo(next.State) {
			t.Fatalf("%s moved %s to %s", call.Action, task.State, next.State)
		}
		if next.State == Draft && next.Owner != 0 {
			t.Fatalf("a draft has owner %d", next.Owner)
		}
		if next.Current && (next.State != Open || next.Owner == 0) {
			t.Fatalf("a current task is %+v", next)
		}
		if next.NeedsDone != task.NeedsDone {
			t.Fatal("an action changed NeedsDone")
		}
	})
}

func ownerOrDone(a Action) bool {
	switch a {
	case ActionTake, ActionGive, ActionStart, ActionRelease, ActionDone:
		return true
	}
	return false
}
