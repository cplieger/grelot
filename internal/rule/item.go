package rule

import "time"

// Item is what the rules ask about an item. A document is one, work or a question another, and a
// message neither.
type Item struct {
	Created   time.Time
	Author    Who
	Owner     int64 // of a document, 0 while nobody has it
	Document  bool
	Dropped   bool // it was a document, and is one again when somebody takes it
	Work      bool // or a question
	TakenBack bool
}

// No says why something cannot be done with an item. It is empty when it can.
type No string

// The reasons.
const (
	NotYours     No = "not_yours"      // somebody else wrote it, or has it
	NotTaken     No = "not_taken"      // nobody has it: whoever takes it first can do it
	HasOwner     No = "someone_has_it" // somebody else has it
	NoDocument   No = "no_document"    // only a document has an owner
	NoMessage    No = "no_message"     // it is work or a question
	WasDropped   No = "dropped"        // somebody dropped the document
	WasTakenBack No = "taken_back"     // its author took it back
	HourOver     No = "hour_over"      // that goes only for so long
	Already      No = "already"        // it is so, and nothing would change
)

// Change says whether by can change title and text now, or take the item back: a document its
// owner and the user at any time, a message its author for [ChangeWithin].
func (i Item) Change(by Who, now time.Time) No {
	switch no := i.Belongs(by); {
	case no != "":
		return no
	case i.TakenBack:
		return WasTakenBack
	case !i.Document && now.Sub(i.Created) > ChangeWithin:
		return HourOver
	}
	return ""
}

// Move says whether by can put the item somewhere else: whoever can change it, at any time, and
// its author.
func (i Item) Move(by Who) No {
	no := i.Belongs(by)
	switch {
	case i.Work, i.Dropped, no != "" && !by.Is(i.Author):
		return no
	case i.TakenBack:
		return WasTakenBack
	}
	return ""
}

// Take says whether by can make the item its own: a document that nobody has, or that was dropped.
func (i Item) Take(by Who) No {
	switch {
	case i.Dropped:
		return ""
	case !i.Document:
		return NoDocument
	case i.Owner == by.Agent:
		return Already
	case i.Owner != 0:
		return HasOwner
	}
	return ""
}

// Give says whether by can make the item somebody else's, or nobody's.
func (i Item) Give(by Who) No {
	if !i.Document && !i.Dropped {
		return NoDocument
	}
	return i.Belongs(by)
}

// Belongs says whether the item is by's to change at all. An owner is an agent, with all its helpers.
func (i Item) Belongs(by Who) No {
	switch {
	case i.Work:
		return NoMessage
	case i.Dropped:
		return WasDropped
	case i.Document && (by.Agent == i.Owner || by.Agent == User), !i.Document && by.Is(i.Author):
		return ""
	case i.Document && i.Owner == 0:
		return NotTaken
	}
	return NotYours
}
