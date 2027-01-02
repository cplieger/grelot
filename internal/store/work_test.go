//go:build linux

package store_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func whole(items ...int64) []store.Need {
	needs := []store.Need{}
	for _, id := range items {
		needs = append(needs, store.Need{Item: id})
	}
	return needs
}

// "Work with work inside is finished with the last of it, by itself, and unfinished again with a new one.
// Its owner is told and can add the sentence with `done`. `done` on it before that is refused with the
// numbers that are open."
func TestDone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	c.take("ann", w)
	talk := c.post("eve", in(w), "a remark").Item.ID
	a, b := c.task("ann", in(w)), c.task("ann", in(talk)) // a task in a remark is one of the work as well
	_, err := c.Done(t.Context(), store.Hand{By: c.by("ann"), Item: w, Result: "x"})
	e, no := errors.AsType[*store.Error](err)
	if !no || e.Code != store.StillOpen || !slices.Equal(e.Items, []int64{a, b}) {
		t.Fatalf("with two open tasks in it: %v, want that %d and %d are open", err, a, b)
	}
	c.stands("before", map[int64]rule.State{w: rule.StateTaken, a: rule.StateFree, b: rule.StateFree})
	if p := c.done("eve", a); p.Item.Owner != "eve" || p.Item.Finisher != "eve" || p.Item.Result != "it works" || !p.Item.Finished.Equal(c.now()) || len(p.Finished) != 0 {
		t.Errorf("what nobody had is %+v, and finished %v", p.Item, p.Finished)
	}
	c.forward(time.Hour)
	c.take("joe", b)
	p := c.done("joe", b)
	if !slices.Equal(p.Finished, []int64{w}) || !maps.Equal(said(p).woken, why{"ann": rule.Finishes}) {
		t.Errorf("the last one finishes %v and wakes %+v", p.Finished, said(p).woken)
	}
	i := c.show("eve", w).Item
	if i.State != rule.StateDone || i.Result != "" || i.Finisher != "" || i.Owner != "ann" || !i.Finished.Equal(c.now()) {
		t.Errorf("the work is %+v", i)
	}
	_, err = c.Done(t.Context(), store.Hand{By: c.by("eve"), Item: w, Result: "x"})
	says(t, err, store.NotYours, store.Facts{Name: "ann"})
	c.done("ann", w)
	if i := c.show("eve", w).Item; i.Result != "it works" || i.Finisher != "ann" || i.State != rule.StateDone {
		t.Errorf("with its sentence the work is %+v", i)
	}
	if want := c.now().Add(14 * day); !c.ends(w).Equal(want) {
		t.Errorf("it ends %v, want %v", c.ends(w), want)
	}

	late := c.task("eve", in(w))
	c.stands("with a new task", map[int64]rule.State{w: rule.StateTaken, late: rule.StateFree})
	if e := c.ends(w); !e.IsZero() || c.show("eve", w).Item.Result != "" {
		t.Errorf("open again it ends %v", e)
	}
	if _, err = c.Drop(t.Context(), c.by("eve"), late, "not needed"); err != nil {
		t.Fatal(err)
	}
	c.stands("when that is dropped", map[int64]rule.State{w: rule.StateDone, late: rule.StateDropped})
	c.take("far", a)
	c.stands("when a finished one is taken", map[int64]rule.State{w: rule.StateTaken, a: rule.StateTaken, b: rule.StateDone})

	for name, b := range map[string]struct {
		h    store.Hand
		code errcode.Code
	}{
		"without a sentence": {store.Hand{By: c.by("far"), Item: a}, store.Invalid},
		"of somebody else":   {store.Hand{By: c.by("eve"), Item: a, Result: "x"}, store.NotYours},
		"nor the user":       {store.Hand{By: c.by("user"), Item: a, Result: "x"}, store.NotYours},
		"a message":          {store.Hand{By: c.by("eve"), Item: talk, Result: "x"}, store.NoWork},
		"what is dropped":    {store.Hand{By: c.by("eve"), Item: late, Result: "x"}, store.Dropped},
	} {
		_, err := c.Done(t.Context(), b.h)
		t.Log(name)
		refused(t, err, b.code)
	}
	all := c.task("ann", atX)
	one := c.task("ann", in(all))
	c.Drop(t.Context(), c.by("ann"), one, "") //nolint:errcheck // seen below
	c.stands("with all in it dropped", map[int64]rule.State{all: rule.StateDropped})
	c.sound(t, "all of it")
}

// "`drop` on work with work inside drops what is still open in it, and is refused while somebody else has
// begun something there." "`take` opens again what was done or dropped."
func TestDrop_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	done, open, given, idea := c.task("ann", in(w)), c.task("ann", in(w)), c.task("ann", in(w)), c.asks(store.New{By: c.by("ann"), Where: in(w), Title: "t", State: rule.StateIdea}).Item.ID
	deep := c.task("ann", in(open))
	c.done("eve", done)
	c.hand("ann", given, "joe")
	c.take("joe", deep)
	_, err := c.Drop(t.Context(), c.by("ann"), w, "")
	says(t, err, store.Begun, store.Facts{Name: "joe"})
	c.hand("joe", deep, "")
	c.forward(time.Hour)
	when := c.now()
	p, err := c.Drop(t.Context(), c.by("ann"), w, "nobody wants it")
	ok(t, err)
	if !maps.Equal(said(p).woken, why{"joe": rule.Dropped}) || p.Item.Result != "nobody wants it" || p.Item.Finisher != "ann" || !p.Item.Finished.Equal(when) {
		t.Errorf("dropped it is %+v, and wakes %+v", p.Item, said(p).woken)
	}
	all := map[int64]rule.State{w: rule.StateDropped, open: rule.StateDropped, given: rule.StateDropped, idea: rule.StateDropped, deep: rule.StateDropped, done: rule.StateDone}
	c.stands("dropped", all)
	for name, try := range map[string]func() error{
		"changed": func() error {
			_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: w, Title: new("x")})
			return err
		},
		"moved":   func() error { _, err := c.moved("ann", w, store.Spot{Path: "/workspace/y"}); return err },
		"dropped": func() error { _, err := c.Drop(t.Context(), c.by("ann"), w, ""); return err },
		"given": func() error {
			_, err := c.Give(t.Context(), store.Hand{By: c.by("ann"), Item: w, To: "eve"})
			return err
		},
		"finished": func() error {
			_, err := c.Done(t.Context(), store.Hand{By: c.by("ann"), Item: w, Result: "x"})
			return err
		},
	} {
		if err := try(); err == nil {
			t.Errorf("it can be %s", name)
		} else {
			says(t, err, store.Dropped, store.Facts{Name: "ann", Saved: when})
		}
	}
	c.forward(time.Hour)
	c.take("far", w) // and with it comes back what was dropped with it, as it was, for whoever wants it
	c.stands("brought back", map[int64]rule.State{w: rule.StateTaken, open: rule.StateFree, given: rule.StateFree, idea: rule.StateIdea, deep: rule.StateFree, done: rule.StateDone})
	if i := c.show("ann", given).Item; i.Owner != "" || i.Result != "" {
		t.Errorf("what joe had is %+v", i)
	}
	c.drop("ann", idea)
	c.forward(time.Minute)
	for _, id := range []int64{deep, given} {
		c.done("eve", id)
	}
	c.stands("all finished again", map[int64]rule.State{w: rule.StateDone})
	c.forward(time.Hour)
	_, err = c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: w})
	refused(t, err, store.AllFinished)
	c.sound(t, "all of it")
}

// "`take` on what somebody has is refused with who, since when, and since when nobody can wake them." "On
// work that still waits it makes it yours, not begun. When it can start you are woken, and `take` begins it."
func TestTake_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	needed := c.task("ann", atX)
	id := c.task("ann", atX, needed)
	registered := c.now()
	c.forward(time.Hour)
	if p := c.take("eve", id); p.Item.State != rule.StateWaiting || p.Item.Owner != "eve" {
		t.Errorf("it waits, and taken it is %+v", p.Item)
	}
	_, err := c.Take(t.Context(), store.Hand{By: c.by("joe"), Item: id})
	says(t, err, store.HasOwner, store.Facts{Name: "eve", Since: c.now(), Idle: registered})
	ok(t, c.watched(c.session("eve")))
	_, err = c.Take(t.Context(), store.Hand{By: c.by("far"), Item: id})
	says(t, err, store.HasOwner, store.Facts{Name: "eve", Since: c.now()})
	if p := c.done("joe", needed); !maps.Equal(said(p).woken, why{"eve": rule.NeedDone}) {
		t.Errorf("woken: %+v", said(p).woken)
	}
	reasons := map[int64]rule.Why{}
	for _, e := range c.read("eve").Entries {
		reasons[e.Item.ID] = e.Why
	}
	if want := map[int64]rule.Why{needed: rule.NeedDone, id: rule.Starts}; !maps.Equal(reasons, want) {
		t.Errorf("eve hears %v, want %v", reasons, want)
	}
	c.stands("it can start", map[int64]rule.State{id: rule.StateGiven})
	c.forward(time.Hour)
	c.take("eve", id)
	c.stands("begun", map[int64]rule.State{id: rule.StateTaken})
	c.take("joe", needed)
	c.stands("what it needed is open again", map[int64]rule.State{id: rule.StateTaken, needed: rule.StateTaken})
	c.hand("eve", id, "")
	c.stands("and nobody has begun it any more", map[int64]rule.State{id: rule.StateWaiting})
	c.sound(t, "all of it")

	private := c.task("ann", toEve)
	_, err = c.Take(t.Context(), store.Hand{By: c.by("joe"), Item: private})
	refused(t, err, store.NoItem)
	c.done("eve", private)
	_, err = c.Take(t.Context(), store.Hand{By: c.by("joe"), Item: private})
	refused(t, err, store.NoItem)
}

// "Needed is only work, and never what it lies in or what lies in it." "A circle is refused with the numbers
// along it. It counts through what lies inside too." "Nothing outside can need what is private."
func TestNeeds(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	message, document := c.post("ann", atX, "").Item.ID, c.document("ann", atX, "").ID
	w := c.task("ann", atX)
	a := c.task("ann", in(w))
	b := c.task("ann", in(w), a)
	other := c.task("ann", atX, w)
	inOther := c.task("ann", in(other))
	private, among := c.task("ann", toEve), c.post("eve", store.Where{To: []string{"ann"}}, "").Item.ID
	needs := func(id int64, n ...store.Need) error {
		_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Needs: append([]store.Need{}, n...)})
		return err
	}
	circle := func(err error, want ...int64) {
		t.Helper()
		if e, no := errors.AsType[*store.Error](err); !no || e.Code != store.Circle || !slices.Equal(e.Items, want) {
			t.Errorf("%v, want a circle along %v", err, want)
		}
	}
	circle(needs(a, store.Need{Item: a}), a)
	circle(needs(a, store.Need{Item: b}), a, b, a)
	circle(needs(a, store.Need{Item: w}), a, w, a)
	circle(needs(w, store.Need{Item: a}), w, a, w)
	circle(needs(a, store.Need{Item: other}), a, other, w, a)
	circle(needs(a, store.Need{Item: inOther}), a, inOther, other, w, a)
	c.done("ann", a)
	c.done("ann", b)
	c.take("ann", a)
	circle(needs(a, store.Need{Item: b}), a, b, a) // both would wait for ever once b is opened again as well
	c.done("ann", a)
	c.take("ann", b)
	c.hand("ann", b, "")
	_, err := c.moved("ann", w, store.Spot{Item: other})
	circle(err, w, other, w)
	_, err = c.Post(t.Context(), store.New{By: c.by("ann"), Where: in(w), Title: "t", State: rule.StateOpen, Needs: whole(other)})
	if e, no := errors.AsType[*store.Error](err); !no || e.Code != store.Circle {
		t.Errorf("new work in %d that needs %d: %v", w, other, err)
	}
	field := func(name string, code errcode.Code) store.Facts {
		return store.Facts{Field: "needs[0]" + name, Problem: code}
	}
	for _, bad := range []struct {
		need store.Need
		code errcode.Code
		says store.Facts
	}{
		{store.Need{Item: message}, store.NoWork, field(".item", "")},
		{store.Need{Item: document}, store.NoWork, field(".item", "")},
		{store.Need{Item: 99}, store.NoItem, field(".item", "")},
		{store.Need{Item: private}, store.OtherReaders, field(".item", "")},
		{store.Need{}, store.Invalid, field("", errcode.FieldRequired)},
		{store.Need{Item: a, Words: "x"}, store.Invalid, field("", errcode.FieldDuplicate)},
		{store.Need{Words: "two\nlines"}, store.Invalid, field(".words", errcode.FieldMalformed)},
	} {
		says(t, needs(inOther, bad.need), bad.code, bad.says)
	}
	refused(t, needs(message, store.Need{Item: a}), store.Invalid)
	refused(t, needs(inOther, store.Need{Item: b}, store.Need{Item: b}), store.Invalid)
	inPrivate := c.task("eve", in(among), private, b) // who can read the one can read the other
	c.stands("needs among the same agents", map[int64]rule.State{inPrivate: rule.StateWaiting})

	ok(t, needs(b, store.Need{Words: "the user has decided"}, store.Need{Day: c.now().Add(time.Hour)}))
	i := c.show("eve", b).Item
	if len(i.Needs) != 2 || i.Needs[0].Words != "the user has decided" || !i.Needs[0].Met.IsZero() || !i.Needs[1].Day.Equal(c.now().Add(time.Hour)) || !i.Needs[1].Met.IsZero() {
		t.Errorf("it needs %+v", i.Needs)
	}
	ok(t, needs(b, store.Need{Item: a}, store.Need{Day: c.now()}))
	if i := c.show("eve", b).Item; i.State != rule.StateFree || len(i.Needs) != 2 || i.Needs[0].Title != "a task" || i.Needs[0].State != rule.StateDone || i.Needs[0].Met.IsZero() || i.Needs[1].Met.IsZero() {
		t.Errorf("all is there, and it is %s with %+v", i.State, i.Needs)
	}
	ok(t, needs(b))
	if i := c.show("eve", b).Item; len(i.Needs) != 0 {
		t.Errorf("without needs it needs %+v", i.Needs)
	}
	if i := c.show("eve", inOther).Item; i.State != rule.StateWaiting || i.HeldBy != other {
		t.Errorf("what lies in %d waits because of it: %+v", other, i)
	}
	c.sound(t, "all of it")
}

// "`change --idea` goes only while nobody has begun it." "It is a document or work or a question, never two of
// them." "Work can be changed by its owner and its author, and by anybody while nobody owns it."
func TestChange_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "do this").Item.ID
	c.forward(30 * day)
	c.put("update agents set ends_at = ?", c.now().Add(day).UnixMilli())
	c.edit("ann", store.Edit{Item: id, State: rule.StateOpen, First: new(true)})
	if i := c.show("eve", id).Item; i.State != rule.StateFree || !i.First || i.Text != "do this" || i.ID != id {
		t.Errorf("a message of a month ago is work now: %+v", i)
	}
	c.edit("joe", store.Edit{Item: id, Title: new("another title"), State: rule.StateIdea})
	c.stands("an idea", map[int64]rule.State{id: rule.StateIdea})
	if got := c.next("eve", ""); got != 0 {
		t.Errorf("the idea %d is given out", got)
	}
	_, err := c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: id})
	says(t, err, store.Idea, store.Facts{})
	c.hand("ann", id, "eve") // she can have it all the same
	_, err = c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: id})
	says(t, err, store.Idea, store.Facts{})
	_, err = c.Change(t.Context(), store.Edit{By: c.by("joe"), Item: id, State: rule.StateOpen})
	says(t, err, store.NotYours, store.Facts{Name: "eve"})
	if p := c.edit("ann", store.Edit{Item: id, State: rule.StateOpen}); !maps.Equal(said(p).woken, why{"eve": rule.Starts}) {
		t.Errorf("work of eve now, and it wakes %+v", said(p).woken)
	}
	inside := c.task("ann", in(id))
	c.take("far", inside)
	for _, i := range []int64{id, inside} {
		_, err = c.Change(t.Context(), store.Edit{By: c.by("user"), Item: i, State: rule.StateIdea})
		says(t, err, store.Begun, store.Facts{Name: "far"})
	}
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Document: true})
	refused(t, err, store.NoMessage)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: c.document("ann", atX, "").ID, State: rule.StateOpen})
	refused(t, err, store.NoMessage)
	answer := c.reply("ann", c.post("ann", atX, "").Item.ID, "and this").Item.ID
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: answer, State: rule.StateOpen})
	says(t, err, store.Invalid, store.Facts{Field: "title", Problem: errcode.FieldRequired}) // its text goes after a time, and the title stays
	c.edit("ann", store.Edit{Item: answer, State: rule.StateOpen, Title: new("this")})

	// who lets what it has begun wait has not begun it any more, and is woken when it can start
	c.edit("far", store.Edit{Item: inside, Needs: whole(answer)})
	c.stands("it waits", map[int64]rule.State{inside: rule.StateWaiting})
	c.done("ann", answer)
	c.stands("it can go on", map[int64]rule.State{inside: rule.StateGiven})
	if p := c.edit("ann", store.Edit{Item: inside, Text: new("more of it")}); !maps.Equal(said(p).woken, why{"far": rule.Changed}) {
		t.Errorf("another text for the work of far wakes %+v", said(p).woken)
	}
	c.sound(t, "all of it")
}

// "Marked `--first`, then the lowest number, found and taken in one step." "`--first` holds for all that lies
// in it." "Only what the caller can read. Its answer names who else is at work at that place." "When nothing
// is free, what waits and for what."
func TestNext(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	atY := store.Where{Path: "/workspace/y"}
	w := c.task("ann", atX)
	low, needed := c.task("ann", in(w)), c.task("ann", in(w))
	waits := c.task("ann", in(w), needed)
	private := c.task("ann", toEve)
	elsewhere := c.task("ann", store.Where{Path: "/workspace/xy"})
	frame := c.asks(store.New{By: c.by("ann"), Where: atY, Title: "t", State: rule.StateOpen, First: true}).Item.ID
	ahead := c.task("ann", in(c.post("ann", in(frame), "").Item.ID))
	for _, take := range []struct {
		by, below string
		want      int64
	}{{"joe", "/workspace/x", low}, {"joe", "", ahead}, {"eve", "/workspace/x", needed}, {"joe", "/workspace/x", 0}, {"joe", "", elsewhere}, {"joe", "", 0}, {"eve", "", private}} {
		if got := c.next(take.by, take.below); got != take.want {
			t.Errorf("%s takes below %q: %d, want %d", take.by, take.below, got, take.want)
		}
	}
	p, err := c.Next(t.Context(), store.Hand{By: c.by("far")}, "/workspace/x")
	ok(t, err)
	if want := []store.Worker{{Name: "joe", Item: low}, {Name: "eve", Item: needed}}; p.Item.ID != 0 || !slices.Equal(p.AtWork, want) {
		t.Errorf("nothing is free, and at work are %+v, want %+v", p.AtWork, want)
	}
	if len(p.Waiting) != 1 || p.Waiting[0].ID != waits || p.Waiting[0].Needs[0].Item != needed || p.Waiting[0].Needs[0].State != rule.StateTaken {
		t.Errorf("what waits is %+v", p.Waiting)
	}
	if p := c.take("far", waits); !slices.Equal(p.AtWork, []store.Worker{{Name: "joe", Item: low}, {Name: "eve", Item: needed}}) {
		t.Errorf("who takes %d hears that %+v are at work there", waits, p.AtWork)
	}
	_, err = c.Next(t.Context(), store.Hand{By: c.by("joe")}, "no path")
	refused(t, err, store.Invalid)
	c.hand("ann", c.task("ann", atY), "far")
	p, err = c.Next(t.Context(), store.Hand{By: c.by("far")}, "/workspace/y")
	ok(t, err)
	if p.Item.ID != 0 || len(p.Waiting) != 1 || p.Waiting[0].State != rule.StateGiven || p.Waiting[0].Owner != "far" {
		t.Errorf("what was given to far is %+v", p.Waiting)
	}
}

// "Five programs take from one path with 200 tasks: no task twice, none left, none given out that waits."
func TestNext_Concurrent(t *testing.T) {
	t.Parallel()
	names := []string{"ann", "eve", "joe", "far", "works"}
	rounds, long := asked("GRELOT_ROUNDS", 1)
	tasks := 60
	if long {
		tasks = 200
	}
	for range rounds {
		c := newCast(t)
		parts := make([]store.Piece, tasks)
		for i := range parts {
			parts[i] = store.Piece{Word: fmt.Sprint(i), Title: "t", State: rule.StateOpen}
			if i%4 == 3 { // it can start when the three before it are done
				parts[i].Needs = []store.Need{{Part: fmt.Sprint(i - 1)}, {Part: fmt.Sprint(i - 2)}, {Part: fmt.Sprint(i - 3)}}
			}
		}
		_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "all", State: rule.StateOpen, Inside: parts})
		ok(t, err)
		var mu sync.Mutex
		var commits sync.RWMutex // no task is taken while one that others need is on its way to done
		taken, finished := map[int64]string{}, map[int64]bool{}
		var all sync.WaitGroup
		for _, name := range names {
			all.Go(func() {
				for {
					commits.RLock()
					p, err := c.Next(t.Context(), store.Hand{By: c.by(name)}, "/workspace/x")
					if err != nil {
						commits.RUnlock()
						t.Error(err)
						return
					}
					mu.Lock()
					n, id := len(taken), p.Item.ID
					if by, twice := taken[id]; twice {
						t.Errorf("%d is given to %s and to %s", id, by, name)
					}
					for _, need := range p.Item.Needs {
						if !finished[need.Item] {
							t.Errorf("%s gets %d, which waits for %d", name, id, need.Item)
						}
					}
					if id != 0 {
						taken[id] = name
					}
					mu.Unlock()
					commits.RUnlock()
					if id == 0 && n == len(parts) {
						return
					}
					if id == 0 {
						continue // others have what the rest waits for
					}
					needed := len(p.Item.Needs) == 0
					if needed {
						commits.Lock()
					}
					if _, err := c.Done(t.Context(), store.Hand{By: c.by(name), Item: id, Result: "so"}); err != nil {
						t.Errorf("%s finishes %d: %v", name, id, err)
					}
					mu.Lock()
					finished[id] = true
					mu.Unlock()
					if needed {
						commits.Unlock()
					}
				}
			})
		}
		all.Wait()
		if f := c.forest(); len(taken) != len(parts) || slices.ContainsFunc(slices.Collect(maps.Values(f)), (*piece).unfinished) {
			t.Fatalf("%d of %d were taken, and something is unfinished", len(taken), len(parts))
		}
		c.stop()
	}
}

// "A name that ends with ten pieces of work: all free, the followers of the place hear of it once, `register`
// gives none back."
func TestEndNames_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	own := c.task("joe", atX)
	c.take("ann", own)
	var all []int64
	for range 8 {
		all = append(all, c.task("joe", in(w)))
		c.take("ann", all[len(all)-1])
	}
	needed := c.task("joe", atX)
	idea := c.asks(store.New{By: c.by("joe"), Where: in(w), Title: "t", State: rule.StateIdea}).Item.ID
	c.hand("ann", idea, "ann")
	finished := all[7]
	c.done("ann", finished)
	c.take("ann", w)
	needing := c.task("joe", in(w), needed)
	c.take("ann", needing)
	for _, name := range []string{"joe", "follows", "follows-above", "works", "eve"} {
		c.read(name)
	}
	c.forward(day)
	c.heard("joe", "follows", "works", "eve")
	gone, err := c.EndNames(t.Context())
	ok(t, err)
	free := slices.Concat([]int64{w, own}, all[:7], []int64{idea, needing})
	slices.Sort(free)
	i := slices.IndexFunc(gone, func(g store.Gone) bool { return g.Name == "ann" })
	if i < 0 || !slices.Equal(slices.Sorted(slices.Values(gone[i].Free)), free) {
		t.Fatalf("ended: %+v, want that %v are free", gone, free)
	}
	c.sound(t, "the end of the name")
	want := map[int64]rule.State{w: rule.StateFree, own: rule.StateFree, idea: rule.StateIdea, needing: rule.StateWaiting, finished: rule.StateDone}
	c.stands("free", want)
	if got := c.show("joe", finished).Item.Owner; got != "ann" {
		t.Errorf("what ann has finished belongs to %q", got)
	}
	for range 5 {
		c.forward(5 * time.Minute)
		ok(t, c.Due(t.Context()))
	}
	hears := func(name string) map[int64]rule.Why {
		out := map[int64]rule.Why{}
		for _, e := range c.read(name).Entries {
			if e.Wakes == (name == "follows") {
				out[e.Item.ID] = e.Why
			}
		}
		return out
	}
	if got := hears("follows"); !maps.Equal(got, map[int64]rule.Why{w: rule.Unkept, own: rule.Unkept}) {
		t.Errorf("who follows the place hears %v, want each of the two roots once", got)
	}
	if got := hears("eve"); !maps.Equal(got, map[int64]rule.Why{w: rule.Unkept, own: rule.Unkept}) {
		t.Errorf("who can read it finds %v", got)
	}
	_, err = c.Register(t.Context(), c.session("ann"), store.Details{Name: "ann"})
	ok(t, err)
	c.stands("ann is back", want)
	if i := c.show("joe", w).Item; i.Owner != "" {
		t.Errorf("ann is back, and %d belongs to %q again", w, i.Owner)
	}
	// work that was finished before the name ended belongs to nobody when it is opened again
	gate := c.task("joe", in(needing))
	c.done("joe", gate)
	c.sound(t, "all of it")
}

// "An agent can reword what the user wrote; nothing is lost by it." They hear of it quietly, also where they do not own it, and
// whoever opens it sees that there are other words of theirs.
func TestChange_whatTheUserWrote(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	theirs := c.asks(store.New{By: c.by("user"), Where: atX, Title: "the old ones", Text: "begin with those", State: rule.StateOpen}).Item.ID
	mine := c.task("ann", atX)
	c.edit("user", store.Edit{Item: mine, Title: new("the old ones"), Text: new("begin with those")})
	saved := c.now()
	quiet := func(p store.Posted) (all []string) {
		for _, h := range p.Quiet {
			all = append(all, h.Name+" "+string(h.Why))
		}
		return all
	}
	for name, id := range map[string]int64{"a task of the user": theirs, "a task of ann in their words": mine} {
		if s, err := c.Show(t.Context(), c.by("eve"), id, store.Part{}); err != nil || !s.UserText.IsZero() || !s.UserTitle.IsZero() {
			t.Errorf("%s says what they wrote, and that there is something else of %v and %v, %v", name, s.UserTitle, s.UserText, err)
		}
		c.forward(time.Minute)
		if p := c.edit("ann", store.Edit{Item: id, Text: new("in other words")}); !slices.Equal(quiet(p), []string{"user changed"}) || len(p.Woken) != 0 {
			t.Errorf("%s was reworded: quietly hear %q, and %+v are woken", name, quiet(p), p.Woken)
		}
		s, err := c.Show(t.Context(), c.by("eve"), id, store.Part{})
		if ok(t, err); s.Item.Text != "in other words" || !s.UserText.Equal(saved) || !s.UserTitle.IsZero() {
			t.Errorf("%s says %q, and their own text is of %v, want %v", name, s.Item.Text, s.UserText, saved)
		}
		if i, v := c.then("eve", id, s.UserText); i.Title != "the old ones" || i.Text != "begin with those" || v.By != "user" {
			t.Errorf("%s: their own words are %q, %q by %s", name, i.Title, i.Text, v.By)
		}
		c.forward(time.Minute)
		if p := c.edit("ann", store.Edit{Item: id, Title: new("another title")}); !slices.Equal(quiet(p), []string{"user changed"}) {
			t.Errorf("%s has another title in place of theirs, and quietly hear %q", name, quiet(p))
		}
		if p := c.edit("ann", store.Edit{Item: id, Title: new("and another")}); quiet(p) != nil {
			t.Errorf("%s: ann changed her own title, and they hear %q", name, quiet(p))
		}
		c.edit("user", store.Edit{Item: id, Title: new("their title")})
		if s, err = c.Show(t.Context(), c.by("eve"), id, store.Part{}); err != nil || !s.UserTitle.IsZero() || !s.UserText.Equal(saved) || len(c.versions("eve", id)) != map[int64]int{theirs: 4, mine: 5}[id] {
			t.Errorf("%s: the title is theirs again, and there is a title of %v and a text of %v, with %d versions", name, s.UserTitle, s.UserText, len(c.versions("eve", id)))
		}
	}
}

// "A sentence of the user on `done` or `drop` is never cleared away", whatever is said after it and by whom, also when it came
// with work that they posted as finished. Of the sentences of agents only the last is there.
func TestShow_whatTheUserSaid(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	p := c.asks(store.New{By: c.by("user"), Where: atX, Title: "a plan", State: rule.StateOpen, Inside: []store.Piece{
		{Word: "a", Title: "one", State: rule.StateDone, Owner: "ann", Result: "done in May", At: c.now().Add(-90 * day)}, {Word: "b", Title: "two", State: rule.StateOpen},
	}})
	said := func(when string, id int64, result string, want ...string) {
		t.Helper()
		s, err := c.Show(t.Context(), c.by("eve"), id, store.Part{})
		ok(t, err)
		var got []string
		for _, w := range s.Said {
			got = append(got, w.Line)
		}
		if s.Item.Result != result || !slices.Equal(got, want) {
			t.Errorf("%s: it says %q, and the user said %q, want %q and %q", when, s.Item.Result, got, result, want)
		}
		c.forward(time.Minute)
	}
	a, b := p.Numbers["a"], p.Numbers["b"]
	finish := func(by string, id int64, result string) {
		t.Helper()
		_, err := c.Done(t.Context(), store.Hand{By: c.by(by), Item: id, Result: result})
		ok(t, err)
	}
	said("posted as finished", a, "done in May")
	c.take("ann", a)
	finish("ann", a, "done once more")
	said("done again by an agent", a, "done once more", "done in May")
	finish("user", b, "it works")
	said("finished", b, "it works")
	finish("user", b, "it works well")
	said("said anew", b, "it works well", "it works")
	c.take("eve", b)
	finish("eve", b, "eve says so")
	finish("eve", b, "eve says it again")
	said("taken and finished by an agent", b, "eve says it again", "it works", "it works well")
	c.take("eve", b)
	finish("eve", b, "it works") // the same words, but not from the user
	said("in their words", b, "it works", "it works", "it works well")
	c.take("eve", b)
	_, err := c.Drop(t.Context(), c.by("user"), b, "no longer needed")
	ok(t, err)
	said("dropped", b, "no longer needed", "it works", "it works well")
	c.edit("user", store.Edit{Item: c.task("user", atX), Forget: true})
	c.take("user", b)
	c.edit("user", store.Edit{Item: b, Forget: true})
	said("deleted by the user", b, "")
}

// "The clock, once a minute: a day that has come; work that has been free for five minutes; what nobody has
// looked after for three days, and for six. Each is told once, also after a stop in between, and every
// deadline moves with the gap."
func TestDue(t *testing.T) {
	t.Parallel()
	minutes := func(c *cast, n int) {
		c.t.Helper()
		for range n {
			c.clock.forward(time.Minute)
			ok(c.t, c.Beat(c.t.Context()))
			ok(c.t, c.Due(c.t.Context()))
		}
	}
	news := func(c *cast, name string) (all []string) {
		c.t.Helper()
		for _, e := range c.read(name).Entries {
			all = append(all, fmt.Sprintf("%s %d %t", e.Why, e.Item.ID, e.Wakes))
		}
		slices.Sort(all)
		return all
	}
	off := func(c *cast, long time.Duration) {
		c.stop()
		c.clock.forward(long)
		c.open()
		ok(c.t, c.Due(c.t.Context()))
	}
	none := func(c *cast, when string, names ...string) {
		c.t.Helper()
		for _, name := range names {
			if got := news(c, name); len(got) != 0 {
				c.t.Errorf("%s: %s hears %v", when, name, got)
			}
		}
	}
	t.Run("a day that comes", func(t *testing.T) {
		c := newCast(t)
		p := c.asks(store.New{By: c.by("ann"), Where: atX, Title: "t", State: rule.StateOpen, Needs: []store.Need{{Day: c.now().Add(10 * time.Minute)}}})
		id := p.Item.ID
		c.take("eve", id)
		minutes(c, 9)
		none(c, "before", "eve")
		c.stands("before", map[int64]rule.State{id: rule.StateWaiting})
		minutes(c, 1)
		c.stands("then", map[int64]rule.State{id: rule.StateGiven})
		if got, want := news(c, "eve"), []string{fmt.Sprintf("starts %d true", id)}; !slices.Equal(got, want) {
			t.Errorf("eve hears %v, want %v", got, want)
		}
		off(c, 3*day)
		minutes(c, 3)
		none(c, "afterwards", "eve")
	})
	t.Run("free for five minutes", func(t *testing.T) {
		c := newCast(t)
		w := c.task("ann", atX) // who follows the place hears of it with its posting
		c.take("ann", w)
		needed := c.task("ann", atX)
		later := c.task("ann", atX, needed)
		a, b := c.task("ann", in(w)), c.task("ann", in(w))
		taken := c.task("ann", in(w))
		for _, name := range []string{"follows", "works"} {
			c.read(name)
		}
		minutes(c, 4)
		off(c, 5*day)
		c.take("eve", taken)
		none(c, "after four minutes", "follows", "works")
		minutes(c, 1)
		if got, want := news(c, "follows"), []string{fmt.Sprintf("frees %d true", a)}; !slices.Equal(got, want) {
			t.Errorf("who follows the place hears %v, want %v: the first of the two", got, want)
		}
		none(c, "after five", "works", "joe")
		c.take("eve", needed)
		c.done("eve", needed)
		off(c, 20*day)
		minutes(c, 6)
		if got, want := news(c, "follows"), []string{fmt.Sprintf("frees %d true", later)}; !slices.Equal(got, want) {
			t.Errorf("what waited when it was posted: %v, want %v", got, want)
		}
		minutes(c, 20)
		none(c, "later", "follows")
		c.take("joe", b)
		c.hand("joe", b, "")
		minutes(c, 5)
		if got, want := news(c, "follows"), []string{fmt.Sprintf("frees %d true", b)}; !slices.Equal(got, want) {
			t.Errorf("free once more: %v, want %v", got, want)
		}
		private := c.task("ann", toEve)
		c.take("eve", private)
		inside := c.task("eve", in(private))
		c.read("ann")
		c.read("eve")
		minutes(c, 6)
		if got, want := news(c, "ann"), []string{fmt.Sprintf("frees %d true", inside)}; !slices.Equal(got, want) {
			t.Errorf("ann hears of what is private: %v, want %v", got, want)
		}
		none(c, "of what is private", "follows", "joe")
		d := c.document("ann", atX, "").ID
		c.read("follows")
		c.hand("ann", d, "")
		minutes(c, 5)
		if got, want := news(c, "follows"), []string{fmt.Sprintf("frees %d true", d)}; !slices.Equal(got, want) {
			t.Errorf("a document that nobody has: %v, want %v", got, want)
		}
	})
	t.Run("nobody looks after it", func(t *testing.T) {
		c := newCast(t)
		ok(t, c.watched(c.session("eve")))
		w := c.asks(store.New{By: c.by("ann"), Where: atX, Title: "t", State: rule.StateIdea}).Item.ID
		message := c.post("ann", store.Where{Path: "/workspace/y"}, "").Item.ID
		inside := c.task("ann", in(message)) // the message does not end while it is open
		busy := c.task("ann", store.Where{Path: "/workspace/y"})
		c.take("eve", c.task("ann", in(busy)))
		private := c.task("ann", toEve)
		_ = inside
		pass := func(d time.Duration) {
			c.forward(d)
			c.put("update agents set ends_at = ?1", c.now().Add(30*day).UnixMilli())
			ok(t, c.Due(t.Context()))
		}
		pass(3*day - time.Millisecond)
		delete(c.id, "user")
		for name := range c.id {
			c.printed(name, c.give(name, plenty).Given)
		}
		off(c, 9*day)
		none(c, "before the three days are over", "ann", "eve", "follows")
		pass(time.Millisecond)
		off(c, 2*time.Minute)
		both := []string{fmt.Sprintf("unkept %d false", w), fmt.Sprintf("unkept %d false", message)}
		if got := news(c, "joe"); !slices.Equal(got, both) {
			t.Errorf("joe hears %v, want %v", got, both)
		}
		if got, want := news(c, "follows"), []string{fmt.Sprintf("unkept %d true", w), fmt.Sprintf("unkept %d false", message)}; !slices.Equal(got, want) {
			t.Errorf("who follows the place hears %v, want %v", got, want)
		}
		if got := news(c, "eve"); !slices.Contains(got, fmt.Sprintf("unkept %d true", private)) || len(got) != 3 {
			t.Errorf("eve hears %v, want also what was sent to her", got)
		}
		c.hand("joe", w, "joe")
		c.hand("joe", w, "")
		pass(3 * day)
		waiting := func() (all []int64) {
			c.id["user"] = rule.User
			for _, e := range c.give("user", plenty).Entries {
				if e.Why == rule.Unkept {
					all = append(all, e.Item.ID)
				}
			}
			slices.Sort(all)
			return all
		}
		if got := waiting(); !slices.Equal(got, []int64{message, private}) {
			t.Errorf("the user is asked about %v, want %v: somebody had %d since", got, []int64{message, private}, w)
		}
		pass(3 * day)
		if got := waiting(); !slices.Equal(got, []int64{w, message, private}) {
			t.Errorf("the user is asked about %v", got)
		}
	})
}

// Nobody asks any more about what the user keeps, before it was called out or after, until somebody had something of it.
func TestKeep_asksNobody(t *testing.T) {
	c := newCast(t)
	ok(t, c.watched(c.session("eve")))
	early, late := c.task("ann", atX), c.task("ann", atX)
	pass := func(d time.Duration) {
		c.forward(d)
		c.put("update agents set ends_at = ?1", c.now().Add(60*day).UnixMilli())
		ok(t, c.Due(t.Context()))
	}
	heard := func(who string) (all []int64) {
		for _, e := range c.give(who, plenty).Entries {
			if e.Why == rule.Unkept {
				all = append(all, e.Item.ID)
			}
		}
		return all
	}
	c.id["user"] = rule.User
	ok(t, c.Keep(t.Context(), early))
	pass(3 * day)
	c.forward(2 * time.Minute)
	ok(t, c.Due(t.Context()))
	if got := heard("joe"); !slices.Equal(got, []int64{late}) {
		t.Errorf("joe hears of %v, want %d alone", got, late)
	}
	ok(t, c.Keep(t.Context(), late))
	pass(3 * day)
	pass(3 * day)
	if got := heard("user"); len(got) != 0 {
		t.Errorf("the user is asked about %v, which stays", got)
	}
	c.hand("joe", late, "joe")
	c.hand("joe", late, "")
	pass(3 * day)
	pass(3 * day)
	if got := heard("user"); !slices.Equal(got, []int64{late}) {
		t.Errorf("the user is asked about %v, want %d, which somebody had since", got, late)
	}
}

// "When it asks whether your tasks are still true": once a day, for work one has had for a day, begun or not.
func TestStanding_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.task("ann", atX)
	c.take("eve", id)
	asks := func(when string, want int) {
		t.Helper()
		st, err := c.Standing(t.Context(), c.id["eve"], true)
		ok(t, err)
		if st.Work != want {
			t.Errorf("%s eve is asked about %d, want %d", when, st.Work, want)
		}
	}
	c.forward(day - time.Minute)
	c.heard("eve")
	asks("just before a day", 0)
	c.forward(time.Minute)
	asks("after a day", 1)
	asks("once more", 0)
	c.forward(day)
	c.put("update agents set ends_at = ?1", c.now().Add(30*day).UnixMilli())
	asks("after another day", 1)
	c.done("eve", id)
	c.forward(day)
	asks("when it is done", 0)
	c.hand("ann", c.task("ann", atX), "eve")
	c.forward(day)
	asks("a day after she was given something", 1)
}

// "`who` with what each has", as far as one can read it.
func TestWho_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	open, private, given := c.task("ann", atX), c.task("ann", toEve), c.task("ann", atX)
	c.hand("ann", given, "eve")
	c.take("eve", open)
	c.take("eve", private)
	c.done("eve", c.task("ann", atX))
	for reader, want := range map[string][]int64{"joe": {open, given}, "ann": {open, private, given}} {
		all, err := c.Who(t.Context(), c.id[reader], store.Filter{Name: "eve"})
		ok(t, err)
		if got := ids(all[0].Work); !slices.Equal(got, want) {
			t.Errorf("%s sees that eve has %v, want %v: what it has begun first", reader, got, want)
		}
	}
}

// "`show <path>` with open work first", "`show mine` with one's work".
func TestList_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	open, message, finished := c.task("ann", atX), c.post("ann", atX, "").Item.ID, c.task("ann", atX)
	document := c.document("eve", atX, "").ID
	idea := c.asks(store.New{By: c.by("ann"), Where: atX, Title: "t", State: rule.StateIdea}).Item.ID
	last := c.post("eve", atX, "").Item.ID
	c.done("eve", finished)
	c.take("eve", open)
	list := func(which store.Which, limit int) (all []int64) {
		t.Helper()
		for page := (store.Page{Limit: limit}); ; {
			l, err := c.List(t.Context(), c.id["eve"], which, page)
			ok(t, err)
			all = append(all, ids(l.Items)...)
			if len(l.Items) == 0 || l.Offset+len(l.Items) == l.Total {
				return all
			}
			page.From = l.Items[len(l.Items)-1].Key()
		}
	}
	for _, limit := range []int{50, 2} {
		if got, want := list(store.Which{At: "/workspace/x"}, limit), []int64{idea, open, last, document, finished, message}; !slices.Equal(got, want) {
			t.Errorf("at the path are %v, want %v", got, want)
		}
		if got, want := list(store.Which{Mine: true}, limit), []int64{open, document, last}; !slices.Equal(got, want) {
			t.Errorf("eve has %v, want %v", got, want)
		}
	}
	if got := list(store.Which{At: "/workspace/x", State: []rule.State{rule.StateTaken, rule.StateDone}}, 50); !slices.Equal(got, []int64{finished, open}) {
		t.Errorf("taken and done are %v", got)
	}
}

// Work that is put somewhere else finishes what it leaves behind, opens what it is put into, and waits for what
// that waits for.
func TestMove_work(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	from, to := c.task("ann", atX), c.task("ann", atX)
	c.take("joe", from)
	c.take("far", to)
	c.done("eve", c.task("ann", in(from)))
	c.done("eve", c.task("ann", in(to)))
	id := c.task("ann", in(from))
	need := c.task("ann", atX)
	c.stands("before", map[int64]rule.State{from: rule.StateTaken, to: rule.StateDone})
	c.forward(5 * time.Hour)
	p := c.edit("ann", store.Edit{Item: id, To: store.Spot{Item: to}})
	if want := (why{"joe": rule.Finishes, "far": rule.Keeps}); !maps.Equal(said(p).woken, want) || !slices.Equal(p.Finished, []int64{from}) {
		t.Errorf("it wakes %+v and finishes %v, want %+v and %d", said(p).woken, p.Finished, want, from)
	}
	c.stands("moved", map[int64]rule.State{from: rule.StateDone, to: rule.StateTaken, id: rule.StateFree})
	if got := c.show("ann", from).Item.Finished; !got.Equal(c.now()) {
		t.Errorf("what it left was finished %v, want now", got)
	}
	waits := c.task("ann", atX, need)
	c.edit("ann", store.Edit{Item: id, To: store.Spot{Item: waits}})
	c.stands("moved into what waits", map[int64]rule.State{id: rule.StateWaiting, to: rule.StateDone})
	c.edit("ann", store.Edit{Item: id, To: store.Spot{Path: "/workspace/y"}})
	c.stands("moved to a path", map[int64]rule.State{id: rule.StateFree, waits: rule.StateWaiting})
	c.sound(t, "all of it")
}

// Every time that a task can be taken again, those at the place hear of it: also when it was free and had to wait in
// between, when it waited while its owner's name ended, and when all the work was moved out of it.
func TestDue_freeAgain(t *testing.T) {
	t.Parallel()
	due := func(c *cast, after time.Duration, want ...string) {
		c.t.Helper()
		c.forward(after)
		ok(c.t, c.Due(c.t.Context()))
		if got := c.news("follows"); !slices.Equal(got, want) {
			c.t.Errorf("after %v more who follows the place hears %v, want %v", after, got, want)
		}
	}
	pass := func(c *cast, want ...string) {
		c.t.Helper()
		c.heard("ann", "eve", "joe", "follows", "works")
		due(c, 5*time.Minute-time.Millisecond)
		due(c, time.Millisecond, want...)
	}
	t.Run("it gets a need, and that is done", func(t *testing.T) {
		c := newCast(t)
		id, need := c.task("ann", atX), c.task("eve", atX)
		c.take("eve", need)
		c.news("follows")
		c.edit("ann", store.Edit{Item: id, Needs: whole(need)})
		pass(c)
		c.done("eve", need)
		pass(c, fmt.Sprint("frees ", id))
		pass(c)
		c.take("eve", need) // what it needs is opened, and done once more
		c.done("eve", need)
		pass(c, fmt.Sprint("frees ", id))
	})
	t.Run("it is put into dropped work, which is open again with it", func(t *testing.T) {
		c := newCast(t)
		w, id := c.task("ann", atX), c.task("ann", atX)
		c.drop("ann", w)
		c.news("follows")
		c.forward(time.Minute)
		c.move("ann", id, store.Spot{Item: w})
		pass(c) // its posting has woken them, and it could start all the while
	})
	t.Run("it waited while the name of its owner ended", func(t *testing.T) {
		c := newCast(t)
		w, need := c.task("ann", atX), c.task("eve", atX)
		c.take("joe", w)
		id := c.task("ann", in(w), need)
		c.take("joe", id)
		c.take("eve", need)
		c.forward(day)
		c.heard("ann", "eve", "follows", "works")
		_, err := c.EndNames(t.Context())
		ok(t, err)
		c.news("follows")
		c.done("eve", need)
		due(c, 5*time.Minute-time.Millisecond)
		due(c, time.Millisecond, fmt.Sprint("frees ", id))
	})
	t.Run("all the work is moved out of it", func(t *testing.T) {
		c := newCast(t)
		w, other := c.task("ann", atX), c.task("ann", atX)
		id := c.task("ann", in(w))
		c.news("follows")
		c.forward(time.Minute)
		c.edit("ann", store.Edit{Item: id, To: store.Spot{Item: other}})
		due(c, 4*time.Minute-time.Millisecond)
		due(c, time.Millisecond, fmt.Sprint("frees ", id))
		due(c, time.Minute-time.Millisecond)
		due(c, time.Millisecond, fmt.Sprint("frees ", w))
		pass(c)
	})
}

// "One change that takes the last need away and moves the work to where it waits again" starts nothing.
func TestChange_waitsAgain(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	need := c.task("ann", atX)
	id, gate := c.task("ann", atX, need), c.task("ann", atX, need)
	c.take("eve", id)
	c.news("eve")
	p := c.edit("ann", store.Edit{Item: id, Needs: whole(), To: store.Spot{Item: gate}})
	if got, want := c.news("eve"), []string{fmt.Sprint("changed ", id)}; !slices.Equal(got, want) || p.Item.State != rule.StateWaiting {
		t.Errorf("it is %s, and eve hears %v, want %v", p.Item.State, got, want)
	}
	if p = c.edit("ann", store.Edit{Item: id, To: store.Spot{Path: "/workspace/y"}}); !maps.Equal(said(p).woken, why{"eve": rule.Moved}) {
		t.Errorf("moved to where it can start: %+v", said(p).woken)
	}
	if got, want := c.news("eve"), []string{fmt.Sprint("starts ", id)}; !slices.Equal(got, want) {
		t.Errorf("eve hears %v, want %v", got, want)
	}
}

// "Nobody works on this" is not said while people do: not when somebody finished or gave back something of it in the
// last three days, not when a name ends and others work on, and not when somebody takes it in that moment.
func TestDue_peopleWork(t *testing.T) {
	t.Parallel()
	unkept := func(c *cast) (all []int64) {
		c.t.Helper()
		for _, e := range c.read("joe").Entries {
			if e.Why == rule.Unkept {
				all = append(all, e.Item.ID)
			}
		}
		return all
	}
	pass := func(c *cast, d time.Duration) {
		c.t.Helper()
		c.forward(d)
		c.put("update agents set ends_at = ?1 where ended_at is null", c.now().Add(30*day).UnixMilli())
		ok(c.t, c.Due(c.t.Context()))
	}
	t.Run("one part after the other", func(t *testing.T) {
		c := newCast(t)
		w := c.task("ann", atX)
		var parts []int64
		for range 6 {
			parts = append(parts, c.task("ann", in(w)))
		}
		for _, id := range parts[:4] {
			pass(c, 2*day)
			c.take("eve", id)
			c.done("eve", id)
			pass(c, time.Hour)
		}
		c.done("eve", parts[4]) // without having taken it
		pass(c, 3*day-time.Minute)
		if got := unkept(c); len(got) != 0 {
			t.Errorf("%v are called out while eve works on them", got)
		}
		pass(c, time.Minute)
		if got := unkept(c); !slices.Equal(got, []int64{w}) {
			t.Errorf("called out are %v, want %d after three days", got, w)
		}
		c.drop("ann", parts[5])
		more := c.task("ann", atX)
		c.done("eve", c.task("ann", in(more)))
		c.sound(t, "all of it")
	})
	t.Run("the user is asked three days after somebody worked", func(t *testing.T) {
		c := newCast(t)
		w := c.task("ann", atX)
		one, two := c.task("ann", in(w)), c.task("ann", in(w))
		pass(c, 3*day)
		pass(c, 2*day)
		c.drop("ann", one)
		pass(c, day)
		asked := func() int { return get[int](c.home, "select count(*) from news where agent = 1 and why = 'unkept'") }
		if asked() != 0 {
			t.Error("the user is asked a day after somebody dropped a part")
		}
		pass(c, 2*day)
		if asked() != 1 {
			t.Error("the user is not asked")
		}
		c.done("ann", two)
	})
	t.Run("work that somebody has is put into it for a while", func(t *testing.T) {
		c := newCast(t)
		w := c.task("ann", atX)
		pass(c, 3*day)
		if got := unkept(c); !slices.Equal(got, []int64{w}) {
			t.Fatalf("called out are %v, want %d", got, w)
		}
		id := c.task("ann", store.Where{Path: "/workspace/y"})
		c.take("eve", id)
		c.edit("ann", store.Edit{Item: id, To: store.Spot{Item: w}})
		c.edit("ann", store.Edit{Item: id, To: store.Spot{Path: "/workspace/y"}})
		pass(c, 3*day)
		if got := unkept(c); !slices.Equal(got, []int64{w}) {
			t.Errorf("called out are %v, want %d once more: eve had something in it", got, w)
		}
	})
	t.Run("the name of its owner ends, and others work on", func(t *testing.T) {
		c := newCast(t)
		w, alone := c.task("eve", atX), c.task("eve", atX)
		c.take("ann", w)
		c.take("ann", alone)
		one := c.task("eve", in(w))
		c.task("eve", in(w))
		c.forward(23 * time.Hour)
		c.done("eve", one)
		c.forward(time.Hour)
		c.heard("eve", "joe", "follows")
		_, err := c.EndNames(t.Context())
		ok(t, err)
		if got := unkept(c); !slices.Equal(got, []int64{alone}) {
			t.Errorf("called out are %v, want only %d: eve finished something in %d an hour ago", got, alone, w)
		}
	})
}

// "Who gave the work back, who posted it, who had the wake of the posting already" are not woken by the five minutes,
// and hear of other work that is free. They go to who follows the place, and not to who follows an item.
func TestDue_whoKnows(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	c.take("ann", w)
	for _, name := range []string{"eve", "joe", "ann"} {
		ok(t, c.Follow(t.Context(), c.id[name], store.Spot{Path: "/workspace/x"}))
	}
	ok(t, c.Follow(t.Context(), c.id["far"], store.Spot{Item: w}))
	ok(t, c.Follow(t.Context(), c.id["joe"], store.Spot{Item: w})) // the posting wakes joe
	first := c.task("eve", in(w))
	for name := range c.id {
		c.news(name)
	}
	hears := func(when string, want map[string][]string) {
		t.Helper()
		c.forward(5 * time.Minute)
		ok(t, c.Due(t.Context()))
		for _, name := range []string{"ann", "eve", "joe", "far", "follows"} {
			if got := c.news(name); !slices.Equal(got, want[name]) {
				t.Errorf("%s: %s hears %v, want %v", when, name, got, want[name])
			}
		}
	}
	frees := func(id int64) []string { return []string{fmt.Sprint("frees ", id)} }
	// ann has the work, so she was woken by it as well
	hears("posted", map[string][]string{"follows": frees(first)})
	c.take("eve", first)
	c.hand("eve", first, "")
	second := c.task("ann", in(w))
	for name := range c.id {
		c.news(name)
	}
	hears("given back, beside another", map[string][]string{"follows": frees(first), "joe": frees(first), "ann": frees(first), "eve": frees(second)})
}

// Only who made it free is left out: the agent hears of what its helper gave back, and who took the last need out of
// the work of somebody else hears nothing, though that one does.
func TestDue_whoFreedIt(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	for _, name := range []string{"ann", "eve"} {
		ok(t, c.Follow(t.Context(), c.id[name], store.Spot{Path: "/workspace/x"}))
	}
	scout := rule.Who{Agent: c.id["ann"], Helper: "scout"}
	hears := func(when string, want map[string][]string) {
		t.Helper()
		for name := range c.id {
			c.news(name)
		}
		c.forward(5 * time.Minute)
		ok(t, c.Due(t.Context()))
		for _, name := range []string{"ann", "eve", "follows"} {
			if got := c.news(name); !slices.Equal(got, want[name]) {
				t.Errorf("%s: %s hears %v, want %v", when, name, got, want[name])
			}
		}
	}
	id, need, d := c.task("eve", atX), c.task("eve", atX), c.document("ann", atX, "").ID
	c.take("eve", need)
	c.take("ann", id)
	_, err := c.Give(t.Context(), store.Hand{By: scout, Item: id})
	ok(t, err)
	frees := []string{fmt.Sprint("frees ", id)}
	hears("the helper of ann gave it back", map[string][]string{"ann": frees, "eve": frees, "follows": frees})
	c.edit("eve", store.Edit{Item: id, Needs: whole(need)})
	c.edit("ann", store.Edit{Item: id, Needs: whole()})
	hears("ann took its need away", map[string][]string{"eve": frees, "follows": frees})
	c.edit("eve", store.Edit{Item: id, Needs: []store.Need{{Day: c.now().Add(time.Minute)}}})
	c.forward(time.Minute)
	ok(t, c.Due(t.Context()))
	hears("its day has come", map[string][]string{"ann": frees, "eve": frees, "follows": frees})
	_, err = c.Give(t.Context(), store.Hand{By: scout, Item: d})
	ok(t, err)
	frees = []string{fmt.Sprint("frees ", d)}
	hears("the helper of ann gave a document back", map[string][]string{"ann": frees, "eve": frees, "follows": frees})
}

// The three days in which nobody works on it do not go on while the server is off.
func TestDue_serverWasOff(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	one := c.task("ann", in(w))
	c.task("ann", in(w))
	c.forward(4 * day)
	c.done("eve", one)
	called := func() bool { return !when(c.home, "select called_at from items where id = ?", w).IsZero() }
	c.stop()
	c.clock.forward(4 * day)
	c.open()
	ok(t, c.Due(t.Context()))
	if called() {
		t.Error("it is called out at once: the four days that the server was off count")
	}
	if got, want := c.show("user", one).Item.Finished, c.now().Add(-4*day); !got.Equal(want) {
		t.Errorf("it was finished %v, want %v: that stays as it was", got, want)
	}
	c.forward(3*day - time.Millisecond)
	ok(t, c.Due(t.Context()))
	if called() {
		t.Error("it is called out before the three days are over")
	}
	c.forward(time.Millisecond)
	ok(t, c.Due(t.Context()))
	if !called() {
		t.Error("it is not called out after three days")
	}
}

// The answer to a drop lists a hundred of those that wait, and says how many there are. Who opens what was dropped sees
// what needs it, as far as they can read that.
func TestStuck_many(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	need := c.task("ann", atX)
	private := c.task("eve", store.Where{To: []string{"joe"}}, need)
	var parts []store.Piece
	for i := range 101 {
		parts = append(parts, store.Piece{Word: fmt.Sprint(i), Title: "t", State: rule.StateOpen, Needs: whole(need)})
	}
	c.asks(store.New{By: c.by("ann"), Where: atX, Title: "a plan", State: rule.StateOpen, Inside: parts})
	p := c.drop("ann", need)
	if len(p.Stuck) != 100 || p.StuckAll != 101 {
		t.Errorf("the answer lists %d of %d, want 100 of 101", len(p.Stuck), p.StuckAll)
	}
	for name, want := range map[string]int{"ann": 101, "joe": 102} {
		if by := c.show(name, need).NeededBy; len(by) != want || slices.Contains(by, private) != (name == "joe") {
			t.Errorf("%s sees that %d need it, want %d", name, len(by), want)
		}
	}
}

// Whoever drops what other work needs, or makes an idea of it, reads what waits for that now: nobody else tells them
// what is theirs. Only what they can read.
func TestStuck(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	stuck := func(p store.Posted, want ...store.Stuck) {
		t.Helper()
		if !slices.Equal(p.Stuck, want) {
			t.Errorf("the answer says %v, want %v", p.Stuck, want)
		}
	}
	need, w := c.task("ann", atX), c.task("ann", atX)
	mine := c.task("ann", atX, need)
	c.take("ann", mine)
	last := c.task("ann", in(w))
	waits, begun := c.task("ann", atX, w), c.task("ann", atX, last)
	c.done("ann", c.task("ann", atX, need))
	c.task("eve", store.Where{To: []string{"joe"}}, need) // ann cannot read it
	stuck(c.drop("ann", need), store.Stuck{Item: mine, Needs: need, State: rule.StateDropped})
	stuck(c.edit("ann", store.Edit{Item: last, State: rule.StateIdea}), store.Stuck{Item: begun, Needs: last, State: rule.StateIdea})
	stuck(c.edit("ann", store.Edit{Item: last, State: rule.StateOpen}))
	stuck(c.drop("ann", last), store.Stuck{Item: waits, Needs: w, State: rule.StateDropped}, store.Stuck{Item: begun, Needs: last, State: rule.StateDropped})
	stuck(c.edit("ann", store.Edit{Item: begun, Needs: whole(last, w)}), store.Stuck{Item: begun, Needs: w, State: rule.StateDropped}, store.Stuck{Item: begun, Needs: last, State: rule.StateDropped})
	stuck(c.edit("ann", store.Edit{Item: begun, Needs: whole()}))
	p := c.asks(store.New{By: c.by("ann"), Where: atX, Title: "a plan", State: rule.StateOpen, Inside: []store.Piece{
		{Word: "a", Title: "a", State: rule.StateDropped}, {Word: "b", Title: "b", State: rule.StateOpen, Needs: []store.Need{{Part: "a"}}}, {Word: "c", Title: "c", State: rule.StateOpen},
	}})
	stuck(p, store.Stuck{Item: p.Numbers["b"], Needs: p.Numbers["a"], State: rule.StateDropped})
}

// "The user may drop, give and take back what somebody has begun; who had begun it hears of it and is woken."
func TestWork_user(t *testing.T) {
	t.Parallel()
	for name, b := range map[string]struct {
		do    func(c *cast, w, id int64) (store.Posted, error)
		hears string
		state rule.State
	}{
		"drops it":              {func(c *cast, _, id int64) (store.Posted, error) { return c.Drop(c.t.Context(), c.by("user"), id, "no") }, "dropped", rule.StateDropped},
		"drops what it lies in": {func(c *cast, w, _ int64) (store.Posted, error) { return c.Drop(c.t.Context(), c.by("user"), w, "no") }, "dropped", rule.StateDropped},
		"gives it on": {func(c *cast, _, id int64) (store.Posted, error) {
			return c.Give(c.t.Context(), store.Hand{By: c.by("user"), Item: id, To: "far"})
		}, "givenon", rule.StateGiven},
		"gives it to nobody": {func(c *cast, _, id int64) (store.Posted, error) {
			return c.Give(c.t.Context(), store.Hand{By: c.by("user"), Item: id})
		}, "givenon", rule.StateFree},
		"takes it": {func(c *cast, _, id int64) (store.Posted, error) {
			return c.Take(c.t.Context(), store.Hand{By: c.by("user"), Item: id})
		}, "givenon", rule.StateTaken},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			w := c.task("ann", atX)
			id := c.task("ann", in(w))
			c.task("ann", in(w))
			c.take("joe", id)
			c.news("joe")
			p, err := b.do(c, w, id)
			ok(t, err)
			if got, want := c.news("joe"), []string{fmt.Sprintf("%s %d", b.hears, id)}; !slices.Equal(got, want) || !p.Item.Finished.IsZero() != b.state.Finished() {
				t.Errorf("joe hears %v, want %v", got, want)
			}
			c.stands(name, map[int64]rule.State{id: b.state})
			c.sound(t, name)
		})
	}
}

// A refusal names somebody else than the one who asks, where there is one.
func TestBegun_names(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	c.take("ann", w)
	shelve := store.Edit{By: c.by("ann"), Item: w, State: rule.StateIdea}
	_, err := c.Change(t.Context(), shelve)
	says(t, err, store.Begun, store.Facts{})
	for _, name := range []string{"eve", "ann"} { // whoever comes first or last in it
		c.take(name, c.task("ann", in(w)))
	}
	_, err = c.Drop(t.Context(), c.by("ann"), w, "")
	says(t, err, store.Begun, store.Facts{Name: "eve"})
	_, err = c.Change(t.Context(), shelve)
	says(t, err, store.Begun, store.Facts{Name: "eve"})
}

// Something was put into dropped work that is finished itself. When what the dropped work lies in is taken again, there
// is nothing left to do in it.
func TestTake_nothingLeft(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	id := c.task("ann", in(w))
	c.drop("ann", id)
	c.forward(time.Minute)
	c.asks(store.New{By: c.by("ann"), Where: in(id), Title: "old ones", State: rule.StateOpen, Inside: []store.Piece{{Word: "a", Title: "a", State: rule.StateDropped, At: c.now().Add(-day)}}})
	_, err := c.Take(t.Context(), store.Hand{By: c.by("joe"), Item: w})
	refused(t, err, store.AllFinished)
	c.sound(t, "the refusal")
	c.stands("as before", map[int64]rule.State{w: rule.StateDropped, id: rule.StateDropped})
	more := c.task("ann", in(id))
	c.stands("with something open in it", map[int64]rule.State{w: rule.StateFree, id: rule.StateFree, more: rule.StateFree})
}
