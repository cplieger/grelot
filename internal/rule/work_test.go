package rule_test

import (
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// "Dropped, done, idea, waiting, free, given, taken", in this order. "Who has already begun something
// that needed it goes on."
func TestStands(t *testing.T) {
	for name, c := range map[string]struct {
		item rule.Item
		want rule.State
	}{
		"a message":                         {rule.Item{Ready: true}, ""},
		"dropped, and somebody has it":      {rule.Item{State: rule.StateDropped, Owner: ann, Begun: true, Ready: true}, rule.StateDropped},
		"done, and it was begun":            {rule.Item{State: rule.StateDone, Owner: ann, Begun: true}, rule.StateDone},
		"an idea, and somebody has it":      {rule.Item{State: rule.StateIdea, Owner: ann}, rule.StateIdea},
		"it waits, and nobody has it":       {rule.Item{State: rule.StateOpen}, rule.StateWaiting},
		"it waits, and somebody has it":     {rule.Item{State: rule.StateOpen, Owner: ann}, rule.StateWaiting},
		"nobody has it":                     {rule.Item{State: rule.StateOpen, Ready: true}, rule.StateFree},
		"who has it has not begun":          {rule.Item{State: rule.StateOpen, Ready: true, Owner: ann}, rule.StateGiven},
		"begun":                             {rule.Item{State: rule.StateOpen, Ready: true, Owner: ann, Begun: true}, rule.StateTaken},
		"begun, and it needs something now": {rule.Item{State: rule.StateOpen, Owner: ann, Begun: true}, rule.StateTaken},
	} {
		if got := c.item.Stands(); got != c.want {
			t.Errorf("%s: it is %q, want %q", name, got, c.want)
		}
	}
}

// "What the user wrote is reworded only by the user, a document apart": all else that can be done with it stays as it is.
func TestItem_whatTheUserWrote(t *testing.T) {
	byUser, byEve := rule.Who{Agent: rule.User}, rule.Who{Agent: eve}
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		item         rule.Item
		by           rule.Who
		change, drop rule.No
	}{
		"work that nobody has":          {rule.Item{State: rule.StateOpen}, byEve, rule.UsersWords, ""},
		"work that the agent has":       {rule.Item{State: rule.StateOpen, Owner: eve, Begun: true, Busy: []int64{eve}}, byEve, rule.UsersWords, ""},
		"an idea":                       {rule.Item{State: rule.StateIdea}, byEve, rule.UsersWords, ""},
		"work, for the user":            {rule.Item{State: rule.StateOpen, Owner: eve}, byUser, "", ""},
		"a document that the agent has": {rule.Item{Document: true, Owner: eve}, byEve, "", ""},
		"a message":                     {rule.Item{}, byEve, rule.NotYours, rule.NotYours},
		"work of somebody else":         {rule.Item{State: rule.StateOpen, Owner: ann}, byEve, rule.NotYours, rule.NotYours},
		"in the agent's own work":       {rule.Item{Author: byEve, State: rule.StateOpen, Owner: eve}, byEve, rule.UsersWords, ""},
	} {
		if c.item.Author.Agent == 0 {
			c.item.Author = byUser
		}
		c.item.Writer, c.item.Created = rule.User, now
		if got := c.item.Change(c.by, now); got != c.change {
			t.Errorf("%s: other words are %q, want %q", name, got, c.change)
		}
		if got := c.item.Drop(c.by, now); got != c.drop {
			t.Errorf("%s: dropping is %q, want %q", name, got, c.drop)
		}
		if c.change == rule.UsersWords && (c.item.Move(c.by) != "" || c.item.Give(c.by) != "") {
			t.Errorf("%s: it cannot be moved or given on", name)
		}
	}
}

// Who can do what with work: "it can be changed by its owner and its author, and by anybody while nobody
// owns it"; "nobody takes work from somebody else, the user can give it on"; "`done` is for the owner";
// "`drop` is refused while somebody else has begun it, or something in it"; "`change --idea` goes only
// while nobody has begun it"; "`take` opens again what was done or dropped".
func TestItem_work(t *testing.T) {
	byUser, byAnn, byScout := rule.Who{Agent: rule.User}, rule.Who{Agent: ann}, rule.Who{Agent: ann, Helper: "scout"}
	byEve, byJoe := rule.Who{Agent: eve}, rule.Who{Agent: eve + 100}
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	work := func(owner int64, more ...func(*rule.Item)) rule.Item { // of ann, a year ago
		i := rule.Item{Author: byAnn, Owner: owner, State: rule.StateOpen, Ready: true, Created: now.AddDate(-1, 0, 0)}
		for _, m := range more {
			m(&i)
		}
		return i
	}
	is := func(s rule.State) func(*rule.Item) { return func(i *rule.Item) { i.State = s } }
	waits := func(i *rule.Item) { i.Ready = false }
	begun := func(i *rule.Item) { i.Begun, i.Busy = true, []int64{i.Owner} }
	open := func(i *rule.Item) { i.Open = true }
	busy := func(who int64) func(*rule.Item) { return func(i *rule.Item) { i.Open, i.Busy = true, []int64{who} } }
	closed := func(i *rule.Item) { i.State, i.Closed = rule.StateDone, true }
	no := struct{ yours, has, begun, open, done, dropped, all, already, idea rule.No }{
		rule.NotYours, rule.HasOwner, rule.HasBegun, rule.StillOpen, rule.Finished, rule.WasDropped, rule.AllFinished, rule.Already, rule.AnIdea,
	}
	for name, c := range map[string]struct {
		item rule.Item
		by   rule.Who
		// what becomes of each: change (and move), take, give, done, drop, making an idea of it
		change, take, give, done, drop, shelve rule.No
	}{
		"nobody has it, for anybody":                {work(0), byJoe, "", "", "", "", "", ""},
		"nobody has it, for the user":               {work(0), byUser, "", "", "", "", "", ""},
		"it is mine":                                {work(eve), byEve, "", "", "", "", "", ""},
		"it is mine, for my helper":                 {work(ann), byScout, "", "", "", "", "", ""},
		"it is mine and waits":                      {work(eve, waits), byEve, "", no.already, "", "", "", ""},
		"it is mine and begun":                      {work(eve, begun), byEve, "", no.already, "", "", "", no.begun},
		"somebody has it, for who wrote it":         {work(eve), byAnn, "", no.has, no.yours, no.yours, "", ""},
		"somebody has begun it, for who wrote it":   {work(eve, begun), byAnn, "", no.has, no.yours, no.yours, no.begun, no.begun},
		"somebody has begun it, for the user":       {work(eve, begun), byUser, "", "", "", no.yours, "", no.begun},
		"somebody has it, for anybody else":         {work(eve), byJoe, no.yours, no.has, no.yours, no.yours, no.yours, no.yours},
		"an idea that nobody has":                   {work(0, is(rule.StateIdea), waits), byJoe, "", no.idea, "", "", "", ""},
		"an idea that is mine":                      {work(eve, is(rule.StateIdea), waits), byEve, "", no.idea, "", "", "", ""},
		"with open work in it":                      {work(eve, open), byEve, "", "", "", no.open, "", ""},
		"with work in it that somebody has begun":   {work(eve, busy(ann)), byEve, "", "", "", no.open, no.begun, no.begun},
		"with work in it that I have begun":         {work(eve, busy(eve)), byEve, "", "", "", no.open, "", no.begun},
		"done, for its owner":                       {work(eve, is(rule.StateDone)), byEve, no.done, "", no.done, "", no.done, no.done},
		"done, for anybody else":                    {work(eve, is(rule.StateDone)), byJoe, no.done, "", no.done, no.yours, no.done, no.done},
		"done with all the work in it, for anybody": {work(0, closed), byJoe, no.done, no.all, no.done, "", no.done, no.done},
		"dropped": {work(eve, is(rule.StateDropped)), byEve, no.dropped, "", no.dropped, no.dropped, no.dropped, no.dropped},
	} {
		for what, got := range map[string]struct{ is, want rule.No }{
			"a change": {c.item.Change(c.by, now), c.change}, "moving": {c.item.Move(c.by), c.change}, "taking": {c.item.Take(c.by), c.take}, "giving": {c.item.Give(c.by), c.give},
			"finishing": {c.item.Done(c.by), c.done}, "dropping": {c.item.Drop(c.by, now), c.drop}, "making an idea": {c.item.Shelve(c.by), c.shelve},
			"making a document": {c.item.Become(c.by), rule.NoMessage},
		} {
			if got.is != got.want {
				t.Errorf("%s: %s is %q, want %q", name, what, got.is, got.want)
			}
		}
	}
	for name, c := range map[string]struct {
		item       rule.Item
		by         rule.Who
		done, turn rule.No
	}{
		"a message":                  {rule.Item{Author: byAnn, Created: now.AddDate(-1, 0, 0)}, byAnn, rule.NoWork, ""},
		"somebody else's message":    {rule.Item{Author: byAnn}, byEve, rule.NoWork, rule.NotYours},
		"one that was taken back":    {rule.Item{Author: byAnn, TakenBack: true}, byAnn, rule.NoWork, rule.WasTakenBack},
		"a document":                 {rule.Item{Author: byAnn, Owner: ann, Document: true}, byAnn, rule.NoWork, rule.NoMessage},
		"a document that is dropped": {rule.Item{Author: byAnn, Dropped: true}, byAnn, rule.NoWork, rule.NoMessage},
	} {
		if done, turn := c.item.Done(c.by), c.item.Become(c.by); done != c.done || turn != c.turn {
			t.Errorf("%s: finishing is %q and making work of it %q, want %q and %q", name, done, turn, c.done, c.turn)
		}
	}
}
