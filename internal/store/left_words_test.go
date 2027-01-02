//go:build linux

package store_test

import (
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// wording is a title with its text, and who wrote each of them.
type wording struct {
	title, text     string
	titleBy, textBy int64
}

func (w wording) ofUser() bool { return w.titleBy == rule.User || w.textBy == rule.User }

// book is what everybody handed in, written down when they did. It knows nothing of what the store made of it.
type book struct {
	saves   map[int64]map[int64]wording // every title and text of an item, by the time it was saved
	said    map[int64][]string          // the sentences that the user finished or dropped something with
	ballots map[int64]bool              // the questions with something to choose
	stays   map[int64]bool              // what has to be there for the year of a question to the user
}

func newBook() book {
	return book{saves: map[int64]map[int64]wording{}, said: map[int64][]string{}, ballots: map[int64]bool{}, stays: map[int64]bool{}}
}

// newest is when somebody last saved an item so that this holds, 0 for never.
func (b *book) newest(id int64, is func(wording) bool) (at int64) {
	for when, w := range b.saves[id] {
		if is(w) {
			at = max(at, when)
		}
	}
	return at
}

func (b *book) latest(id int64) int64 { return b.newest(id, func(wording) bool { return true }) }

// spoke says whether an item holds a word of the user: a sentence, or a title or a text that was not taken back.
func (b *book) spoke(i row) bool {
	return len(b.said[i.id]) > 0 || !i.back && b.newest(i.id, wording.ofUser) != 0
}

// wrote notes that somebody saved a title and a text. "What can be changed at any time keeps its older versions": keeps says that
// it is a document or work now. Of a message its author has put the earlier words right.
func (p *everybody) wrote(id, by int64, title, text string, keeps bool) {
	before, there := p.saves[id][p.now().UnixMilli()], false
	if last := p.latest(id); last != 0 {
		before, there = p.saves[id][last], true
	}
	next := wording{title, text, by, by}
	if there && before.title == title {
		next.titleBy = before.titleBy
	}
	if there && before.text == text {
		next.textBy = before.textBy
	}
	if there && next == before {
		return
	}
	if !keeps || !there {
		p.saves[id] = map[int64]wording{}
	}
	p.saves[id][p.now().UnixMilli()] = next
}

// forgot notes that somebody deleted the older versions: "an agent's empties a text there that is not the user's and leaves their
// title", and the other way round.
func (p *everybody) forgot(id, by int64) {
	last := p.latest(id)
	for at, w := range p.saves[id] {
		switch {
		case at == last:
			continue
		case by == rule.User || !w.ofUser():
			delete(p.saves[id], at)
			continue
		case w.titleBy != rule.User:
			w.title = ""
		case w.textBy != rule.User:
			w.text = ""
		}
		p.saves[id][at] = w
	}
	if by == rule.User {
		delete(p.said, id)
	}
}

// dropped notes the reason with which the user has dropped something, and all that went with it. What it lay in has no reason when
// it is dropped with the last of its parts.
func (p *everybody) dropped(top int64, reason string) {
	for id, i := range p.rows() {
		was := p.was[id]
		if i.state == rule.StateDropped && was.state != rule.StateDropped && (id == top || p.was.above(was, func(up row) bool { return up.id == top })) || id == top && was.asks {
			p.said[id] = append(p.said[id], reason)
		}
	}
}

// kept asks the public reads for each word of the user in the roots where something has happened, or in all: "each version that
// they saved, and each sentence, stays as long as the item is there, and in a question to them for the year of the question". And
// each version that a list names comes back, letter for letter, by just the time that the list gives. What has one wording and no
// sentence, and says that now, is asked for only with all. night says that the older versions were looked through.
func (p *everybody) kept(before rows, night, all bool) (wrong []string) {
	p.t.Helper()
	looked := map[int64]bool{}
	for id, i := range before {
		if p.is[id] != i {
			looked[i.root] = true
		}
	}
	for id, i := range p.is {
		if before[id] != i {
			looked[i.root] = true
		}
	}
	for id := range p.saves {
		i, there := p.is[id]
		if !there {
			i = before[id]
		}
		words := p.spoke(i)
		switch ended := p.over[before[id].root]; {
		case i.back && len(p.said[id]) == 0, !there && (!words || !p.stays[id] || p.at >= p.end(before[id].root, ended, p.k.Left.Milliseconds())), i.left && !p.stays[id]:
			delete(p.saves, id)
			delete(p.said, id)
		case !there:
			wrong = append(wrong, fmt.Sprintf("%d is gone, and with it what the user said in it: %+v, %q", id, p.saves[id], p.said[id]))
			delete(p.saves, id)
		case words && (all || looked[i.root] || night && len(p.saves[id]) > 1) || len(p.saves[id]) > 1 && looked[i.root]:
			if last := p.saves[id][p.latest(id)]; all || len(p.saves[id]) > 1 || len(p.said[id]) > 0 || last.title != i.title || last.text != i.text {
				wrong = append(wrong, p.holds(i)...)
			}
		}
	}
	return wrong
}

// holds asks for all that the user said in one item, and for each of its versions.
func (p *everybody) holds(i row) (wrong []string) {
	p.t.Helper()
	says := func(format string, args ...any) {
		wrong = append(wrong, fmt.Sprintf("%d: ", i.id)+fmt.Sprintf(format, args...))
	}
	look := func(then time.Time) store.Shown {
		s, err := p.Look(p.t.Context(), p.by("user"), i.id, store.Part{Then: then})
		ok(p.t, err)
		return s
	}
	now, last := look(time.Time{}), p.latest(i.id)
	if i.back { // but for a question its words are gone
		p.saves[i.id] = map[int64]wording{last: {}}
	}
	saved := p.saves[i.id]
	if got, want := (wording{title: now.Item.Title, text: now.Item.Text}), saved[last]; !i.back && (got.title != want.title || got.text != want.text) && (want.ofUser() || !i.left) {
		says("it says %+v, and %+v was saved last", got, want)
	}
	for _, s := range p.said[i.id] {
		if now.Item.Result != s && !slices.ContainsFunc(now.Said, func(w store.Word) bool { return w.Line == s }) {
			says("the user said %q, and nobody can read it: it says %q and %+v", s, now.Item.Result, now.Said)
		}
	}
	if p.ballots[i.id] && i.left && (now.Item.Question == nil || len(now.Item.Question.Choices) != 2) {
		says("nobody can read what there was to choose: %+v", now.Item.Question)
	}
	listed := map[int64]bool{last: true}
	for _, v := range p.versions("user", i.id) {
		s, at := look(v.Saved), v.Saved.UnixMilli()
		if got, want := s.Item, saved[at]; got.Title != want.title || got.Text != want.text || *s.Version != v {
			says("asked for the version of %v it is %q, %q of %+v, want %+v", v.Saved, got.Title, got.Text, *s.Version, want)
		}
		listed[at] = true
	}
	for at, w := range saved {
		if w.ofUser() && !listed[at] {
			says("the user wrote %+v, and there is no such version", w)
		}
	}
	// "The line of `show` asks for the text and the title each."
	for what, c := range map[string]struct {
		got time.Time
		by  func(wording) int64
	}{"title": {now.UserTitle, func(w wording) int64 { return w.titleBy }}, "text": {now.UserText, func(w wording) int64 { return w.textBy }}} {
		var want time.Time
		if at := p.newest(i.id, func(w wording) bool { return c.by(w) == rule.User }); at != 0 && c.by(saved[last]) != rule.User {
			want = time.UnixMilli(at)
		}
		if !c.got.Equal(want) {
			says("it says that a %s of the user is of %v, want %v", what, c.got, want)
		}
	}
	return wrong
}
