package rule

import "time"

// Item is what the rules ask about an item. It is a document, work or a question, or else a message.
type Item struct {
	Created   time.Time
	Author    Who
	Writer    int64   // who wrote the title and text it has now: its author, or who changed them since
	Busy      []int64 // who has begun it or work in it
	State     State   // of work, as it is stored
	Owner     int64   // of work or a document, 0 while nobody has it
	Document  bool
	Dropped   bool // it was a document, and is one again when somebody takes it
	Asks      bool // it is a question
	Ended     bool // it is closed
	Voted     bool // it is an answer with a choice, and everybody reads what counts
	TakenBack bool
	Left      bool // what it lay in has ended, and it is what is left of that
	Begun     bool // its owner has begun it
	Ready     bool // all that it needs is done, and nothing above it stands in the way
	Open      bool // unfinished work lies in it
	Closed    bool // it was finished with the work in it, and none of that comes back with it
}

// No says why something cannot be done with an item. It is empty when it can.
type No string

// The reasons.
const (
	NotYours     No = "not_yours"      // somebody else wrote it, or has it
	UsersWords   No = "users_words"    // the user wrote what it says, and only they say it in other words
	NotTaken     No = "not_taken"      // nobody has it: whoever takes it first can do it
	HasOwner     No = "someone_has_it" // somebody else has it
	AnIdea       No = "idea"           // nobody should take it yet
	HasBegun     No = "begun"          // somebody has begun it, or work in it
	NoDocument   No = "no_document"    // only work or a document has an owner
	NoWork       No = "no_work"        // only work and a question can be finished, or needed
	WasClosed    No = "closed"         // the question is closed
	Over         No = "over"           // it has ended, and only what is left of it is there
	NoMessage    No = "no_message"     // it is work, a document or a question
	WasDropped   No = "dropped"        // somebody dropped it
	Finished     No = "finished"       // it is done
	StillOpen    No = "still_open"     // unfinished work lies in it
	AllFinished  No = "all_finished"   // what lies in it is done: one of that is opened again, or new work put in
	WasTakenBack No = "taken_back"     // its author took it back
	Voted        No = "voted"          // it is an answer with a choice: one answers again
	HourOver     No = "hour_over"      // that goes only for so long
	Already      No = "already"        // it is so, and nothing would change
)

// Change says whether by can change title and text now: of a document its owner and the user, of work
// everybody it belongs to, both at any time, of a message and a question its author for [ChangeWithin]. What the user wrote,
// in whatever item, only they can, but for a document, which has its older versions.
func (i Item) Change(by Who, now time.Time) No {
	no := i.still(by, now)
	switch {
	case no != "" && no != HourOver:
		return no
	case i.Voted:
		return Voted
	case i.Writer == User && by.Agent != User && !i.Document:
		return UsersWords
	}
	return no
}

// still says whether the item is by's, and there is still time to take it back.
func (i Item) still(by Who, now time.Time) No {
	switch no := i.Belongs(by); {
	case no != "":
		return no
	case i.TakenBack:
		return WasTakenBack
	case !i.Document && i.State == "" && now.Sub(i.Created) > ChangeWithin:
		return HourOver
	}
	return ""
}

// Move says whether by can put the item somewhere else: whoever can change it, at any time, and
// its author.
func (i Item) Move(by Who) No {
	no := i.Belongs(by)
	switch {
	case i.Left, i.State != "", i.Dropped, no != "" && !by.Is(i.Author):
		return no
	case i.TakenBack:
		return WasTakenBack
	}
	return ""
}

// Take says whether by can make the item its own, or begin what it has: work or a document that nobody
// has, or that was finished or dropped. The user can take it from who has it.
func (i Item) Take(by Who) No {
	switch {
	case i.Left:
		return Over
	case i.Dropped:
		return ""
	case !i.Document && i.State == "":
		return NoDocument
	case i.State.Finished():
		if i.Closed {
			return AllFinished
		}
	case i.State == StateIdea:
		return AnIdea
	case i.Owner == by.Agent:
		if i.Stands() != StateGiven {
			return Already
		}
	case i.Owner != 0 && by.Agent != User:
		return HasOwner
	}
	return ""
}

// Give says whether by can make the item somebody else's, or nobody's. Work that nobody has can be given
// by everybody.
func (i Item) Give(by Who) No {
	switch {
	case i.Left:
		return Over
	case !i.Document && !i.Dropped && i.State == "":
		return NoDocument
	case i.State != "" && !i.State.Finished() && i.Owner != 0 && i.Owner != by.Agent && by.Agent != User:
		return NotYours // also for its author
	}
	return i.Belongs(by)
}

// Belongs says whether the item is by's to change at all. An owner is an agent, with all its helpers.
func (i Item) Belongs(by Who) No {
	owner := by.Agent == i.Owner || by.Agent == User
	switch {
	case i.Left:
		return Over
	case i.Dropped, i.State == StateDropped:
		return WasDropped
	case i.State == StateDone:
		return Finished
	case i.State != "" && (owner || i.Owner == 0 || by.Is(i.Author)), i.Document && owner, !i.Document && i.State == "" && by.Is(i.Author):
		return ""
	case i.Document && i.Owner == 0:
		return NotTaken
	}
	return NotYours
}
