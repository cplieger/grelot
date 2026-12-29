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
	readers                   string // the certain agents of its root
}

type rows map[int64]row

func (h *home) rows() rows {
	h.t.Helper()
	all := rows{}
	ok(h.t, h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var i row
			err := r.Scan(&i.id, &i.root, &i.parent, &i.answers, &i.path, &i.everyone, &i.author, &i.owner, &i.by, &i.document, &i.asks, &i.toUser, &i.left, &i.back, &i.state,
				&i.title, &i.text, &i.result, &i.created, &i.finished, &i.closed, &i.readers)
			all[i.id] = i
			return err
		}, `select i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), coalesce(i.path, ''), i.everyone, i.author, coalesce(i.owner, 0),
				coalesce((select who from moves m where m.item = i.id order by id desc limit 1), 0), i.document, i.asks, exists(select 1 from asked a where a.item = i.id and a.who = 1),
				i.left_over, i.taken_back_at is not null, coalesce(i.state, ''), i.title, i.text, coalesce(i.result, ''), i.created_at, coalesce(i.finished_at, 0), coalesce(i.closed_at, 0),
				(select json_group_array(agent) from receivers v where v.item = i.root)
			from items i`)
	}))
	return all
}

func (i *row) work() bool { return i.state != "" && !i.document }
func (i *row) unfinished() bool {
	return i.state == rule.StateIdea || i.state == rule.StateOpen || i.asks && i.closed == 0
}

// line says of something in a root that ends whether one line is left of it: "each finished or dropped piece of work", and
// "each question to the user".
func (i *row) line() bool { return i.work() || i.asks && i.toUser }

// said is the question to the user that they have said this in, 0 for anything else: "every reply of the user in it".
func (all rows) said(i row) int64 {
	if i.author != rule.User || i.back || i.line() {
		return 0
	}
	in := func(id int64) bool { q := all[id]; return q.root == i.root && q.asks && q.toUser }
	if in(i.answers) {
		return i.answers
	}
	for id := i.parent; id != 0; id = all[id].parent {
		if in(id) {
			return id
		}
	}
	return 0
}

// day is what the year of a line is counted from.
func (all rows) day(i row) int64 {
	if !i.asks {
		return i.finished
	}
	last := int64(0)
	for _, w := range all {
		if all.said(w) == i.id {
			last = max(last, w.created)
		}
	}
	return cmp.Or(last, i.closed)
}

const inDays = int64(day / time.Millisecond)

// ledger holds what a sweep did to what was there before.
type ledger struct {
	was, is rows
	at      int64           // when it was
	opened  map[int64]int64 // when somebody last opened a root
	touched map[int64]int64 // when somebody last did something in it
	unheard map[int64]bool  // the roots that somebody has still to read something in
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
			l.lines(all, says)
		case !l.is[id].left && len(all) == l.whole(all):
			if l.mustEnd(root, all) {
				says(root, "nothing keeps it, and it is still there")
			}
		default:
			l.mayEnd(root, all, says)
			l.leaves(root, all, says)
		}
	}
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

// mayEnd: "nothing unfinished is gone, no document that was not dropped is gone but with its work item", and nothing before
// its time.
func (l *ledger) mayEnd(root row, all []row, says func(row, string, ...any)) {
	var works, finished, said int64
	for _, i := range all {
		if i.unfinished() {
			says(i, "it was not finished, and it is gone")
		}
		if i.work() {
			works, finished = works+1, max(finished, i.finished)
		}
		said = max(said, i.created, i.closed)
	}
	for _, i := range all {
		if i.document && i.state == "" && (works == 0 || i.id == root.id) {
			says(i, "nobody has dropped it, and it is gone")
		}
	}
	switch {
	case works > 0 && l.at < max(finished, l.opened[root.id])+14*inDays:
		says(root, "it ended before its two weeks were over")
	case works == 0 && l.at < said+3*inDays:
		says(root, "it ended before its three days were over")
	}
}

func (l *ledger) mustEnd(root row, all []row) bool {
	last, lasts := max(l.touched[root.id], l.opened[root.id]), 3*inDays
	for _, i := range all {
		if i.unfinished() || i.document && i.state == "" {
			return false
		}
		if i.work() {
			lasts = 14 * inDays
		}
		last = max(last, i.finished, i.closed, i.created)
	}
	return l.at >= last+lasts && !l.unheard[root.id]
}

// leaves holds what is left of a root that has ended to what was in it.
func (l *ledger) leaves(root row, all []row, says func(row, string, ...any)) {
	lines := 0
	for _, i := range all {
		is, there := l.is[i.id]
		want := i
		want.left, want.answers = true, 0
		switch q := l.was.said(i); {
		case i.line():
			lines++
			if want.parent = root.id; i.id == root.id {
				want.parent = 0
			}
			if !i.asks {
				want.text = ""
			}
		case q != 0:
			want.parent, want.answers, want.by = q, q, 0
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
	} else if there && !root.line() && (is.title+is.text+is.result != "" || is.path != root.path || is.everyone != root.everyone || is.readers != root.readers || is.author != root.author || is.document || is.asks || is.state != "") {
		says(root, "all that is left of it is where it was and who can read it, and not %+v", is)
	}
}

// lines: "a year after its day a line goes, the shell with its last line".
func (l *ledger) lines(all []row, says func(row, string, ...any)) {
	left := 0
	for _, i := range all {
		over := l.at >= l.was.day(i)+365*inDays
		_, there := l.is[i.id]
		if !i.line() {
			continue
		}
		if !over {
			left++
		}
		if there == over && i.id != i.root {
			says(i, "its year is over: %t, and it is there: %t", over, there)
		}
		if !over && there && l.is[i.id] != i {
			says(i, "it was %+v, and is %+v", i, l.is[i.id])
		}
	}
	for _, i := range all {
		_, there := l.is[i.id]
		if line := l.is[i.answers].asks; !i.line() && i.id != i.root && there != line {
			says(i, "the question it answers is there: %t, and it: %t", line, there)
		}
		if i.id == i.root && there != (left > 0) {
			says(i, "%d lines are left in it, and it is there: %t", left, there)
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
	return in(p.one(func(i row) bool { return !i.left }))
}

func (p *everybody) kind(n *store.New) {
	switch p.IntN(7) {
	case 0, 1:
		n.State = rule.StateOpen
	case 2:
		n.State = []rule.State{rule.StateOpen, rule.StateIdea}[p.IntN(2)]
	case 3:
		n.Document = true
	case 4:
		n.Ask = &store.Ask{Who: []string{"user"}}
	case 5:
		n.Ask = &store.Ask{Who: []string{"all"}, Closes: time.Duration(1+p.IntN(5)) * day}
		if p.IntN(2) == 0 {
			n.Ask.Choices = []string{"yes", "no"}
		}
	}
}

// step does one thing as somebody, and says what. What is refused changes nothing.
func (p *everybody) step() string {
	p.forward(time.Millisecond)
	p.was = p.rows()
	names := []string{"ann", "eve", "joe"}
	p.Shuffle(3, func(a, b int) { names[a], names[b] = names[b], names[a] })
	who := names[0]
	if p.IntN(5) == 0 {
		who = "user"
	}
	by, ctx, text := p.by(who), p.t.Context(), fmt.Sprintf("text %d", len(p.log))
	id := p.one(func(i row) bool { return !i.left || p.IntN(20) == 0 })
	unfinished := func(i row) bool { return i.unfinished() && i.work() }
	var err error
	var got store.Posted
	what := ""
	switch n := p.IntN(100); {
	case n < 22:
		new := store.New{By: by, Title: "title " + text, Text: text, Where: p.where(names)}
		p.kind(&new)
		what = fmt.Sprintf("posts %+v", new)
		got, err = p.Post(ctx, new)
	case n < 40:
		id = p.one(func(i row) bool { return i.asks && i.closed == 0 })
		if who != "user" && p.IntN(3) == 0 {
			who, by = "user", p.by("user")
		}
		r := store.Reply{By: by, To: id, Text: text}
		if p.IntN(3) == 0 {
			r.Choice = "yes"
		}
		what = fmt.Sprintf("says %q to %d", r.Text+r.Choice, id)
		got, err = p.Reply(ctx, r)
	case n < 60:
		id = p.one(unfinished)
		if p.IntN(4) == 0 {
			id = p.one(func(i row) bool { return i.asks && i.closed == 0 })
			by = p.by("user")
		}
		what = fmt.Sprintf("finishes %d", id)
		got, err = p.Done(ctx, store.Hand{By: by, Item: id, Result: "done " + text})
	case n < 68:
		what = fmt.Sprintf("drops %d", id)
		got, err = p.Drop(ctx, by, id, "dropped "+text)
	case n < 72:
		what = fmt.Sprintf("takes %d", id)
		got, err = p.Take(ctx, store.Hand{By: by, Item: id})
	case n < 78:
		e := store.Edit{By: by, Item: id, To: store.Spot{Item: p.one(func(i row) bool { return !i.left })}}
		if p.IntN(3) == 0 {
			e.To = store.Spot{Path: "/workspace/x"}
		}
		what = fmt.Sprintf("moves %d to %+v", id, e.To)
		got, err = p.Change(ctx, e)
	case n < 82:
		id = p.one(unfinished)
		what = fmt.Sprintf("changes what %d needs", id)
		got, err = p.Change(ctx, store.Edit{By: by, Item: id, Needs: whole(p.one(func(i row) bool { return i.line() || i.asks }))})
	case n < 86:
		what = fmt.Sprintf("opens %d", id)
		if _, err = p.Show(ctx, by, id, store.Part{}); err == nil {
			p.opened[p.was[id].root] = p.now().UnixMilli()
		}
	case n < 88:
		for _, name := range names {
			p.read(name)
		}
		what = "and the others read their inbox"
	default:
		pass := []time.Duration{time.Hour, day, 3 * day, 3 * day, 14 * day, 14 * day, 14 * day, 100 * day, 365 * day}[p.IntN(9)]
		what = fmt.Sprintf("waits %v", pass)
		p.forward(pass)
		p.put("update agents set ends_at = ? where ended_at is null", p.now().Add(1000*day).UnixMilli())
	}
	if e, no := errors.AsType[*store.Error](err); no {
		what += ": " + string(e.Code)
	} else if err != nil {
		p.t.Fatalf("%s %s: %v\n%s", who, what, err, strings.Join(p.log, "\n"))
	} else if got.Item.ID != 0 {
		p.touched[p.was[id].root], p.touched[got.Item.Root] = p.now().UnixMilli(), p.now().UnixMilli()
		if !slices.Contains(p.all, got.Item.ID) {
			p.all = append(p.all, got.Item.ID)
			what += fmt.Sprintf(": %d", got.Item.ID)
		}
	}
	return who + " " + what
}

// sweeps lets the clock run, and holds what it did to the design.
func (p *everybody) sweeps() []string {
	p.t.Helper()
	ok(p.t, p.Due(p.t.Context()))
	p.was, p.unheard = p.rows(), map[int64]bool{}
	for _, root := range p.unreadRoots() {
		p.unheard[root] = true
	}
	_, err := p.Sweep(p.t.Context())
	ok(p.t, err)
	p.is, p.at = p.rows(), p.now().UnixMilli()
	p.all = slices.Sorted(maps.Keys(p.is))
	if len(p.all) == 0 {
		p.all = append(p.all, p.post("ann", atX, "").Item.ID)
	}
	wrong := p.wrong()
	p.is = p.rows()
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
	for id, i := range p.is {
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

// After each sweep nothing unfinished is gone, no document that was not dropped but with its work item, each finished piece
// of work is there as an item or as a line, no line has a text, and nobody finds a line of a root they could not read.
// GRELOT_ROOTS says how many of these stores there are.
func TestLeft_random(t *testing.T) {
	t.Parallel()
	stores, long := asked("GRELOT_ROOTS", 30)
	began := sync.OnceValue(time.Now)
	for seed := range uint64(stores) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			if !long && seed >= storesAlways && time.Since(began()) > treesLast {
				t.Skip("the time for this test is over")
			}
			p := &everybody{cast: newCast(t), Rand: rand.New(rand.NewPCG(seed, 2)), ledger: &ledger{opened: map[int64]int64{}, touched: map[int64]int64{}}}
			p.put("update agents set ends_at = ?", p.now().Add(1000*day).UnixMilli())
			p.all = []int64{p.task("ann", atX), p.post("ann", toEve, "text").Item.ID}
			ended := 0
			for n := range 120 {
				p.log = append(p.log, p.step())
				wrong := append(p.sweeps(), p.forest().wrong()...)
				if n%15 == 14 {
					wrong = append(wrong, p.hidden()...)
				}
				if len(wrong) > 0 {
					t.Fatalf("seed %d:\n%s\nand then:\n%s", seed, strings.Join(p.log, "\n"), strings.Join(wrong, "\n"))
				}
				for _, i := range p.is {
					if i.left && !p.was[i.id].left && i.line() {
						ended++
					}
				}
			}
			if ended == 0 {
				t.Errorf("seed %d: no work has ended", seed)
			}
		})
	}
}
