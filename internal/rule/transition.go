// Package rule holds grelot's task, routing and wake rules as pure
// functions over rows the caller reads. It stores nothing and imports only
// the standard library and errcode's leaf, so the store, the routes and the
// tests share one copy of each rule.
package rule

import (
	"errors"
	"fmt"
)

// State is a task's stored state. There are four, and only four.
type State string

// The four stored states.
const (
	Draft   State = "draft"
	Open    State = "open"
	Done    State = "done"
	Dropped State = "dropped"
)

// Values lists every State, in the order the document does.
func (State) Values() []string {
	return []string{string(Draft), string(Open), string(Done), string(Dropped)}
}

// Task is the part of a task row the rules read. Owner is an identity id,
// 0 for none.
type Task struct {
	State State
	Owner int64
	// Current is true while the task is its owner's current task.
	Current bool
	// NeedsDone is true when every need of the task is done.
	NeedsDone bool
}

// Action is a call that changes a task's state or owner.
type Action string

// The actions. ActionOpenOwn is promotion with own.
const (
	ActionOpen    Action = "open"
	ActionOpenOwn Action = "open_own"
	ActionTake    Action = "take"
	ActionGive    Action = "give"
	ActionStart   Action = "start"
	ActionRelease Action = "release"
	ActionDone    Action = "done"
	ActionDrop    Action = "drop"
)

// Call is one action by one caller; To is the new owner of a give.
type Call struct {
	Action Action
	Caller int64
	To     int64
}

// Code names why a call is refused.
type Code string

// The refusal codes.
const (
	CodeDraft       Code = "task_draft"
	CodeAlreadyOpen Code = "task_already_open"
	CodeTaken       Code = "task_taken"
	CodeNotOwner    Code = "task_not_owner"
	CodeClosed      Code = "task_closed"
	CodeTransition  Code = "task_transition"
	CodeCycle       Code = "task_cycle"
)

// ErrBadCall is a call no caller may make: an input outside the rule's
// domain, such as an unknown action, state or level, a missing id or a
// seq 0. It is a programming error, not a 409.
var ErrBadCall = errors.New("rule: bad call")

// RefusalError is a refused call, answered as 409 with Code.
type RefusalError struct {
	Code Code
	// Use is the action that does what the caller asked: ActionOpen for
	// CodeDraft, ActionTake for CodeAlreadyOpen.
	Use Action
	// From and To are the move CodeTransition refuses.
	From State
	To   State
	// Owner is the winner CodeTaken names.
	Owner int64
}

// Error names the refusal's code.
func (r *RefusalError) Error() string {
	return "rule: refused: " + string(r.Code)
}

func (s State) known() bool {
	switch s {
	case Draft, Open, Done, Dropped:
		return true
	}
	return false
}

// CanMoveTo reports whether the transition table allows s to to.
func (s State) CanMoveTo(to State) bool {
	switch s {
	case Draft:
		return to == Open || to == Dropped
	case Open:
		return to == Done || to == Dropped
	default:
		return false
	}
}

// Apply checks c against t and returns the task after it. changed is false
// for a no-op; an error is a *RefusalError or ErrBadCall, and t is returned
// unchanged with it. Moving the caller's pointer off its previous current
// task is the caller's write.
func Apply(t Task, c Call) (next Task, changed bool, err error) {
	if !t.State.known() || c.Caller == 0 {
		return t, false, fmt.Errorf("%w: %s by %d on a %q task", ErrBadCall, c.Action, c.Caller, t.State)
	}
	if t.State == Draft && touchesOwner(c.Action) {
		return t, false, &RefusalError{Code: CodeDraft, Use: ActionOpen}
	}
	if c.Action == ActionGive && c.To == 0 {
		return t, false, fmt.Errorf("%w: give by %d to no one", ErrBadCall, c.Caller)
	}
	switch c.Action {
	case ActionOpen, ActionOpenOwn, ActionDone, ActionDrop:
		next, err = applyMove(t, c)
	case ActionTake, ActionGive, ActionStart, ActionRelease:
		next, err = applyOwner(t, c)
	default:
		return t, false, fmt.Errorf("%w: action %q", ErrBadCall, c.Action)
	}
	if err != nil {
		return t, false, err
	}
	return next, next != t, nil
}

// touchesOwner lists the actions the draft check refuses on a draft,
// before any ownership check.
func touchesOwner(a Action) bool {
	switch a {
	case ActionTake, ActionGive, ActionStart, ActionRelease, ActionDone:
		return true
	default:
		return false
	}
}

func applyMove(t Task, c Call) (Task, error) {
	var to State
	switch c.Action {
	case ActionDone:
		to = Done
	case ActionDrop:
		to = Dropped
	default:
		to = Open
	}
	if t.State == Open && to == Open {
		if c.Action == ActionOpenOwn {
			return t, &RefusalError{Code: CodeAlreadyOpen, Use: ActionTake}
		}
		return t, nil
	}
	if !t.State.CanMoveTo(to) {
		return t, &RefusalError{Code: CodeTransition, From: t.State, To: to}
	}
	t.State, t.Current = to, false
	if c.Action == ActionOpenOwn {
		t.Owner = c.Caller
	}
	return t, nil
}

func applyOwner(t Task, c Call) (Task, error) {
	if t.State != Open {
		return t, &RefusalError{Code: CodeClosed}
	}
	if c.Action == ActionTake {
		switch t.Owner {
		case 0:
			t.Owner = c.Caller
		case c.Caller:
		default:
			return t, &RefusalError{Code: CodeTaken, Owner: t.Owner}
		}
		return t, nil
	}
	if t.Owner != c.Caller {
		return t, &RefusalError{Code: CodeNotOwner}
	}
	switch c.Action {
	case ActionGive:
		t.Owner, t.Current = c.To, false
	case ActionRelease:
		t.Owner, t.Current = 0, false
	case ActionStart:
		t.Current = true
	case ActionOpen, ActionOpenOwn, ActionTake, ActionDone, ActionDrop:
		// No owner change: take returned above, and the rest are applyMove's.
	}
	return t, nil
}

// CheckCreate checks a create in state s with or without own. Only open
// and draft tasks are created, and a draft never with an owner.
func CheckCreate(s State, own bool) error {
	switch s {
	case Open:
		return nil
	case Draft:
		if own {
			return &RefusalError{Code: CodeDraft, Use: ActionOpen}
		}
		return nil
	case Done, Dropped:
		return &RefusalError{Code: CodeTransition, To: s}
	}
	return fmt.Errorf("%w: state %q", ErrBadCall, s)
}
