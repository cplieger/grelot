package rule

import (
	"slices"
	"time"
)

// State is how far work is. Stored are idea, open, done and dropped. The others say of open work
// what [Item.Stands] makes of it.
type State string

// The states.
const (
	StateIdea    State = "idea"    // nobody should take it yet
	StateOpen    State = "open"    // any of the next four
	StateWaiting State = "waiting" // something it needs, or something above it, does not allow it yet
	StateFree    State = "free"    // nobody has it
	StateGiven   State = "given"   // somebody has it, and has not begun
	StateTaken   State = "taken"   // somebody has begun it
	StateDone    State = "done"
	StateDropped State = "dropped"
)

// Finished reports whether nothing has to be done any more.
func (s State) Finished() bool { return s == StateDone || s == StateDropped }

// Stands is what a person sees of work, empty for all else. What somebody has begun goes on, whatever
// it needs since.
func (i Item) Stands() State {
	switch {
	case i.State != StateOpen:
		return i.State
	case i.Begun:
		return StateTaken
	case !i.Ready:
		return StateWaiting
	case i.Owner == 0:
		return StateFree
	}
	return StateGiven
}

// Done says whether by can finish the item: work whose owner it is, or that nobody has. What lies in it
// is finished first. Whoever has work that was finished by itself can still say what came of it. For a question see
// [Item.Close].
func (i Item) Done(by Who) No {
	switch {
	case i.Left:
		return Over
	case i.Asks:
		return i.Close(by)
	case i.State == "":
		return NoWork
	case i.State == StateDropped:
		return WasDropped
	case i.Owner != 0 && i.Owner != by.Agent:
		return NotYours
	case i.Open:
		return StillOpen
	}
	return ""
}

// Drop says whether by can drop the item, or take a message back: whoever can change it, and work only
// while nobody else has begun something of it, but for the user. A question is taken back at any time while it is open.
func (i Item) Drop(by Who, now time.Time) No {
	if i.Asks && !i.Left {
		if no := i.Close(by); no != "" || !i.Ended {
			return no
		}
		return WasClosed
	}
	i.Voted = false // it can be taken back, and given anew
	if no := i.Change(by, now); no != "" {
		return no
	}
	if by.Agent != User && slices.ContainsFunc(i.Busy, func(agent int64) bool { return agent != by.Agent }) {
		return HasBegun
	}
	return ""
}

// Shelve says whether by can make an idea of the item.
func (i Item) Shelve(by Who) No {
	if no := i.Belongs(by); no != "" {
		return no
	}
	if len(i.Busy) > 0 {
		return HasBegun
	}
	return ""
}

// Become says whether by can make work, a document or a question of the item: only of a message.
func (i Item) Become(by Who) No {
	switch {
	case i.State != "", i.Document, i.Dropped, i.Asks:
		return NoMessage
	case i.TakenBack:
		return WasTakenBack
	case i.Voted:
		return Voted
	}
	return i.Belongs(by)
}
