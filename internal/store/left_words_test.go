//go:build linux

package store_test

import (
	"fmt"
	"slices"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// wording is a title with its text.
type wording struct{ title, text string }

// spoken is a word of the user: a title with its text and when they saved it, or a sentence that they finished or dropped something
// with.
type spoken struct {
	wording
	sentence string
	at       int64
}

// book is what everybody handed in, written down when they did. It knows nothing of what the store made of it.
type book struct {
	saves map[int64]map[int64]wording // every title and text of an item, by the time it was saved
	user  map[int64][]spoken          // what the user said in an item and did not take back or put right themselves
	stays map[int64]bool              // what has to be there for the year of a question to the user
}

func newBook() book {
	return book{saves: map[int64]map[int64]wording{}, user: map[int64][]spoken{}, stays: map[int64]bool{}}
}

// wrote notes that somebody saved a title and a text. "What can be changed at any time keeps its older versions: documents and
// work"; of a message its author has put the earlier words right.
func (p *everybody) wrote(id, by int64, now wording) {
	was, there := p.was[id]
	keeps := was.work() || was.document
	if there && keeps && now == (wording{was.title, was.text}) {
		return
	}
	at := p.now().UnixMilli()
	if p.saves[id] == nil || !keeps {
		p.saves[id] = map[int64]wording{}
		p.user[id] = slices.DeleteFunc(p.user[id], func(s spoken) bool { return s.sentence == "" })
	}
	p.saves[id][at] = now
	if by == rule.User {
		p.user[id] = append(p.user[id], spoken{wording: now, at: at})
	}
}

func (p *everybody) says(id int64, sentence string) {
	p.user[id] = append(p.user[id], spoken{sentence: sentence})
}

// dropped notes the reason with which the user has dropped something, and all that went with it. What it lay in has no reason when
// it is dropped with the last of its parts.
func (p *everybody) dropped(top int64, reason string) {
	for id, i := range p.rows() {
		was := p.was[id]
		if i.state == rule.StateDropped && was.state != rule.StateDropped && (id == top || p.was.above(was, func(up row) bool { return up.id == top })) {
			p.says(id, reason)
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
	for id, said := range p.user {
		i, there := p.is[id]
		switch ended := p.over[before[id].root]; {
		case len(said) == 0, i.back, !there && (!p.stays[id] || p.at >= ended+365*inDays), i.left && !p.stays[id]:
			delete(p.user, id)
		case !there:
			wrong = append(wrong, fmt.Sprintf("%d is gone, and with it what the user said in it: %+v", id, said))
			delete(p.user, id)
		case all, (looked[i.root] || night && len(p.saves[id]) > 1) && (len(said) > 1 || said[0].wording != wording{i.title, i.text}):
			wrong = append(wrong, p.holds(id, said)...)
		}
	}
	for id, saved := range p.saves {
		if i, there := p.is[id]; there && len(saved) > 1 && (all || night || looked[i.root]) {
			wrong = append(wrong, p.comeBack(id, saved)...)
		}
	}
	return wrong
}

// holds asks for all that the user said in one item.
func (p *everybody) holds(id int64, all []spoken) (wrong []string) {
	p.t.Helper()
	now, err := p.Look(p.t.Context(), p.by("user"), id, store.Part{})
	ok(p.t, err)
	versions := p.versions("user", id)
	for _, s := range all {
		found := now.Item.Result == s.sentence || slices.ContainsFunc(now.Said, func(w store.Word) bool { return w.Line == s.sentence })
		if s.sentence == "" {
			found = s.wording == wording{now.Item.Title, now.Item.Text} || slices.ContainsFunc(versions, func(v store.Version) bool { return v.By == "user" && v.Saved.UnixMilli() == s.at })
		}
		if !found {
			wrong = append(wrong, fmt.Sprintf("the user said %+v in %d, and nobody can read it any more: it says %q, %q, %q, %+v, with the versions %+v", s, id, now.Item.Title, now.Item.Text, now.Item.Result, now.Said, versions))
		}
	}
	return wrong
}

// comeBack opens each version of an item by its time.
func (p *everybody) comeBack(id int64, saved map[int64]wording) (wrong []string) {
	p.t.Helper()
	for _, v := range p.versions("user", id) {
		s, err := p.Look(p.t.Context(), p.by("user"), id, store.Part{Then: v.Saved})
		ok(p.t, err)
		if got, want := (wording{s.Item.Title, s.Item.Text}), saved[v.Saved.UnixMilli()]; got != want || *s.Version != v {
			wrong = append(wrong, fmt.Sprintf("%d, asked for the version of %v, is %+v of %+v, want %+v", id, v.Saved, got, *s.Version, want))
		}
	}
	return wrong
}
