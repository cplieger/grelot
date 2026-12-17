package store

import (
	"slices"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
)

// Moved answers from after u's state move and its move to owner, nil for
// none, each checked by the rule package as the matching action row
// would check it, so tasks.update and the action rows refuse alike.
func (u *TaskUpdate) Moved(from *Task, owner *ids.Identity) (Task, error) {
	t := *from
	if u.State != nil && *u.State != t.State {
		if !t.State.CanMoveTo(*u.State) {
			return t, &rule.RefusalError{Code: rule.CodeTransition, From: t.State, To: *u.State}
		}
		r, _, err := rule.Apply(t.Rule(), rule.Call{Action: moveAction(*u.State), Caller: int64(u.By)})
		if err != nil {
			return t, err
		}
		t.State, t.Owner, t.Current = r.State, ids.Identity(r.Owner), r.Current
	}
	if owner != nil && *owner != t.Owner {
		c := rule.Call{Action: rule.ActionGive, Caller: int64(u.By), To: int64(*owner)}
		if *owner == u.By {
			c = rule.Call{Action: rule.ActionTake, Caller: int64(u.By)}
		}
		r, _, err := rule.Apply(t.Rule(), c)
		if err != nil {
			return t, err
		}
		t.Owner, t.Current = ids.Identity(r.Owner), r.Current
	}
	return t, nil
}

// moveAction is the action an update's state field takes to reach to, a
// move the transition table allows.
func moveAction(to rule.State) rule.Action {
	switch to {
	case rule.Done:
		return rule.ActionDone
	case rule.Dropped:
		return rule.ActionDrop
	default:
		return rule.ActionOpen
	}
}

// Edit applies the non-transition fields u sends and clears each one it
// clears (Moved applies state and owner). An empty refs list is stored as
// none, and a revisit naming the instant t holds keeps t's, whatever
// offset it is written in.
func (u *TaskUpdate) Edit(t *Task) {
	switch {
	case u.ClearRevisit:
		t.Revisit = time.Time{}
	case u.Revisit != nil && !u.Revisit.Equal(t.Revisit):
		t.Revisit = *u.Revisit
	}
	switch {
	case u.ClearBody:
		t.Body, t.SecretWarnedBody = "", false
	case u.Body != nil:
		t.Body, t.SecretWarnedBody = *u.Body, u.SecretWarnedBody
	}
	switch {
	case u.ClearProject:
		t.Project = 0
	case u.Project != nil:
		t.Project = *u.Project
	}
	if u.Title != nil {
		t.Title, t.SecretWarnedTitle = *u.Title, u.SecretWarnedTitle
	}
	if u.Refs != nil {
		t.Refs = nil
		if len(*u.Refs) != 0 {
			t.Refs = slices.Clone(*u.Refs)
		}
	}
}

// KeepLastOwner records on t, whose owner was prev, the owner a write
// left it without, for reason at now, and clears the record once t has
// an owner again or is closed.
func (t *Task) KeepLastOwner(prev ids.Identity, now time.Time, reason FreedReason) {
	switch {
	case t.Owner != 0 || t.State == rule.Done || t.State == rule.Dropped:
		t.LastOwner, t.UnownedSince, t.UnownedReason = 0, time.Time{}, ""
	case prev != 0:
		t.LastOwner, t.UnownedSince, t.UnownedReason = prev, now, reason
	}
}
