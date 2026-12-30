//go:build linux

package store_test

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// row is an item as it is stored, with all that must not be lost of it.
type row struct {
	id, root, parent, answers int64
	path                      string
	everyone                  bool
	author, owner, by         int64 // by: who did the last thing with it
	document, asks, toUser    bool
	left, back                bool
	state                     rule.State
	title, text, result       string
	created, finished, closed int64
	keep                      int64
	readers                   string // the certain agents of its root
	chosen                    string // who was asked, each with what counts as their choice
}

type rows map[int64]row

func (h *home) rows() rows {
	h.t.Helper()
	all := rows{}
	ok(h.t, h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var i row
			err := r.Scan(&i.id, &i.root, &i.parent, &i.answers, &i.path, &i.everyone, &i.author, &i.owner, &i.by, &i.document, &i.asks, &i.toUser, &i.left, &i.back, &i.state,
				&i.title, &i.text, &i.result, &i.created, &i.finished, &i.closed, &i.keep, &i.readers, &i.chosen)
			all[i.id] = i
			return err
		}, `select i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), coalesce(i.path, ''), i.everyone, i.author, coalesce(i.owner, 0),
				coalesce((select who from moves m where m.item = i.id order by id desc limit 1), 0), i.document, i.asks, exists(select 1 from asked a where a.item = i.id and a.who = 1),
				i.left_over, i.taken_back_at is not null, coalesce(i.state, ''), i.title, i.text, coalesce(i.result, ''), i.created_at, coalesce(i.finished_at, 0), coalesce(i.closed_at, 0), coalesce(i.keep, 0),
				(select json_group_array(agent) from receivers v where v.item = i.root),
				coalesce((select group_concat(a.who || ' ' || coalesce(a.choice ->> '$[0]', ''), ', ' order by a.who) from asked a where a.item = i.id), '')
			from items i`)
	}))
	return all
}

func (i *row) work() bool { return i.state != "" && !i.document }
func (i *row) unfinished() bool {
	return i.state == rule.StateIdea || i.state == rule.StateOpen || i.asks && i.closed == 0
}

// line says of something in a root that ends whether one line is left of it: "its finished and dropped work", and "a question
// to the user".
func (i *row) line() bool { return i.work() || i.asks && i.toUser }

// above says whether this holds for something that an item lies in.
func (all rows) above(i row, is func(row) bool) bool {
	for up, there := all[i.parent]; there; up, there = all[up.parent] {
		if is(up) {
			return true
		}
	}
	return false
}

// said is the question to the user in which they have written this, 0 for anything else: "everything the user wrote in it",
// whoever made the item: the one that it answers, or else the nearest one that it lies in.
func (l *ledger) said(all rows, i row) (in int64) {
	if _, wrote := l.handed[i.id]; wrote && !i.back {
		if q := all[i.answers]; q.asks && q.toUser && q.root == i.root {
			return q.id
		}
		all.above(i, func(q row) bool {
			if q.asks && q.toUser {
				in = q.id
			}
			return in != 0
		})
	}
	return in
}

// begins is the choice that a text begins with, empty for none.
func begins(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	if line == "yes" || line == "no" {
		return line
	}
	return ""
}

// counts is what the answers that everybody reads come to: "an agent's newest answer counts".
func (all rows) counts(q row) string {
	var who []string
	for asked := range strings.SplitSeq(q.chosen, ", ") {
		id, _, _ := strings.Cut(asked, " ")
		newest := row{}
		for _, i := range all {
			if i.answers == q.id && fmt.Sprint(i.author) == id && !i.back && i.id > newest.id && begins(i.text) != "" {
				newest = i
			}
		}
		who = append(who, id+" "+begins(newest.text))
	}
	return strings.Join(who, ", ")
}

const inDays = int64(day / time.Millisecond)

// ledger holds what a sweep did to what was there before, and what everybody did before that: it asks what must not have
// happened, and knows nothing of how the store decides.
type ledger struct {
	was, is   rows
	at        int64              // when it was
	opened    map[int64]int64    // when somebody last opened a root
	touched   map[int64]int64    // when somebody last said something in it, or moved, finished or dropped something
	unheard   map[int64]bool     // the roots that somebody has still to read something in
	over      map[int64]int64    // when a root ended
	handed    map[int64]string   // what the user wrote in an item, as they handed it in last
	words     map[int64]string   // what of that is in questions to them, and was not taken back
	sentences map[int64][]string // what they closed a question with
	changed   int64              // what the user has rewritten just now
	older     func(int64) bool   // whether an older version of a document says what the user handed in last
	chosen    map[int64]string   // what the answers to a question come to, for one that is closed as it was then
}

func (l *ledger) wrong() (all []string) {
	says := func(i row, format string, args ...any) {
		all = append(all, fmt.Sprintf("%d (%s, question %t, document %t) in %d: ", i.id, i.state, i.asks, i.document, i.root)+fmt.Sprintf(format, args...))
	}
	in := map[int64][]row{}
	for _, i := range l.was {
		in[i.root] = append(in[i.root], i)
	}
	for id, i := range l.is {
		if _, was := l.was[id]; !was {
			says(i, "nobody has made it")
		}
	}
	for id, all := range in {
		root := l.was[id]
		switch {
		case root.left:
			l.aYear(root, all, says)
		case !l.is[id].left && len(all) == l.whole(all):
			if l.mustEnd(root, all) {
				says(root, "nothing keeps it, and it is still there")
			}
		default:
			l.over[id] = l.at
			l.mayEnd(root, all, says)
			l.leaves(root, all, says)
		}
	}
	l.ofTheUser(says)
	slices.Sort(all)
	return all
}

// whole counts what is there as it was.
func (l *ledger) whole(all []row) (n int) {
	for _, i := range all {
		if _, there := l.is[i.answers]; !there { // what it answers can have gone from another root
			i.answers = 0
		}
		if l.is[i.id] == i {
			n++
		}
	}
	return n
}

// mayEnd asks of a root that is gone: was anything unfinished in it, or a document that lies in no work and that nobody has
// dropped? Was a word said in the last two weeks, or something opened or finished where there was work, or in the last three days
// where there was none? Had everybody read it that it was private to?
func (l *ledger) mayEnd(root row, all []row, says func(row, string, ...any)) {
	last, lasts := l.lasts(root, all)
	for _, i := range all {
		if i.unfinished() {
			says(i, "it was not finished, and it is gone")
		}
		if i.document && i.state == "" && !l.was.above(i, func(up row) bool { return up.work() }) {
			says(i, "nobody has dropped it, and it is gone")
		}
	}
	if l.at < last+lasts {
		says(root, "it ended %v after the last that anybody did in it, and it had %v", time.Duration(l.at-last)*time.Millisecond, time.Duration(lasts)*time.Millisecond)
	}
	if !slices.ContainsFunc(all, func(i row) bool { return i.work() }) && l.unheard[root.id] {
		says(root, "it ended, and somebody it is private to has not read it")
	}
}

// lasts is when somebody last did something in a root, and how long it stays after that.
func (l *ledger) lasts(root row, all []row) (last, lasts int64) {
	last, lasts = l.touched[root.id], cmp.Or(root.keep, 3*inDays)
	works := slices.ContainsFunc(all, func(i row) bool { return i.work() })
	for _, i := range all {
		last = max(last, i.created, i.closed)
		if i.document && !works { // "until then `take` brings it back"
			lasts = max(lasts, 3*inDays)
		}
		if works {
			last, lasts = max(last, i.finished, l.opened[root.id]), 14*inDays
		}
	}
	return last, lasts
}

func (l *ledger) mustEnd(root row, all []row) bool {
	for _, i := range all {
		if i.unfinished() || i.document && i.state == "" && !l.was.above(i, func(up row) bool { return up.work() }) {
			return false
		}
	}
	last, lasts := l.lasts(root, all)
	return l.at >= last+lasts && !l.unheard[root.id]
}

// leaves asks of all that was in a root that has ended whether each finished piece of work and each question to the user is
// there as a line, with what the user wrote in it, and nothing else.
func (l *ledger) leaves(root row, all []row, says func(row, string, ...any)) {
	lines := 0
	for _, i := range all {
		is, there := l.is[i.id]
		want := i
		want.left, want.answers, want.keep = true, 0, 0
		switch q := l.said(l.was, i); {
		case i.line():
			lines++
			if want.parent = root.id; i.id == root.id {
				want.parent = 0
			}
			if q != 0 {
				want.parent, want.answers, want.text = q, q, l.handed[i.id]
			} else if !i.asks {
				want.text = ""
			}
		case q != 0:
			want.parent, want.answers, want.by, want.chosen, want.author, want.text = q, q, 0, "", rule.User, l.handed[i.id]
			want.document, want.asks, want.state, want.result, want.owner, want.finished, want.closed = false, false, "", "", 0, 0, 0
			is.by = 0
		case i.id != root.id:
			if there {
				says(i, "nothing says that it stays, and it is there")
			}
			continue
		default:
			continue
		}
		if !there {
			says(i, "nothing is left of it")
		} else if is != want {
			says(i, "left of it is\n\t%+v, want\n\t%+v", is, want)
		}
	}
	if is, there := l.is[root.id]; there != (lines > 0) {
		says(root, "it is there: %t, and %d lines are left of what was in it", there, lines)
	} else if there && !root.line() && (is.title+is.text+is.result+is.chosen != "" || is.path != root.path || is.everyone != root.everyone || is.readers != root.readers || is.author != root.author || is.document || is.asks || is.state != "") {
		says(root, "all that is left of it is where it was and who can read it, and not %+v", is)
	}
}

// aYear: "for a year, counted from the day its root ended, all of it together".
func (l *ledger) aYear(root row, all []row, says func(row, string, ...any)) {
	over := l.at >= l.over[root.id]+365*inDays
	for _, i := range all {
		if is, there := l.is[i.id]; there == over {
			says(i, "the year of what is left is over: %t, and it is there: %t", over, there)
		} else if there && is != i {
			says(i, "it was %+v, and is %+v", i, is)
		}
	}
}

// ofTheUser asks whether every word of the user from questions to them is still there as they wrote it, also what they closed
// one with, and whether what everybody chose is what counts, until the year of all this is over.
func (l *ledger) ofTheUser(says func(row, string, ...any)) {
	for id, text := range l.words {
		if ended := l.over[l.was[id].root]; ended != 0 && l.at >= ended+365*inDays {
			delete(l.words, id)
		} else if i := l.is[id]; i.text != text && (!i.document || !l.older(id)) {
			says(l.was[id], "the user wrote %q in a question to them, and there is %q", text, l.is[id].text)
		}
	}
	for id, text := range l.handed {
		if i, there := l.is[id]; there && !i.left && !i.back && !i.document && i.text != text {
			says(i, "the user wrote %q in it last, and there is %q", text, i.text)
		}
	}
	all := slices.Collect(maps.Values(l.is))
	for id, sentences := range l.sentences {
		q, there := l.is[id]
		for _, s := range sentences {
			if there && q.toUser && q.result != s && !slices.ContainsFunc(all, func(i row) bool { return i.root == q.root && i.author == rule.User && i.text == s }) {
				says(q, "the user closed it with %q, and that is nowhere", s)
			}
		}
	}
	for id, want := range l.chosen {
		if q, there := l.is[id]; there && q.asks && q.chosen != want {
			says(q, "the answers that everybody reads come to %q, and %q counts", want, q.chosen)
		}
	}
}

// notes writes down what the user has said and what everybody has chosen, after somebody did something with an item.
func (l *ledger) notes(is rows) {
	for id, i := range is {
		text, known := l.words[id]
		if known && !i.left && (i.back || id == l.changed) { // it can be what they closed one with
			for q := range l.sentences {
				l.sentences[q] = slices.DeleteFunc(l.sentences[q], func(s string) bool { return s == text })
			}
		}
		switch {
		case i.left:
		case i.back:
			delete(l.words, id)
		case known && id == l.changed, !known && l.said(is, i) != 0:
			l.words[id] = l.handed[id]
		}
		if _, known := l.chosen[id]; i.asks && (i.closed == 0 || !known) {
			l.chosen[id] = is.counts(i)
		}
	}
}

// storesAlways is how many of these stores there are however long they take.
const storesAlways = 4

// everybody does anything at all: work, questions, documents, messages, moves and answers in any order, with a clock that
// jumps.
type everybody struct {
	*cast
	*rand.Rand
	*ledger
	all []int64
	log []string
}

func (p *everybody) one(is func(row) bool) int64 {
	var fit []int64
	for _, id := range p.all {
		if i, there := p.was[id]; there && is(i) {
			fit = append(fit, id)
		}
	}
	if len(fit) == 0 {
		return p.all[p.IntN(len(p.all))]
	}
	return fit[p.IntN(len(fit))]
}

func (p *everybody) where(names []string) store.Where {
	switch p.IntN(9) {
	case 0:
		return store.Where{Path: "/workspace/x/" + names[0]}
	case 1:
		return store.Where{To: names[1:2]}
	case 2:
		return store.Where{Everyone: true}
	}
	if p.IntN(3) == 0 {
		return in(p.all[len(p.all)-1])
	}
	return in(p.one(func(i row) bool { return !i.left }))
}

// before is a day on which something was done that is brought over now.
func (p *everybody) before() time.Time { return p.now().Add(-time.Duration(1+p.IntN(80)) * day) }

// brought is a part of a plan from elsewhere.
func (p *everybody) brought(word, in, text string) store.Piece {
	b := store.Piece{Word: word, In: in, Title: "title " + text, Text: text}
	switch p.IntN(6) {
	case 0:
		b.Document = true
	case 1:
	case 2:
		b.State = rule.StateOpen
	case 3:
		b.State, b.Result, b.At = rule.StateDropped, "dropped "+text, p.before()
	default:
		b.State, b.Result, b.At = rule.StateDone, "done "+text, p.before()
	}
	return b
}

func (p *everybody) kind(n *store.New) {
	switch p.IntN(9) {
	case 0, 1:
		n.State = rule.StateOpen
	case 2:
		n.State = []rule.State{rule.StateOpen, rule.StateIdea}[p.IntN(2)]
	case 3:
		n.Document = true
	case 4:
		n.Ask = &store.Ask{Who: []string{"user"}}
		if p.IntN(2) == 0 {
			n.Ask.Choices = []string{"yes", "no"}
		}
	case 5:
		n.Ask = &store.Ask{Who: []string{"all"}, Closes: time.Duration(1+p.IntN(5)) * day}
		if p.IntN(2) == 0 {
			n.Ask.Choices = []string{"yes", "no"}
		}
	case 6:
		if n.State = []rule.State{rule.StateOpen, ""}[p.IntN(2)]; p.IntN(2) == 0 {
			n.Inside = append(n.Inside, p.brought("one", "", n.Text+", one"), p.brought("two", []string{"", "one"}[p.IntN(2)], n.Text+", two"))
		} else {
			n.Inside = []store.Piece{{Word: "one", Title: "title " + n.Text, State: rule.StateDone, At: p.before(), Result: "done"}}
		}
	case 7:
		if n.Where.Inside == 0 {
			n.Keep = []time.Duration{time.Hour, 10 * day}[p.IntN(2)]
		}
	}
}

// step does one thing as somebody, and says what. What is refused changes nothing.
func (p *everybody) step() string {
	p.forward(time.Millisecond)
	p.was, p.changed = p.is, 0
	names := []string{"ann", "eve", "joe"}
	p.Shuffle(3, func(a, b int) { names[a], names[b] = names[b], names[a] })
	who := names[0]
	if p.IntN(5) == 0 {
		who = "user"
	}
	by, ctx, text := p.by(who), p.t.Context(), fmt.Sprintf("text %d", len(p.log))
	id := p.one(func(i row) bool { return !i.left || p.IntN(20) == 0 })
	unfinished := func(i row) bool { return i.unfinished() && i.work() }
	open := func(i row) bool { return i.asks && i.closed == 0 }
	var err error
	var got store.Posted
	what, said := "", true // said: it is a word in its root
	switch n := p.IntN(100); {
	case n < 22:
		new := store.New{By: by, Title: "title " + text, Text: text, Where: p.where(names)}
		p.kind(&new)
		what, id = fmt.Sprintf("posts %+v", new), 0
		if new.Ask != nil {
			what += fmt.Sprintf(" asking %+v", *new.Ask)
		}
		if got, err = p.Post(ctx, new); err == nil && who == "user" {
			p.handed[got.Item.ID] = text
			for i := range new.Inside {
				p.handed[got.Numbers[new.Inside[i].Word]] = new.Inside[i].Text
			}
		}
	case n < 38:
		id = p.one(open)
		if p.IntN(4) == 0 { // to an answer in it, or to something else there
			id = p.one(func(i row) bool { return p.was.above(i, open) })
		}
		if who != "user" && p.IntN(3) == 0 {
			who, by = "user", p.by("user")
		}
		r := store.Reply{By: by, To: id, Text: text}
		if p.IntN(2) == 0 {
			r.Choice = []string{"yes", "no"}[p.IntN(2)]
		}
		if got, err = p.Reply(ctx, r); err != nil && r.Choice != "" {
			r.Choice = ""
			got, err = p.Reply(ctx, r)
		}
		if err == nil && who == "user" {
			p.handed[got.Item.ID] = strings.TrimSpace(r.Choice + "\n\n" + text) // "the text of the answer begins with it"
		}
		what = fmt.Sprintf("says %q to %d", strings.TrimSpace(r.Choice+" "+r.Text), id)
	case n < 58:
		id = p.one(unfinished)
		switch p.IntN(6) {
		case 0:
			id = p.one(open)
			who, by = "user", p.by("user")
		case 1: // or say what came of one that is closed
			id = p.one(func(i row) bool { return i.asks && !i.left })
			by.Agent = p.was[id].author
		}
		what = fmt.Sprintf("finishes %d", id)
		got, err = p.Done(ctx, store.Hand{By: by, Item: id, Result: "done " + text})
		if err == nil && by.Agent == rule.User && p.was[id].asks {
			p.sentences[id] = append(p.sentences[id], "done "+text)
			if p.was[id].author != rule.User { // it is an answer of theirs then
				p.handed[get[int64](p.home, "select max(id) from items")] = "done " + text
			}
		}
	case n < 65:
		if p.IntN(3) == 0 { // what somebody has written just now
			id = p.all[len(p.all)-1]
			by.Agent = p.was[id].author
		}
		what = fmt.Sprintf("drops %d", id)
		got, err = p.Drop(ctx, by, id, "dropped "+text)
	case n < 69:
		said = p.was[id].owner != by.Agent || p.was[id].state.Finished()
		what = fmt.Sprintf("takes %d", id)
		got, err = p.Take(ctx, store.Hand{By: by, Item: id})
	case n < 72: // the user gives on what is theirs
		id = p.one(func(i row) bool { return i.document && i.owner == rule.User })
		said, by.Agent = p.was[id].owner != p.id[names[1]], rule.User
		what = fmt.Sprintf("gives %d to %s", id, names[1])
		got, err = p.Give(ctx, store.Hand{By: by, Item: id, To: names[1]})
	case n < 76:
		switch p.IntN(4) {
		case 0, 1: // an answer, or what lies in a question
			id = p.one(func(i row) bool { return i.answers != 0 || p.was.above(i, open) })
		case 2: // out of what would end otherwise
			id = p.one(func(i row) bool {
				root := p.was[i.root]
				return i.parent != 0 && root.work() && !root.unfinished() && !root.left
			})
		}
		by.Agent = p.was[id].author
		e := store.Edit{By: by, Item: id, To: store.Spot{Item: p.one(func(i row) bool { return !i.left })}}
		if p.IntN(3) == 0 {
			e.To = store.Spot{Path: "/workspace/x"}
		}
		said = p.was[id].parent != e.To.Item || p.was[id].path != e.To.Path
		what = fmt.Sprintf("moves %d to %+v", id, e.To)
		got, err = p.Change(ctx, e)
	case n < 81:
		switch p.IntN(4) {
		case 0:
			id = p.all[len(p.all)-1-p.IntN(min(3, len(p.all)))]
		case 1, 2: // what the user wrote, which is work or a document
			id = p.one(func(i row) bool {
				_, wrote := p.handed[i.id]
				return wrote && (i.unfinished() || i.document && i.state == "") && (p.IntN(2) == 0 || p.said(p.was, i) != 0)
			})
		default: // the same of anybody
			id = p.one(func(i row) bool { return i.unfinished() || i.document })
		}
		switch p.IntN(4) {
		case 0:
			by.Agent = rule.User
		case 1:
			by.Agent = p.was[id].owner
		case 2:
			by.Agent = p.was[id].author
		}
		new := "in other words, " + text
		if begins(p.was[id].text) != "" { // only a choice reads as one
			new = "no\n\n" + new
		}
		what = fmt.Sprintf("writes %q in %d", new, id)
		got, err = p.Change(ctx, store.Edit{By: by, Item: id, Text: &new})
		if err == nil && by.Agent == rule.User {
			p.handed[id], p.changed = new, id
		}
	case n < 83:
		id = p.one(func(i row) bool { return i.answers != 0 && i.state == "" && !i.back && !i.left })
		by.Agent = p.was[id].author
		what, said = fmt.Sprintf("makes work of %d", id), false
		got, err = p.Change(ctx, store.Edit{By: by, Item: id, State: rule.StateOpen, Title: new("title " + text)})
	case n < 85:
		id = p.one(unfinished)
		what, said = fmt.Sprintf("changes what %d needs", id), false
		got, err = p.Change(ctx, store.Edit{By: by, Item: id, Needs: whole(p.one(func(i row) bool { return i.line() || i.asks }))})
	case n < 88:
		if p.IntN(3) > 0 { // what would end otherwise
			id = p.one(func(i row) bool { return i.parent == 0 && i.work() && !i.unfinished() && !i.left })
		}
		what, said = fmt.Sprintf("opens %d", id), false
		if _, err = p.Show(ctx, by, id, store.Part{}); err == nil {
			p.opened[p.was[id].root] = p.now().UnixMilli()
		}
	case n < 90:
		for _, name := range names {
			p.read(name)
		}
		what = "and the others read their inbox"
	default:
		pass := []time.Duration{time.Hour, 2 * day, 3 * day, 3 * day, 9 * day, 9 * day, 11 * day, 14 * day, 14 * day, 100 * day, 365 * day}[p.IntN(11)]
		what = fmt.Sprintf("waits %v", pass)
		p.forward(pass)
		p.put("update agents set ends_at = ? where ended_at is null", p.now().Add(1000*day).UnixMilli())
	}
	if e, no := errors.AsType[*store.Error](err); no {
		what, p.changed = what+": "+string(e.Code), 0
	} else if err != nil {
		p.t.Fatalf("%s %s: %v\n%s", who, what, err, strings.Join(p.log, "\n"))
	} else if got.Item.ID != 0 {
		if at := p.now().UnixMilli(); said {
			p.touched[p.was[id].root], p.touched[got.Item.Root] = at, at
		}
		if _, was := p.was[got.Item.ID]; !was {
			what += fmt.Sprintf(": %d", got.Item.ID)
		}
	}
	for name, id := range p.id { // the one who wrote it, more often than not
		if id == by.Agent {
			who = name
		}
	}
	return who + " " + what
}

// sweeps lets the clock run, and holds what it did to the design.
func (p *everybody) sweeps() []string {
	p.t.Helper()
	ok(p.t, p.Due(p.t.Context()))
	p.was, p.unheard = p.rows(), map[int64]bool{}
	p.notes(p.was)
	for _, root := range p.unreadRoots() {
		p.unheard[root] = true
	}
	_, err := p.Sweep(p.t.Context())
	ok(p.t, err)
	p.is, p.at = p.rows(), p.now().UnixMilli()
	p.all = slices.Sorted(maps.Keys(p.is))
	wrong := p.wrong()
	if len(p.all) == 0 {
		p.all = append(p.all, p.post("ann", atX, "").Item.ID)
		p.is = p.rows()
	}
	return wrong
}

func (p *everybody) unreadRoots() (all []int64) {
	p.t.Helper()
	ok(p.t, p.DB().Read(p.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (id int64, err error) { err = r.Scan(&id); return id, err }, `select distinct r.id from news n join items i on i.id = n.item join items r on r.id = i.root
			where n.printed_at is null and r.path is null and r.everyone = 0 and (n.agent = r.author or exists(select 1 from receivers v where v.item = r.id and v.agent = n.agent))`)
		return err
	}))
	return all
}

// hidden: "nobody finds a line of a root they could not read", by no way, and no count says that there is one. One agent looks
// each time.
func (p *everybody) hidden() (wrong []string) {
	p.t.Helper()
	ctx := p.t.Context()
	name := []string{"ann", "eve", "joe"}[p.IntN(3)]
	me := p.id[name]
	reads := func(i row) bool {
		root := p.is[i.root]
		var some []int64
		ok(p.t, json.Unmarshal([]byte(root.readers), &some))
		return root.path != "" || root.everyone || root.author == me || slices.Contains(some, me)
	}
	some := slices.Sorted(maps.Keys(p.is))
	p.Shuffle(len(some), func(a, b int) { some[a], some[b] = some[b], some[a] })
	for _, id := range some[:min(len(some), 15)] {
		i := p.is[id]
		_, err := p.Look(ctx, p.by(name), id, store.Part{})
		if e, no := errors.AsType[*store.Error](err); (no && e.Code == store.NoItem) == reads(i) {
			wrong = append(wrong, fmt.Sprintf("%s opens %d: %v, and can read it: %t", name, id, err, reads(i)))
		}
	}
	for list, which := range map[string]store.Which{"at the path": {At: "/workspace"}, "with everyone": {Everyone: true}, "with ann": {With: "ann"}, "with eve": {With: "eve"}, "with joe": {With: "joe"}, "by eve": {By: "eve"}, "by the user": {By: "user"}} {
		want := map[int64]bool{}
		for id, i := range p.is {
			root := p.is[i.root]
			var some []int64
			ok(p.t, json.Unmarshal([]byte(root.readers), &some))
			lies := which.At != "" && root.path != "" || which.Everyone && root.everyone || which.With != "" && slices.Contains(some, p.id[which.With]) || which.By != "" && i.author == p.id[which.By]
			if i.left && i.line() && lies && reads(i) {
				want[id] = true
			}
		}
		l, err := p.List(ctx, me, which, store.Page{Limit: 200})
		ok(p.t, err)
		if l.Left != len(want) || slices.ContainsFunc(l.Items, func(i store.Item) bool { return i.Left }) {
			wrong = append(wrong, fmt.Sprintf("%s: the list %s says that %d are left, want %d, or has one", name, list, l.Left, len(want)))
		}
		for _, find := range []string{"", "t"} {
			which.Left, which.Find = find == "", find
			l, err = p.List(ctx, me, which, store.Page{Limit: 200})
			ok(p.t, err)
			for _, i := range l.Items {
				if !reads(p.is[i.ID]) || find == "" && !want[i.ID] {
					wrong = append(wrong, fmt.Sprintf("%s finds %d %s, looking for %q", name, i.ID, list, find))
				}
			}
			if find == "" && l.Total != len(want) {
				wrong = append(wrong, fmt.Sprintf("%s: %d are left %s, want %d", name, l.Total, list, len(want)))
			}
		}
	}
	return wrong
}

// Whatever everybody does: after each sweep nothing is gone that somebody still needs, see [ledger], and nobody finds a line of
// a root they could not read.
// GRELOT_ROOTS says how many of these stores there are.
func TestLeft_random(t *testing.T) {
	t.Parallel()
	stores, long := asked("GRELOT_ROOTS", 6)
	var lines atomic.Int64
	t.Cleanup(func() {
		if lines.Load() == 0 && !t.Failed() {
			t.Error("no work has ended in any of them, so nothing was asked")
		}
	})
	began := sync.OnceValue(time.Now)
	for seed := range uint64(stores) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			if !long && seed >= storesAlways && time.Since(began()) > treesLast {
				t.Skip("the time for this test is over")
			}
			p := &everybody{cast: newCast(t), Rand: rand.New(rand.NewPCG(seed, 2)), ledger: &ledger{
				opened: map[int64]int64{}, touched: map[int64]int64{}, over: map[int64]int64{}, handed: map[int64]string{}, words: map[int64]string{}, sentences: map[int64][]string{}, chosen: map[int64]string{},
			}}
			p.put("update agents set ends_at = ?", p.now().Add(1000*day).UnixMilli())
			p.older = func(id int64) bool {
				return slices.ContainsFunc(p.versions("user", id), func(v store.Version) bool {
					s, err := p.Look(t.Context(), p.by("user"), id, store.Part{Then: v.Saved}) // to open it would move the end
					ok(t, err)
					return s.Item.Text == p.handed[id]
				})
			}
			// The user has written a document into a question to them, and eve has it now.
			root := p.task("ann", atX)
			q := p.ask("ann", in(root), store.Ask{Who: []string{"user"}}).ID
			d := p.document("user", in(q), "text of the user").ID
			p.hand("user", d, "eve")
			p.handed[d], p.words[d] = "text of the user", "text of the user"
			p.all = []int64{root, q, d, p.post("ann", toEve, "text").Item.ID}
			p.is = p.rows()
			for n := range 120 {
				p.log = append(p.log, p.step())
				wrong := append(p.sweeps(), p.forest().wrong()...)
				if n%40 == 39 {
					wrong = append(wrong, p.hidden()...)
				}
				if len(wrong) > 0 {
					t.Fatalf("seed %d:\n%s\nand then:\n%s", seed, strings.Join(p.log, "\n"), strings.Join(wrong, "\n"))
				}
				for _, i := range p.is {
					if i.left && !p.was[i.id].left && i.line() {
						lines.Add(1)
					}
				}
			}
		})
	}
}
