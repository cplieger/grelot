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
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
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

// question is the one to the user in which this lies and holds a word of theirs, 0 for anything else, whoever made the item: the one that it answers, or else the nearest one that it lies in.
func (l *ledger) question(all rows, i row) (in int64) {
	if l.spoke(i) {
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
	book
	k       rule.Keeping    // how long things stay
	grace   map[int64]grace // of each root that was there when somebody last made one of the times shorter
	was, is rows
	at      int64            // when it was
	opened  map[int64]int64  // when somebody last opened a root
	touched map[int64]int64  // when somebody last said something in it, or moved, finished or dropped something
	unheard map[int64]bool   // the roots that somebody has still to read something in
	over    map[int64]int64  // when a root ended
	chosen  map[int64]string // what the answers to a question come to, for one that is closed as it was then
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
	l.choices(says)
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
	if l.at < l.end(root.id, last, lasts) {
		says(root, "it ended %v after the last that anybody did in it, and it had %v", time.Duration(l.at-last)*time.Millisecond, time.Duration(lasts)*time.Millisecond)
	}
	if !slices.ContainsFunc(all, func(i row) bool { return i.work() }) && l.unheard[root.id] {
		says(root, "it ended, and somebody it is private to has not read it")
	}
}

// lasts is when somebody last did something in a root, and how long it stays after that.
func (l *ledger) lasts(root row, all []row) (last, lasts int64) {
	days := l.k.Message.Milliseconds()
	if root.everyone {
		days = l.k.Everyone.Milliseconds()
	}
	last, lasts = l.touched[root.id], cmp.Or(root.keep, days)
	works := slices.ContainsFunc(all, func(i row) bool { return i.work() })
	for _, i := range all {
		last = max(last, i.created, i.closed)
		if i.document && !works { // "until then `take` brings it back"
			lasts = max(lasts, l.k.Message.Milliseconds())
		}
		if works {
			last, lasts = max(last, i.finished, l.opened[root.id]), l.k.Work.Milliseconds()
		}
	}
	return last, lasts
}

// grace is what a root was promised by a save: it stays until then, unless somebody does something in it that begins its time anew.
type grace struct{ until, last int64 }

// end is when a root is over after so long, 0 for never.
func (l *ledger) end(root, last, lasts int64) int64 {
	if lasts == 0 {
		return math.MaxInt64
	}
	if g, promised := l.grace[root]; promised && g.last == last {
		return max(last+lasts, g.until)
	}
	return last + lasts
}

func (l *ledger) mustEnd(root row, all []row) bool {
	for _, i := range all {
		if i.unfinished() || i.document && i.state == "" && !l.was.above(i, func(up row) bool { return up.work() }) {
			return false
		}
	}
	last, lasts := l.lasts(root, all)
	return l.at >= l.end(root.id, last, lasts) && !l.unheard[root.id]
}

// leaves asks of all that was in a root that has ended whether each finished piece of work and each question to the user is
// there as a line, with what the user wrote in it, and nothing else.
func (l *ledger) leaves(root row, all []row, says func(row, string, ...any)) {
	lines := 0
	for _, i := range all {
		is, there := l.is[i.id]
		want := i
		want.left, want.answers, want.keep = true, 0, 0
		q := l.question(l.was, i)
		l.stays[i.id] = q != 0
		switch {
		case i.line():
			lines++
			if want.parent = root.id; i.id == root.id {
				want.parent = 0
			}
			if q != 0 {
				want.parent, want.answers = q, q
			} else if !i.asks {
				want.text = ""
			}
		case q != 0:
			want.parent, want.answers, want.by, want.chosen = q, q, 0, ""
			want.document, want.asks, want.state, want.result, want.owner, want.finished = false, false, "", "", 0, 0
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
	over := l.at >= l.end(root.id, l.over[root.id], l.k.Left.Milliseconds())
	for _, i := range all {
		if is, there := l.is[i.id]; there == over {
			says(i, "the year of what is left is over: %t, and it is there: %t", over, there)
		} else if there && is != i {
			says(i, "it was %+v, and is %+v", i, is)
		}
	}
}

// choices asks whether what everybody chose is what counts.
func (l *ledger) choices(says func(row, string, ...any)) {
	for id, want := range l.chosen {
		if q, there := l.is[id]; there && q.asks && q.chosen != want {
			says(q, "the answers that everybody reads come to %q, and %q counts", want, q.chosen)
		}
	}
}

// notes writes down what everybody has chosen, after somebody did something with an item.
func (l *ledger) notes(is rows) {
	for id, i := range is {
		if _, known := l.chosen[id]; i.asks && (i.closed == 0 || !known) {
			l.chosen[id] = is.counts(i)
		}
	}
}

// storesAlways is how many of these stores there are however long they take.
const storesAlways = 2

// everybody does anything at all: work, questions, documents, messages, moves and answers in any order, with a clock that
// jumps.
type everybody struct {
	*cast
	*rand.Rand
	*ledger
	all   []int64
	log   []string
	night string // the last one
	back  int64  // when a backup came back, and off is how old it was
	off   int64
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
	p.was = p.is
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
	var what string
	said := true // it is a word in its root
	switch n := p.IntN(100); {
	case n < 22:
		new := store.New{By: by, Title: "title " + text, Text: text, Where: p.where(names)}
		p.kind(&new)
		if theirs := p.one(func(i row) bool { return i.asks && i.toUser && i.closed == 0 }); p.IntN(8) == 0 { // the user asks the others in a question to them
			who, by = "user", p.by("user")
			new = store.New{By: by, Title: new.Title, Text: text, Where: in(theirs), Ask: &store.Ask{Who: []string{"ann", "eve"}, Choices: []string{"yes", "no"}}}
		}
		what, id = fmt.Sprintf("posts %+v", new), 0
		if new.Ask != nil {
			what += fmt.Sprintf(" asking %+v", *new.Ask)
		}
		if got, err = p.Post(ctx, new); err == nil {
			p.wrote(got.Item.ID, by.Agent, new.Title, new.Text, false)
			p.ballots[got.Item.ID] = new.Ask != nil && new.Ask.Choices != nil
			for _, i := range new.Inside {
				part := got.Numbers[i.Word]
				if p.wrote(part, by.Agent, i.Title, i.Text, false); who == "user" && i.Result != "" {
					p.said[part] = append(p.said[part], i.Result)
				}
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
		if err == nil {
			p.wrote(got.Item.ID, by.Agent, "", strings.TrimSpace(r.Choice+"\n\n"+text), false) // "the text of the answer begins with it"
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
		switch q := p.was[id]; {
		case err != nil || by.Agent != rule.User:
		case q.asks && q.author != rule.User: // it is an answer of theirs then
			p.wrote(get[int64](p.home, "select max(id) from items"), rule.User, "", "done "+text, false)
		default:
			p.said[id] = append(p.said[id], "done "+text)
		}
	case n < 65:
		if p.IntN(3) == 0 { // what somebody has written just now
			id = p.all[len(p.all)-1]
			by.Agent = p.was[id].author
		} else if p.IntN(4) == 0 {
			id, by.Agent = p.one(open), rule.User
		}
		what = fmt.Sprintf("drops %d", id)
		if got, err = p.Drop(ctx, by, id, "dropped "+text); err == nil && by.Agent == rule.User {
			p.dropped(id, "dropped "+text)
		}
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
				return p.spoke(i) && (i.unfinished() || i.document && i.state == "") && (p.IntN(2) == 0 || p.question(p.was, i) != 0)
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
		e, was := store.Edit{By: by, Item: id, Text: &new}, p.was[id]
		keeps := was.work() || was.document
		title, words := was.title, new
		if keeps && p.IntN(3) == 0 {
			e.Title, e.Text, title, words = &new, nil, new, was.text
		}
		e.Forget = keeps && p.IntN(5) == 0
		what = fmt.Sprintf("writes %q, %q in %d, and deletes what was before: %t", title, words, id, e.Forget)
		if got, err = p.Change(ctx, e); err == nil {
			p.wrote(id, by.Agent, title, words, keeps)
		}
		if err == nil && e.Forget {
			p.forgot(id, by.Agent)
		}
	case n < 83:
		id = p.one(func(i row) bool {
			return (i.answers != 0 || i.author == rule.User) && i.state == "" && !i.back && !i.left && !i.asks && !i.document
		})
		by.Agent = p.was[id].author
		e, words := store.Edit{By: by, Item: id, State: rule.StateOpen, Title: new("title " + text)}, p.was[id].text
		if p.IntN(2) == 0 {
			words = "in other words, " + text
			e.Text = &words
		}
		what, said = fmt.Sprintf("makes work of %d, which says %q", id, words), false
		if got, err = p.Change(ctx, e); err == nil {
			p.wrote(id, by.Agent, *e.Title, words, true)
		}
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
			p.opened[p.was[id].root] = p.model(p.now().UnixMilli())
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
		what += ": " + string(e.Code)
	} else if err != nil {
		p.t.Fatalf("%s %s: %v\n%s", who, what, err, strings.Join(p.log, "\n"))
	} else if got.Item.ID != 0 {
		if at := p.model(p.now().UnixMilli()); said {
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

// sweeps lets the clock run, and holds what it did, and what the step before it did, to the design. all says to ask for every word
// of the user, and not only where something has happened.
func (p *everybody) sweeps(all bool) []string {
	p.t.Helper()
	before, today := p.was, p.now().Format(time.DateOnly)
	night := today != p.night
	ok(p.t, p.Due(p.t.Context()))
	if night {
		_, err := p.Night(p.t.Context())
		ok(p.t, err)
	}
	p.night = today
	p.was, p.unheard = p.rows(), map[int64]bool{}
	p.notes(p.was)
	for _, root := range p.unreadRoots() {
		p.unheard[root] = true
	}
	_, err := p.Sweep(p.t.Context())
	ok(p.t, err)
	p.is, p.at = p.rows(), p.model(p.now().UnixMilli())
	p.all = slices.Sorted(maps.Keys(p.is))
	wrong := append(p.wrong(), p.kept(before, night, all)...)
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
			which.Left, which.Find = find == "", nil
			if find != "" {
				which.Find = []string{find}
			}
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

// newEverybody begins with what a random walk comes to seldom.
func newEverybody(t *testing.T, random *rand.Rand) *everybody {
	t.Helper()
	p := &everybody{cast: newCast(t), Rand: random, ledger: &ledger{
		k: rule.Default, opened: map[int64]int64{}, touched: map[int64]int64{}, over: map[int64]int64{}, chosen: map[int64]string{}, book: newBook(),
	}}
	p.put("update agents set ends_at = ?", p.now().Add(1000*day).UnixMilli())
	// In a question to the user lie a document that they wrote and eve has now, and a task that they finished and eve once more.
	root := p.task("ann", atX)
	q := p.ask("ann", in(root), store.Ask{Who: []string{"user"}}).ID
	d := p.document("user", in(q), "text of the user").ID
	p.hand("user", d, "eve")
	done := p.task("ann", in(q))
	for _, h := range []store.Hand{{By: p.by("user"), Result: "it was enough"}, {By: p.by("eve"), Result: "it is more now"}} {
		h.Item = done
		_, err := p.Take(t.Context(), h)
		ok(t, err)
		_, err = p.Done(t.Context(), h)
		ok(t, err)
	}
	p.said[done] = []string{"it was enough"}
	p.all = []int64{root, q, d, done, p.post("ann", toEve, "text").Item.ID}
	p.is = p.rows()
	for id, i := range p.is {
		p.wrote(id, i.author, i.title, i.text, false)
	}
	return p
}

// model is a time as the ledger counts it: without the time that the server was off before a backup came back, by which every
// deadline has moved.
func (p *everybody) model(ms int64) int64 {
	if p.back != 0 && ms >= p.back {
		return ms - p.off
	}
	return ms
}

func (p *everybody) rows() rows {
	p.t.Helper()
	all := p.home.rows()
	for id, i := range all {
		i.created, i.finished, i.closed = p.model(i.created), p.model(i.finished), p.model(i.closed)
		all[id] = i
	}
	return all
}

// sets has things stay as long as some person wants, and says it.
func (p *everybody) sets() string {
	p.t.Helper()
	k := store.NewSettings().Keeping.Default()
	for _, x := range []struct {
		is     *int64
		lo, hi int64
	}{{(*int64)(&k.MessageDays), 1, 365}, {(*int64)(&k.EveryoneDays), 1, 365}, {(*int64)(&k.WorkDays), 1, 365}, {(*int64)(&k.RecordDays.V), 30, 3650}, {(*int64)(&k.VersionDays), 1, 365}, {(*int64)(&k.NameHours), 2, 720}} {
		*x.is = []int64{x.lo, x.hi, *x.is, x.lo + p.Int64N(20)}[p.IntN(4)]
	}
	if p.IntN(4) == 0 {
		k.RecordDays = httpwire.Null[store.RecordDays]{}
	}
	p.keeps(k)
	before := p.k
	p.k = k.Rule(nil)
	for _, t := range [][2]time.Duration{{p.k.Message, before.Message}, {p.k.Everyone, before.Everyone}, {p.k.Work, before.Work}, {p.k.Left, before.Left}, {p.k.Version, before.Version}, {p.k.Name, before.Name}} {
		if t[0] == 0 || t[1] != 0 && t[0] >= t[1] {
			continue
		}
		p.grace = map[int64]grace{}
		in := map[int64][]row{}
		for _, i := range p.is {
			in[i.root] = append(in[i.root], i)
		}
		for id, all := range in {
			last, _ := p.ledger.lasts(p.is[id], all)
			if p.is[id].left {
				last = p.over[id]
			}
			p.grace[id] = grace{p.model(p.now().UnixMilli()) + inDays, last}
		}
		break
	}
	p.put("update agents set ends_at = ? where ended_at is null", p.now().Add(1000*day).UnixMilli())
	return fmt.Sprintf("the user sets %+v", k)
}

// putBack brings back what there is now as a backup, three weeks later.
func (p *everybody) putBack() string {
	p.t.Helper()
	const off = 21 * day
	name, _ := p.backup(backup.ByHand)
	p.clock.forward(off)
	p.restore(name)
	p.back, p.off = p.now().UnixMilli(), off.Milliseconds()
	return "and a backup of now comes back three weeks later"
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
			p := newEverybody(t, rand.New(rand.NewPCG(seed, 2)))
			for n := range 80 {
				if n%20 == 10 {
					p.log = append(p.log, p.sets())
				}
				if n == 60 {
					p.log = append(p.log, p.putBack())
				}
				p.log = append(p.log, p.step())
				wrong := append(p.sweeps(n%40 == 39), p.forest().wrong()...)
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
