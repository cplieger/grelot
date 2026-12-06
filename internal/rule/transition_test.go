package rule

import (
	"errors"
	"testing"
)

const (
	w1 uint64 = 1
	w2 uint64 = 2
)

var allStates = []State{Draft, Open, Done, Dropped}

var allActions = []Action{
	ActionOpen, ActionOpenOwn, ActionTake, ActionGive, ActionStart,
	ActionRelease, ActionDone, ActionDrop,
}

func TestCanMoveTo(t *testing.T) {
	allowed := map[[2]State]bool{
		{Draft, Open}:    true,
		{Draft, Dropped}: true,
		{Open, Done}:     true,
		{Open, Dropped}:  true,
	}
	for _, from := range allStates {
		for _, to := range allStates {
			t.Run(string(from)+" to "+string(to), func(t *testing.T) {
				if got := from.CanMoveTo(to); got != allowed[[2]State{from, to}] {
					t.Errorf("%s.CanMoveTo(%s) = %v", from, to, got)
				}
			})
		}
	}
	if Done.CanMoveTo("") || State("").CanMoveTo(Open) {
		t.Error("an unknown state moves")
	}
}

func TestApply(t *testing.T) {
	draft := Task{State: Draft, NeedsDone: true}
	open := Task{State: Open, NeedsDone: true}
	owned := Task{State: Open, Owner: w1, NeedsDone: true}
	current := Task{State: Open, Owner: w1, Current: true, NeedsDone: true}
	waiting := Task{State: Open}
	done := Task{State: Done, Owner: w1, NeedsDone: true}
	dropped := Task{State: Dropped, NeedsDone: true}

	refusedDraft := &RefusalError{Code: CodeDraft, Use: ActionOpen}
	notOwner := &RefusalError{Code: CodeNotOwner}
	closed := &RefusalError{Code: CodeClosed}
	for _, tc := range []struct {
		name    string
		task    Task
		call    Call
		want    Task
		changed bool
		refusal *RefusalError
	}{
		{"take on a draft", draft, Call{Action: ActionTake, Caller: w1}, draft, false, refusedDraft},
		{"give on a draft by a non-owner", draft, Call{Action: ActionGive, Caller: w2, To: w1}, draft, false, refusedDraft},
		{"start on a draft", draft, Call{Action: ActionStart, Caller: w1}, draft, false, refusedDraft},
		{"release on a draft", draft, Call{Action: ActionRelease, Caller: w2}, draft, false, refusedDraft},
		{"done on a draft", draft, Call{Action: ActionDone, Caller: w1}, draft, false, refusedDraft},
		{"drop a draft", draft, Call{Action: ActionDrop, Caller: w2}, Task{State: Dropped, NeedsDone: true}, true, nil},
		{"promote a draft unowned", draft, Call{Action: ActionOpen, Caller: w1}, open, true, nil},
		{"promote a draft with own", draft, Call{Action: ActionOpenOwn, Caller: w1}, owned, true, nil},
		{"promote a waiting draft", Task{State: Draft}, Call{Action: ActionOpen, Caller: w1}, waiting, true, nil},

		{"open on an open task", open, Call{Action: ActionOpen, Caller: w1}, open, false, nil},
		{"open own on an open task", open, Call{Action: ActionOpenOwn, Caller: w1}, open, false, &RefusalError{Code: CodeAlreadyOpen, Use: ActionTake}},
		{"open own on an owned task", owned, Call{Action: ActionOpenOwn, Caller: w1}, owned, false, &RefusalError{Code: CodeAlreadyOpen, Use: ActionTake}},
		{"done by anyone", owned, Call{Action: ActionDone, Caller: w2}, Task{State: Done, Owner: w1, NeedsDone: true}, true, nil},
		{"done without taking", open, Call{Action: ActionDone, Caller: w2}, Task{State: Done, NeedsDone: true}, true, nil},
		{"done clears the pointer", current, Call{Action: ActionDone, Caller: w1}, done, true, nil},
		{"drop clears the pointer", current, Call{Action: ActionDrop, Caller: w2}, Task{State: Dropped, Owner: w1, NeedsDone: true}, true, nil},
		{"take an unowned task", open, Call{Action: ActionTake, Caller: w1}, owned, true, nil},
		{"take ahead of readiness", waiting, Call{Action: ActionTake, Caller: w1}, Task{State: Open, Owner: w1}, true, nil},
		{"take a task someone owns", owned, Call{Action: ActionTake, Caller: w2}, owned, false, &RefusalError{Code: CodeTaken, Owner: w1}},
		{"take one's own task", owned, Call{Action: ActionTake, Caller: w1}, owned, false, nil},
		{"give by the owner", current, Call{Action: ActionGive, Caller: w1, To: w2}, Task{State: Open, Owner: w2, NeedsDone: true}, true, nil},
		{"give by a non-owner", owned, Call{Action: ActionGive, Caller: w2, To: w2}, owned, false, notOwner},
		{"give an unowned task", open, Call{Action: ActionGive, Caller: w1, To: w2}, open, false, notOwner},
		{"release by the owner", current, Call{Action: ActionRelease, Caller: w1}, open, true, nil},
		{"release by a non-owner", owned, Call{Action: ActionRelease, Caller: w2}, owned, false, notOwner},
		{"start by the owner", owned, Call{Action: ActionStart, Caller: w1}, current, true, nil},
		{"start the current task again", current, Call{Action: ActionStart, Caller: w1}, current, false, nil},
		{"start by a non-owner", owned, Call{Action: ActionStart, Caller: w2}, owned, false, notOwner},
		{"bare start on an unowned task", open, Call{Action: ActionStart, Caller: w1}, open, false, notOwner},
		{"start a waiting owned task", Task{State: Open, Owner: w1}, Call{Action: ActionStart, Caller: w1}, Task{State: Open, Owner: w1, Current: true}, true, nil},

		{"done on a done task", done, Call{Action: ActionDone, Caller: w1}, done, false, &RefusalError{Code: CodeTransition, From: Done, To: Done}},
		{"drop a done task", done, Call{Action: ActionDrop, Caller: w1}, done, false, &RefusalError{Code: CodeTransition, From: Done, To: Dropped}},
		{"drop a dropped task", dropped, Call{Action: ActionDrop, Caller: w1}, dropped, false, &RefusalError{Code: CodeTransition, From: Dropped, To: Dropped}},
		{"open a done task", done, Call{Action: ActionOpen, Caller: w1}, done, false, &RefusalError{Code: CodeTransition, From: Done, To: Open}},
		{"open own on a dropped task", dropped, Call{Action: ActionOpenOwn, Caller: w1}, dropped, false, &RefusalError{Code: CodeTransition, From: Dropped, To: Open}},
		{"take a done task", done, Call{Action: ActionTake, Caller: w2}, done, false, closed},
		{"start a done task", done, Call{Action: ActionStart, Caller: w1}, done, false, closed},
		{"give a done task", done, Call{Action: ActionGive, Caller: w1, To: w2}, done, false, closed},
		{"release a dropped task", dropped, Call{Action: ActionRelease, Caller: w1}, dropped, false, closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, changed, err := Apply(tc.task, tc.call)
			if next != tc.want || changed != tc.changed {
				t.Errorf("Apply = %+v, changed %v; want %+v, changed %v", next, changed, tc.want, tc.changed)
			}
			if tc.refusal == nil {
				if err != nil {
					t.Errorf("err = %v; want nil", err)
				}
				return
			}
			var r *RefusalError
			if !errors.As(err, &r) {
				t.Fatalf("err = %v; want a *RefusalError", err)
			}
			if *r != *tc.refusal {
				t.Errorf("refusal = %+v; want %+v", *r, *tc.refusal)
			}
		})
	}
}

func TestApply_giveNeedsATarget(t *testing.T) {
	_, _, err := Apply(Task{State: Open, Owner: w1}, Call{Action: ActionGive, Caller: w1})
	var r *RefusalError
	if err == nil || errors.As(err, &r) {
		t.Errorf("err = %v; want a misuse error, not a refusal", err)
	}
}

func TestApply_unknownAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		task Task
		call Call
	}{
		{name: "an unknown action", task: Task{State: Open}, call: Call{Action: "steal", Caller: w1}},
		{name: "an unknown state", task: Task{State: "paused", Owner: w1}, call: Call{Action: ActionDone, Caller: w1}},
		{name: "an unknown state on take", task: Task{State: "paused"}, call: Call{Action: ActionTake, Caller: w1}},
		{name: "no caller on a draft", task: Task{State: Draft}, call: Call{Action: ActionTake}},
		{name: "no caller on an open task", task: Task{State: Open}, call: Call{Action: ActionDone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, changed, err := Apply(tc.task, tc.call)
			if !errors.Is(err, ErrBadCall) {
				t.Errorf("err = %v; want ErrBadCall", err)
			}
			if changed || next != tc.task {
				t.Errorf("Apply changed %+v to %+v", tc.task, next)
			}
		})
	}
}

func TestCheckCreate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   State
		own     bool
		refusal *RefusalError
	}{
		{"open", Open, false, nil},
		{"open and owned", Open, true, nil},
		{"draft", Draft, false, nil},
		{"draft and owned", Draft, true, &RefusalError{Code: CodeDraft, Use: ActionOpen}},
		{"done", Done, false, &RefusalError{Code: CodeTransition, To: Done}},
		{"dropped", Dropped, false, &RefusalError{Code: CodeTransition, To: Dropped}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckCreate(tc.state, tc.own)
			if tc.refusal == nil {
				if err != nil {
					t.Errorf("err = %v; want nil", err)
				}
				return
			}
			var r *RefusalError
			if !errors.As(err, &r) {
				t.Fatalf("err = %v; want a *RefusalError", err)
			}
			if *r != *tc.refusal {
				t.Errorf("refusal = %+v; want %+v", *r, *tc.refusal)
			}
		})
	}
}
