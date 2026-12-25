//go:build linux

package talk

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/bolttable/v2"
)

// desk is the board in one save of one agent.
type desk struct {
	*board
	tx    *bolttable.Tx
	me    uint64 // 0 is grelot itself
	name  string
	life  time.Duration
	woken map[uint64]bool
}

// work changes tasks as the speaker, in one save, and answers the task fn
// names with whom that woke.
func (t *Talk) work(ctx context.Context, s Speaker, fn func(*desk) (uint64, error)) (Task, Sent, error) {
	var out Task
	var sent Sent
	var life time.Duration
	save := func(tx *bolttable.Tx, me uint64, a *agent) error {
		b, err := readBoard(tx.Read(), time.Now())
		if err != nil {
			return err
		}
		d := &desk{board: b, tx: tx, me: me, name: a.Name, life: life, woken: map[uint64]bool{}}
		id, err := fn(d)
		if err != nil {
			return err
		}
		a.Wrote = later(a.Wrote, d.now.Add(life))
		if sent.Woken, err = d.reached(); err != nil {
			return err
		}
		out, err = d.view(id)
		return err
	}
	life, err := t.life(ctx)
	if err == nil {
		sent.Me, err = t.edit(ctx, s, save)
	}
	if err == nil && len(sent.Woken) > 0 {
		t.counts.message(kindNote, len(sent.Woken))
	}
	return out, sent, err
}

// reached lists whom this save wakes.
func (d *desk) reached() (list []Agent, err error) {
	for _, id := range slices.Sorted(maps.Keys(d.woken)) {
		a, err := d.agent(id)
		if err != nil {
			return list, err
		}
		list = append(list, a.view(id, d.now))
	}
	return list, nil
}

func (b *board) get(id uint64) (*task, error) {
	if t := b.all[id]; t != nil {
		return t, nil
	}
	return nil, refuse(NotFound, "there is no task T%d: grelot tasks lists them", id)
}

// live is a task that is not closed.
func (d *desk) live(id uint64) (*task, error) {
	t, err := d.get(id)
	if err == nil && t.closed() {
		return nil, refuse(TooLate, "T%d is %s already", id, t.State)
	}
	return t, err
}

func (d *desk) save(id uint64) error {
	t := d.all[id]
	t.Changed = d.now
	return tasks.Put(d.tx, id, t)
}

func (d *desk) mine() party { return party{Agent: d.me, Name: d.name, At: d.now} }

// step writes a line of grelot about task id into its conversation, with said,
// an agent's own words, under it, and wakes who is in to. It is from whoever
// did that, who is told when somebody does
// not react. With nobody to wake and no conversation left it is not said.
func (d *desk) step(id uint64, to []uint64, said, format string, a ...any) error {
	t := d.all[id]
	m := message{Kind: kindNote, From: d.me, Path: t.Path, Task: id, Subject: fmt.Sprintf(format, a...), Body: said, At: d.now, Ends: d.now.Add(d.life)}
	first, there, err := rootOf(d.tx.Read(), id, t)
	if err != nil {
		return err
	}
	if there {
		m.First = t.Post
		err = prolong(d.tx, d.me, t.Post, &first, m.Ends)
	}
	for _, who := range to {
		if who != d.me && !slices.Contains(m.To, who) {
			m.To = append(m.To, who)
		}
	}
	if err != nil || !there && len(m.To) == 0 {
		return err
	}
	n, err := messages.NextID(d.tx)
	if err != nil {
		return err
	}
	if err := messages.Put(d.tx, n, &m); err != nil {
		return err
	}
	for _, who := range m.To {
		if err := boxes.Put(d.tx, slotKey{who, n}, &slot{Why: whyTask, Wakes: true}); err != nil {
			return err
		}
		d.woken[who] = true
	}
	return nil
}

// rootOf is the first message of task id's conversation, false when it has
// ended.
func rootOf(r *bolttable.ReadTx, id uint64, t *task) (message, bool, error) {
	if t.Post == 0 {
		return message{}, false, nil
	}
	m, found, err := messages.Get(r, t.Post)
	return m, found && m.Task == id && m.First == 0, err
}

// NewTask is a task to open, or an idea to keep as a draft.
type NewTask struct {
	Path, Title, Text string
	Draft             bool
	Again             time.Time // of a draft
	Needs             []uint64
	For               string // who owns it at once: a name, or the person; "" for nobody
}

func checkText(text string) error {
	if len(text) > maxTaskText || !utf8.ValidString(text) {
		return refuse(Invalid, "the text of a task has at most %d bytes of UTF-8: put a longer one into the repository and name it", maxTaskText)
	}
	return nil
}

func (n *NewTask) check() error {
	if err := cmpErr(checkPath(n.Path), line("the title", n.Title, maxSubject), checkText(n.Text)); err != nil {
		return err
	}
	switch {
	case n.Draft && n.For != "":
		return refuse(Invalid, "a draft is nobody's: open it as a task to own it")
	case !n.Draft && !n.Again.IsZero():
		return refuse(Invalid, "only a draft is looked at again later")
	}
	return nil
}

// OpenTask opens a task, or keeps a draft. Opening one is a post on its path
// and wakes whom that wakes; a draft wakes nobody.
func (t *Talk) OpenTask(ctx context.Context, s Speaker, n *NewTask) (Task, Sent, error) {
	var post Sent
	if err := n.check(); err != nil {
		return Task{}, post, err
	}
	out, sent, err := t.work(ctx, s, func(d *desk) (uint64, error) {
		if err := t.mayStore(d.tx.Read(), d.me); err != nil {
			return 0, err
		}
		id, err := d.add(n)
		if err != nil {
			return 0, err
		}
		return id, d.announce(id, &post)
	})
	post.Me = sent.Me
	if err == nil && post.ID != 0 {
		t.counts.message(post.kind, len(post.Woken))
	}
	return out, post, err
}

// add puts n on the board, and answers its number.
func (d *desk) add(n *NewTask) (uint64, error) {
	if len(d.all) >= maxTasks {
		return 0, refuse(Full, "there are %d tasks already", len(d.all))
	}
	id, err := tasks.NextID(d.tx)
	if err != nil {
		return 0, err
	}
	row := &task{Path: n.Path, Title: n.Title, Text: n.Text, State: stateOpen, Again: n.Again, Opener: d.mine()}
	if n.Draft {
		row.State = stateDraft
	}
	if n.For != "" {
		row.Owner, err = d.receiver(n.For)
	}
	d.all[id] = row
	return id, cmpErr(err, d.need(id, n.Needs))
}

// announce posts task id on its path: the first message of its conversation
// from now on. A draft reaches nobody that way.
func (d *desk) announce(id uint64, out *Sent) error {
	t := d.all[id]
	p := parcel{tx: d.tx, now: d.now, me: d.me, out: out, to: map[uint64]slot{}}
	p.m = &message{Kind: kindPost, From: d.me, Path: t.Path, Task: id, Subject: t.Title, Body: t.Text, At: d.now, Ends: d.now.Add(d.life)}
	if t.State == stateOpen {
		if err := p.address(&Draft{Path: t.Path, Subject: t.Title, Body: t.Text}); err != nil {
			return err
		}
		to, err := d.people(id)
		if err != nil {
			return err
		}
		for _, who := range to {
			p.give(who, whyTask, true)
		}
	}
	post, err := p.number()
	if err != nil {
		return err
	}
	t.Post = post
	return cmpErr(d.save(id), p.deliver())
}

// need sets what task id needs. A circle is refused.
func (d *desk) need(id uint64, needs []uint64) error {
	needs = slices.Compact(slices.Sorted(slices.Values(needs)))
	if len(needs) > maxNeeds {
		return refuse(Invalid, "a task needs at most %d others", maxNeeds)
	}
	for _, n := range needs {
		if _, err := d.get(n); err != nil {
			return err
		}
		circle := n == id
		d.chain(n, d.needs, func(far uint64, _ int) { circle = circle || far == id })
		if circle {
			return refuse(Invalid, "T%d cannot need T%d, which needs T%d itself", id, n, id)
		}
	}
	for _, n := range d.all[id].Needs {
		d.needed[n] = slices.DeleteFunc(d.needed[n], func(x uint64) bool { return x == id })
	}
	for _, n := range needs {
		d.needed[n] = append(d.needed[n], id)
	}
	d.all[id].Needs = needs
	return nil
}

// Take makes task id the speaker's; id 0 takes the oldest one that is ready
// at path or below.
func (t *Talk) Take(ctx context.Context, s Speaker, id uint64, path string) (Task, Sent, error) {
	if id == 0 && path != "" {
		if err := checkPath(path); err != nil {
			return Task{}, Sent{}, err
		}
	}
	return t.work(ctx, s, func(d *desk) (uint64, error) {
		if id != 0 {
			return id, d.take(id)
		}
		next, err := d.oldestReady(path)
		if err != nil {
			return 0, err
		}
		return next, d.take(next)
	})
}

func (b *board) oldestReady(path string) (uint64, error) {
	for _, id := range slices.Sorted(maps.Keys(b.all)) {
		t := b.all[id]
		if t.State != stateOpen || len(b.waits(t)) > 0 || path != "" && !under(t.Path, path) {
			continue
		}
		if owner, err := b.owner(t); err != nil || owner == "" {
			return id, err
		}
	}
	return 0, refuse(NotFound, "nothing is ready there: grelot tasks shows what waits for what")
}

func (d *desk) take(id uint64) error {
	row, err := d.live(id)
	if err != nil {
		return err
	}
	if row.State == stateDraft {
		return refuse(Invalid, "T%d is a draft, an idea and not work yet: grelot task change T%d --open makes it real", id, id)
	}
	owner, err := d.owner(row)
	switch {
	case err != nil:
		return err
	case owner == d.name:
		return nil
	case owner != "":
		return refuse(TaskTaken, "@%s owns T%d since %s: write to them with grelot reply T%d, or take another", owner, id, stamp(row.Owner.At), id)
	}
	row.Owner, row.Last = d.mine(), party{}
	return cmpErr(d.save(id), d.step(id, nil, "", "@%s takes T%d", d.name, id))
}

// inHand is the task id when the speaker may hand it on: its own, or one no
// agent owns.
func (d *desk) inHand(id uint64) (*task, error) {
	row, err := d.live(id)
	if err != nil {
		return nil, err
	}
	if row.State == stateDraft {
		return nil, refuse(Invalid, "T%d is a draft, and nobody's", id)
	}
	owner, err := d.owner(row)
	if err == nil && owner != "" && owner != d.name && owner != person {
		err = refuse(NotYours, "T%d is @%s's: only they can hand it on", id, owner)
	}
	return row, err
}

// Give makes task id the agent's called to, or the person's. Only its owner
// can, or anybody while no agent owns it.
func (t *Talk) Give(ctx context.Context, s Speaker, id uint64, to string) (Task, Sent, error) {
	return t.work(ctx, s, func(d *desk) (uint64, error) {
		row, err := d.inHand(id)
		if err != nil {
			return 0, err
		}
		if row.Owner, err = d.receiver(to); err != nil {
			return 0, err
		}
		row.Last = party{}
		wakes, err := d.reach(row.Owner)
		return id, cmpErr(err, d.save(id), d.step(id, wakes, row.Title, "@%s gives T%d to @%s", d.name, id, row.Owner.Name))
	})
}

// receiver is the agent called name, who must be awake, or the person.
func (d *desk) receiver(name string) (party, error) {
	if name == person {
		return party{Name: person, At: d.now}, nil
	}
	id, a, found, err := named(d.r, name)
	if err == nil && (!found || !a.awake(d.now)) {
		err = refuse(NotFound, "nobody called @%s is awake: grelot who lists everybody", name)
	}
	return party{Agent: id, Name: a.Name, At: d.now}, err
}

// FreeTask ends the speaker's ownership of task id.
func (t *Talk) FreeTask(ctx context.Context, s Speaker, id uint64) (Task, Sent, error) {
	return t.work(ctx, s, func(d *desk) (uint64, error) {
		row, err := d.inHand(id)
		if err != nil {
			return 0, err
		}
		if row.Owner == (party{}) {
			return 0, refuse(Invalid, "nobody owns T%d", id)
		}
		return id, d.free(id, fmt.Sprintf("@%s gave it back", d.name))
	})
}

// free leaves task id without an owner, and tells its people why.
func (d *desk) free(id uint64, why string) error {
	row := d.all[id]
	last, err := d.past(row.Owner)
	if err != nil {
		return err
	}
	row.Last, row.Owner = last, party{}
	to, err := d.people(id)
	return cmpErr(err, d.save(id), d.step(id, to, row.Title, "T%d is free: %s", id, why))
}

// EndTask closes task id as done, or drops it, and tells its people, and
// those of every task that waited for it.
func (t *Talk) EndTask(ctx context.Context, s Speaker, id uint64, dropped bool, note string) (Task, Sent, error) {
	if note != "" {
		if err := line("the note", note, maxNote); err != nil {
			return Task{}, Sent{}, err
		}
	}
	return t.work(ctx, s, func(d *desk) (uint64, error) {
		row, err := d.live(id)
		if err != nil {
			return 0, err
		}
		end := stateDone
		if dropped {
			end = stateDropped
		} else if row.State == stateDraft {
			return 0, refuse(Invalid, "T%d is a draft: grelot task change T%d --open makes it real, grelot task drop T%d ends it", id, id, id)
		}
		return id, d.end(id, end, note)
	})
}

func (d *desk) end(id uint64, end State, note string) error {
	row := d.all[id]
	to, failed := d.people(id)
	opener, err := d.reach(row.Opener)
	failed = cmpErr(failed, err)
	if row.Owner != (party{}) {
		row.Last, err = d.past(row.Owner)
		failed = cmpErr(failed, err)
	}
	row.State, row.Note, row.Ended, row.Owner, row.Again = end, note, d.mine(), party{}, time.Time{}
	return cmpErr(failed, d.save(id), d.step(id, append(to, opener...), note, "T%d is %s, says @%s", id, end, d.name), d.tellWaiting(id, end))
}

// tellWaiting tells the people of every open task that needs id that it is
// done, once nothing else is missing, or that it was dropped.
func (d *desk) tellWaiting(id uint64, end State) error {
	for _, n := range slices.Sorted(slices.Values(d.needed[id])) {
		row := d.all[n]
		if row.State != stateOpen || end == stateDone && len(d.waits(row)) > 0 {
			continue
		}
		to, err := d.people(n)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("T%d can go on, T%d is done", n, id)
		if end == stateDropped {
			text = fmt.Sprintf("T%d waits for T%d, which was dropped: change what it needs with grelot task change T%d --needs, or drop it too", n, id, n)
		}
		if failed := d.step(n, to, row.Title, "%s", text); failed != nil {
			return failed
		}
	}
	return nil
}

// TaskChange changes parts of a task; nil keeps one. Open makes a draft real.
type TaskChange struct {
	Title, Text *string
	Needs       *[]uint64
	Again       *time.Time
	Open        bool
}

// ChangeTask changes task id. Making a draft real posts it on its path, as
// opening a task does; everything else wakes nobody.
func (t *Talk) ChangeTask(ctx context.Context, s Speaker, id uint64, c *TaskChange) (Task, Sent, error) {
	var post Sent
	out, sent, err := t.work(ctx, s, func(d *desk) (uint64, error) {
		row, err := d.live(id)
		if err != nil {
			return 0, err
		}
		what, err := d.change(id, row, c)
		if err != nil {
			return 0, err
		}
		if !c.Open || row.State == stateOpen {
			return id, cmpErr(d.save(id), d.step(id, nil, "", "@%s changed %s", d.name, what))
		}
		row.State, row.Again = stateOpen, time.Time{}
		return id, d.announce(id, &post)
	})
	post.Me = sent.Me
	if err == nil && post.ID != 0 {
		t.counts.message(post.kind, len(post.Woken))
	}
	return out, post, err
}

// change applies the parts of c to row and says which.
func (d *desk) change(id uint64, row *task, c *TaskChange) (string, error) {
	var what []string
	if c.Title != nil {
		if err := line("the title", *c.Title, maxSubject); err != nil {
			return "", err
		}
		row.Title, what = *c.Title, append(what, "the title")
	}
	if c.Text != nil {
		if err := checkText(*c.Text); err != nil {
			return "", err
		}
		row.Text, what = *c.Text, append(what, "the text")
	}
	if c.Needs != nil {
		if err := d.need(id, *c.Needs); err != nil {
			return "", err
		}
		what = append(what, "what it needs")
	}
	if c.Again != nil {
		if row.State != stateDraft || c.Open {
			return "", refuse(Invalid, "only a draft is looked at again later")
		}
		row.Again, what = *c.Again, append(what, "when to look at it again")
	}
	switch {
	case len(what) > 0:
	case !c.Open:
		return "", refuse(Invalid, "nothing to change")
	case row.State == stateOpen:
		return "", refuse(Invalid, "T%d is no draft any more", id)
	}
	return strings.Join(what, ", "), nil
}

// ownerless lists the tasks whose owner's name fell asleep or is gone.
func (b *board) ownerless() ([]uint64, error) {
	var ids []uint64
	err := byOwner.Scan(b.r, bolttable.Range{}, func(h bolttable.IndexHit[uint64]) (bool, error) {
		row, found, err := byOwner.Row(b.r, h)
		if err != nil || !found {
			return err == nil, err
		}
		owner, err := b.owner(&row)
		if owner == "" {
			ids = append(ids, h.RowKey)
		}
		return err == nil, err
	})
	return ids, err
}

// freeAsleep frees every such task and tells its people.
func (t *Talk) freeAsleep(ctx context.Context) error {
	var ids []uint64
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) (err error) {
		ids, err = fewTasks(r, time.Now()).ownerless()
		return err
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	life, err := t.life(ctx)
	if err != nil {
		return err
	}
	return t.DB.Update(ctx, func(tx *bolttable.Tx) error {
		b, err := readBoard(tx.Read(), time.Now())
		if err != nil {
			return err
		}
		if ids, err = b.ownerless(); err != nil {
			return err
		}
		d := &desk{board: b, tx: tx, life: life, woken: map[uint64]bool{}}
		for _, id := range ids {
			if err := d.free(id, "the name of @"+b.all[id].Owner.Name+", who had it, is asleep or gone"); err != nil {
				return err
			}
		}
		return nil
	})
}
