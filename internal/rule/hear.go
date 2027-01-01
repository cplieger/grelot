// Package rule holds what grelot decides without a store: who is called in a
// text, who hears of an item, who can read it, and when it ends.
package rule

import "slices"

// User is the number of the user, who is no agent. The agents come after it, and 0
// is nobody.
const User int64 = 1

// Who is one who acts: an agent, or a helper of it.
type Who struct {
	Helper string
	Agent  int64
}

// Is reports whether w counts as author. An agent speaks for its helpers too, a
// helper for itself alone.
func (w Who) Is(author Who) bool {
	return w.Agent == author.Agent && (w.Helper == "" || w.Helper == author.Helper)
}

// Why says what an item is to one who hears of it.
type Why string

// The reasons.
const (
	Sent      Why = "sent"      // it was sent to you
	Answered  Why = "answered"  // it answers you
	Named     Why = "named"     // it calls you with @
	Keeps     Why = "keeps"     // it lies in what you own, or wrote
	Follows   Why = "follows"   // you follow the place, or an item it lies in
	Added     Why = "added"     // its author adds it to a message you had
	AtPath    Why = "path"      // you work at the place
	Changed   Why = "changed"   // you had it, and it reads differently now
	TakenBack Why = "takenback" // you had it, and its author took it back
	Given     Why = "given"     // it is yours now
	GivenOn   Why = "givenon"   // it was yours, and somebody gave it on
	Moved     Why = "moved"     // it is yours, and somebody put it somewhere else
	Dropped   Why = "dropped"   // it was yours, or you had it, and somebody dropped it

	Owns        Why = "owns"        // work in it is yours
	Starts      Why = "starts"      // it is yours, and can start now
	NeedDone    Why = "needdone"    // work of yours needed it, and it is done
	NeedDropped Why = "needdropped" // work of yours needs it, and it was dropped
	Finishes    Why = "finishes"    // it is yours, and the last work in it is finished
	Opened      Why = "opened"      // it was yours and finished, and is open again
	Made        Why = "made"        // you wrote it, and somebody else has finished or dropped it
	Frees       Why = "frees"       // nobody has it, and it could start
	Unkept      Why = "unkept"      // it is unfinished, and nobody has it or anything in it

	Asks           Why = "asks"           // you are asked
	Counted        Why = "counted"        // it answers your question to agents, and is one of several
	AllAnswered    Why = "allanswered"    // it is your question, and all have answered
	EnoughAnswered Why = "enoughanswered" // as many as you wanted to wait for
	Ended          Why = "ended"          // it is your question, and its time is over
	Closed         Why = "closed"         // you were asked, and it is closed
)

// News is what one agent hears of an item.
type News struct {
	Why   Why
	Agent int64
	Wakes bool
}

// Readers says who can read a root and everything in it.
type Readers struct {
	Sent      []int64 // the certain agents it was sent to
	Author    int64
	Everybody bool // it lies at a path or with everyone
}

// Can reports whether an agent, or the user, can read it.
func (r Readers) Can(agent int64) bool {
	return r.Everybody || agent == User || agent == r.Author || slices.Contains(r.Sent, agent)
}

// Same reports whether exactly the same agents can read both.
func (r Readers) Same(o Readers) bool {
	if r.Everybody || o.Everybody {
		return r.Everybody && o.Everybody
	}
	return r.within(o) && o.within(r)
}

func (r Readers) within(o Readers) bool {
	return o.Can(r.Author) && !slices.ContainsFunc(r.Sent, func(agent int64) bool { return !o.Can(agent) })
}

// Event is an item that is new at a place, inside another item or as an answer.
// Everybody who may have to hear of it is named, each for the reason they have.
type Event struct {
	By       Who
	Asked    []int64
	Answered []Who
	Counted  []Who // who asked what it answers, and hears once for all of them
	Named    []Who
	Keeper   []Who
	Owns     []Who // who has work in it, of a tree that is new
	Sent     []int64
	Follow   []int64
	Paths    []int64
	Had      []News // who had the message that By adds it to, when that is By's own
	Readers  Readers
}

// Heard is who hears of it, each once and with the first reason that wakes them.
// cannot are those who would have, but cannot read it.
func (e Event) Heard() (news []News, cannot []int64) {
	hear := func(why Why, wakes bool, all ...Who) {
		for _, w := range all {
			switch {
			case e.By.Is(w), slices.Contains(cannot, w.Agent), slices.ContainsFunc(news, func(n News) bool { return n.Agent == w.Agent }):
			case !e.Readers.Can(w.Agent):
				cannot = append(cannot, w.Agent)
			default:
				news = append(news, News{Agent: w.Agent, Why: why, Wakes: wakes})
			}
		}
	}
	hear(Asks, true, agents(e.Asked)...)
	hear(Sent, true, agents(e.Sent)...)
	hear(Answered, true, e.Answered...)
	hear(Named, true, e.Named...)
	hear(Counted, false, e.Counted...)
	hear(Owns, true, e.Owns...)
	hear(Keeps, true, e.Keeper...)
	hear(Follows, true, agents(e.Follow)...)
	for _, wakes := range []bool{true, false} {
		for _, n := range e.Had {
			if n.Wakes == wakes {
				hear(Added, wakes, Who{Agent: n.Agent})
			}
		}
	}
	hear(AtPath, false, agents(e.Paths)...)
	return news, cannot
}

func agents(ids []int64) []Who {
	all := make([]Who, len(ids))
	for i, id := range ids {
		all[i].Agent = id
	}
	return all
}

// Above is an item that another lies in.
type Above struct {
	Owner  *int64 // nil when nobody owns it
	Author Who
	Holds  bool // it is work or a document
}

// Keeper is who hears of what is put into an item: the owner of the nearest work
// or document, or of the root, and its author when nobody owns it. above begins
// with the nearest and ends with the root.
func Keeper(above []Above) Who {
	i := slices.IndexFunc(above, func(a Above) bool { return a.Holds })
	if i < 0 {
		i = len(above) - 1
	}
	if owner := above[i].Owner; owner != nil {
		return Who{Agent: *owner}
	}
	return above[i].Author
}
