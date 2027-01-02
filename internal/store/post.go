//go:build linux

package store

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
)

// Where is where something new is put, just one of these.
type Where struct {
	Path     string
	To       []string // certain agents by name, or the user
	Inside   int64    // another item
	Here     bool     // all agents on the author's machine, named one by one now
	Everyone bool
}

// New is something to put somewhere.
type New struct {
	By    rule.Who
	Title string
	Text  string
	Where Where
	Keep  time.Duration // how long a message stays after the last word in it, when not as long as others of its kind
	Last  Last
	// Document: it is no message but a document, and its author has it.
	Document bool
	State    rule.State // [rule.StateOpen] for work, or [rule.StateIdea]
	First    bool       // it is given out before other work
	Needs    []Need
	Inside   []Piece // what comes with it, in the same save
	Shows    string  // the word of the part that the answer gives too
	Ask      *Ask    // it is a question
}

// Reply is something to say to an item.
type Reply struct {
	By   rule.Who
	Text string
	// Choice is what one chooses in a vote, as [rule.Choose] reads it. The text begins with it then.
	Choice string
	To     int64
	Last   Last
}

// Posted is what became of it.
type Posted struct {
	Woken   []Told
	Quiet   []Told   // who finds it in the inbox without being woken
	Cannot  []string // who is called in it and cannot read it
	Missing []string // who is called, or would have heard of it, and is not there any more
	Item    Item     // as it is now
	Part    *Item    // the part that [New.Shows] names
	Again   bool     // this change was saved before, and nothing happened now
	Already bool     // it was so before the call, and nothing happened
	Away    int      // how many of those who hear of it sit elsewhere: on another machine, or in another working copy
	Outside int      // how many of them cannot read its author's files: another machine or container, or the user
	Same    string   // another agent that just this text went to before, alone, when it goes to one alone
	Unheard bool     // it is the first at a path that its author neither follows nor works at: they hear of nothing new there

	Versions int              // how many older versions there are still, after some were deleted
	Numbers  map[string]int64 // of the parts that came with it, by their words
	Finished []int64          // work that was finished with the last work in it
	Starts   []int64          // work of the one who did it that can start now
	Stuck    []Stuck          // work that waits for what was dropped, or is an idea, since this call: a hundred at most
	StuckAll int              // how many there are
	AtWork   []Worker         // who else is at work at the place of what was taken
	Waiting  []Item           // when nothing was free: what waits
}

// Told is one who hears of an item.
type Told struct {
	Idle  time.Time // since when no message can wake it, zero while one can
	Ended time.Time // when its name ended: it reads this when it comes back
	Name  string
	Old   string // the name it was called by, when that is an old one
	//deadset:ignore DS1301 -- by it the tests of who is woken tell one reason from another
	Why   rule.Why
	Agent int64
}

// Post puts a new item somewhere.
func (s *Store) Post(ctx context.Context, n New) (Posted, error) {
	if err := n.check(); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		p, err := w.post(ctx, n)
		if err != nil {
			return Posted{}, err
		}
		return n.Last.ran(ctx, w, n.By, p)
	})
}

func (w work) post(ctx context.Context, n New) (Posted, error) {
	me, err := w.speaker(ctx, n.By)
	if err != nil {
		return Posted{}, err
	}
	calls, err := w.called(ctx, n.names())
	if err != nil {
		return Posted{}, err
	}
	var fresh planted
	if n.Where.Inside == 0 {
		fresh, err = w.postAt(ctx, me, n, &calls)
	} else {
		fresh, err = w.postIn(ctx, n, calls)
	}
	if err == nil && n.Ask != nil {
		fresh.event.Asked, err = w.asks(ctx, n.By, fresh.id, fresh.root, fresh.event.Readers, n.Ask, &calls)
	}
	if err != nil {
		return Posted{}, err
	}
	owners, err := w.owners(ctx, fresh.event.Readers, n.Inside)
	if err != nil {
		return Posted{}, err
	}
	for i := range n.Inside {
		if p := &n.Inside[i]; p.Owner != "" && !p.State.Finished() {
			fresh.event.Owns = append(fresh.event.Owns, rule.Who{Agent: owners[p.Owner]})
		}
	}
	p, err := w.grown(ctx, fresh, &n, owners, calls)
	if err == nil && len(n.Where.To) > 0 && len(fresh.event.Sent) == 1 {
		p.Same, _, err = one[string](ctx, w, sentAlone, me.ID, fresh.id, w.now-millis(rule.OneByOne), n.Title, n.Text, fresh.event.Sent[0])
	}
	return p, err
}

// names are those that it calls, in all that comes with it.
func (n *New) names() []string {
	names := append(rule.Names(n.Title), rule.Names(n.Text)...)
	for i := range n.Inside {
		names = slices.Concat(names, rule.Names(n.Inside[i].Title), rule.Names(n.Inside[i].Text))
	}
	return names
}

func (w work) postIn(ctx context.Context, n New, calls people) (planted, error) {
	in, err := w.reached(ctx, n.By, n.Where.Inside)
	if err != nil {
		return planted{}, err
	}
	if in.depth == rule.MaxDepth {
		return planted{}, refuse(TooDeep, Facts{Most: rule.MaxDepth})
	}
	return w.add(ctx, in, leaf{by: n.By, title: n.Title, text: n.Text, document: n.Document, first: n.First, parent: in.id, depth: in.depth + 1}, calls)
}

// grown makes a new item what it is meant to be, and then tells it to those who hear of it.
func (w work) grown(ctx context.Context, fresh planted, n *New, owners map[string]int64, calls people) (Posted, error) {
	v := &wave{by: n.By}
	news, cannot := fresh.event.Heard()
	p, err := w.told(ctx, fresh.id, news, cannot, calls)
	if err == nil && n.Where.Path != "" {
		p.Unheard, err = w.unheardAt(ctx, &fresh.event, n.Where.Path, fresh.id)
	}
	if err != nil {
		return p, err
	}
	v.posted.Woken = p.Woken // who hears of the new item knows that what it lies in is open again
	if n.State != "" || len(n.Inside) > 0 {
		err = w.plant(ctx, v, fresh, n, owners)
		p.Numbers = v.posted.Numbers
	}
	if err == nil && fresh.to != 0 {
		err = w.said(ctx, v, fresh.to, n.By.Agent)
	}
	if err == nil {
		err = w.concludes(ctx, v, &p)
	}
	if err == nil {
		err = w.reckon(ctx, fresh.root)
	}
	if err == nil {
		err = w.run(ctx, satThere, fresh.root, fresh.id)
	}
	if err == nil {
		_, err = scanned(ctx, w, []any{&p.Away, &p.Outside}, awayFrom, fresh.id)
	}
	if err == nil {
		p.Item, err = w.as(ctx, fresh.id)
	}
	if err == nil && n.Shows != "" {
		p.Part = &Item{}
		*p.Part, err = w.as(ctx, p.Numbers[n.Shows])
	}
	return p, err
}

// unheardAt says whether this is the first item that an agent has put at a path which it neither follows nor works at. A helper
// follows nothing: what is for it goes to its agent.
func (w work) unheardAt(ctx context.Context, e *rule.Event, path string, id int64) (first bool, err error) {
	me := e.By.Agent
	if me == rule.User || e.By.Helper != "" || slices.Contains(e.Follow, me) || slices.Contains(e.Paths, me) {
		return false, nil
	}
	first, _, err = one[bool](ctx, w, firstAt, me, path, id)
	return first, err
}

// Reply says something to an item. An answer to an answer lies beside it.
func (s *Store) Reply(ctx context.Context, r Reply) (Posted, error) {
	r.Choice = strings.TrimSpace(r.Choice)
	switch said := strings.TrimSpace(r.Text) != ""; {
	case !said && r.Choice == "":
		return Posted{}, invalid("text", errcode.FieldRequired)
	case !said:
		r.Text = r.Choice
	case r.Choice != "":
		r.Text = r.Choice + "\n\n" + r.Text
	}
	if err := checkText(r.Text, false); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		p, err := w.reply(ctx, r)
		if err != nil {
			return Posted{}, err
		}
		return r.Last.ran(ctx, w, r.By, p)
	})
}

func (w work) reply(ctx context.Context, r Reply) (Posted, error) {
	to, err := w.reached(ctx, r.By, r.To)
	if err != nil {
		return Posted{}, err
	}
	calls, err := w.called(ctx, rule.Names(r.Text))
	if err != nil {
		return Posted{}, err
	}
	l := r.leaf(&to)
	if l.chosen, l.counts, err = w.answer(ctx, &to, r.By, r.Choice); err != nil {
		return Posted{}, err
	}
	fresh, err := w.add(ctx, to, l, calls)
	if err != nil {
		return Posted{}, err
	}
	return w.grown(ctx, fresh, &New{By: r.By}, nil, calls)
}

func (r *Reply) leaf(to *node) leaf {
	l := leaf{by: r.By, text: r.Text, answers: to.id, parent: to.id, depth: to.depth + 1}
	if to.answers != 0 && !to.holds && !to.Asks && to.parent != 0 || to.depth == rule.MaxDepth { // an answer that was moved can be a root
		l.parent, l.depth = to.parent, to.depth
	}
	return l
}

func (n *New) check() error {
	for _, err := range []error{
		n.Where.check(), oneLine("title", n.Title, rule.MaxTitle), n.Ask.check(n.Document || n.State != ""), n.checkKind(), checkText(n.Text, n.Document),
	} {
		if err != nil {
			return err
		}
	}
	return n.checkTree()
}

// checkKind refuses what goes with another kind of item only.
func (n *New) checkKind() error {
	switch {
	case n.Keep < 0:
		return invalid("keep_ms", errcode.FieldMalformed)
	case n.Document && n.State != "":
		return invalid("document", errcode.FieldDuplicate)
	case n.Ask != nil && len(n.Ask.Who) == 0:
		return invalid("ask", errcode.FieldRequired)
	case n.State == "" && n.Needs != nil:
		return invalid("needs", errcode.FieldUnknown)
	case n.State == "" && n.First:
		return invalid("first", errcode.FieldUnknown)
	case n.Keep > 0 && (n.Where.Inside != 0 || n.Document || n.State != ""): // it stays as long as what it lies in, or until it is dropped
		return invalid("keep_ms", errcode.FieldUnknown)
	}
	return nil
}

// check refuses all but one place.
func (at Where) check() error {
	place := ""
	for _, p := range []struct {
		field string
		given bool
	}{{"path", at.Path != ""}, {"to", len(at.To) > 0}, {"in", at.Inside != 0}, {"here", at.Here}, {"everyone", at.Everyone}} {
		switch {
		case p.given && place != "":
			return invalid(p.field, errcode.FieldDuplicate)
		case p.given:
			place = p.field
		}
	}
	switch place {
	case "":
		return invalid("path", errcode.FieldRequired)
	case "path":
		return checkPath("path", at.Path)
	}
	return nil
}

func checkText(s string, document bool) error {
	most := rule.MaxText
	if document {
		most = rule.MaxDocument
	}
	switch {
	case len(s) > most:
		return tooLong("text", most, errcode.RangeBytes)
	case !utf8.ValidString(s), strings.ContainsRune(s, 0), // SQLite cuts a text at a zero
		document && strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !strings.ContainsRune("\t\n\r", r) }):
		return invalid("text", errcode.FieldMalformed)
	}
	return nil
}

// speaker is the agent that acts, or the user.
func (w work) speaker(ctx context.Context, by rule.Who) (Agent, error) {
	if by.Helper != "" && (!rule.ValidName(by.Helper) || by.Agent == rule.User) {
		return Agent{}, invalid("helper", errcode.FieldMalformed)
	}
	return w.living(ctx, by.Agent)
}

// newAt is an item that is new at a path, and those who may have to hear of it.
func (w work) newAt(ctx context.Context, path string, by rule.Who, named []rule.Who) (e rule.Event, err error) {
	e = rule.Event{By: by, Named: named, Readers: rule.Readers{Everybody: true}}
	if e.Follow, err = w.around(ctx, path, true); err == nil {
		e.Paths, err = w.around(ctx, path, false)
	}
	return e, err
}

// postAt makes a new root.
func (w work) postAt(ctx context.Context, me Agent, n New, calls *people) (planted, error) {
	e := rule.Event{By: n.By, Named: calls.who, Readers: rule.Readers{Everybody: true}}
	var err error
	switch {
	case n.Where.Path != "":
		e, err = w.newAt(ctx, n.Where.Path, n.By, calls.who)
	case n.Where.Everyone:
		e.Sent, err = each[int64](ctx, w, toEverybody, w.now)
	default:
		e.Sent, err = w.receivers(ctx, me, n.Where, calls)
		e.Readers = rule.Readers{Author: me.ID, Sent: e.Sent}
	}
	if err != nil {
		return planted{}, err
	}
	if i := slices.Index(calls.missing, rule.All); i >= 0 { // @all calls all at the place. What was sent has them already
		calls.missing = slices.Delete(calls.missing, i, i+1)
		e.Named = slices.Clone(e.Named)
		for _, agent := range slices.Concat(e.Follow, e.Paths) {
			e.Named = append(e.Named, rule.Who{Agent: agent})
		}
	}
	id, _, err := one[int64](ctx, w, `insert into items(root, author, helper, path, everyone, title, text, keep, said_at, created_at, document, owner, first)
		values(0, ?1, ?, ?, ?, ?, ?, ?, ?8, ?8, ?9, iif(?9, ?1, null), ?) returning id`, n.By.Agent, n.By.Helper, orNull(n.Where.Path), n.Where.Everyone, n.Title, n.Text, orNull(millis(n.Keep)), w.now, n.Document, n.First)
	if err == nil {
		err = w.run(ctx, "update items set root = id where id = ?", id)
	}
	if err == nil {
		err = w.folds(ctx, id, n.Title, n.Text)
	}
	if err == nil && !e.Readers.Everybody {
		err = w.run(ctx, "insert into receivers(item, agent) select ?, value from json_each(?)", id, list(e.Sent))
	}
	return planted{event: e, id: id, root: id}, err
}

// around lists who follows a path or something above it, or who works there, also those who can still come back.
func (w work) around(ctx context.Context, path string, follows bool) ([]int64, error) {
	return each[int64](ctx, w, placesAround, list(upwards(path)), follows, w.now)
}

// receivers are the certain agents that something is sent to.
func (w work) receivers(ctx context.Context, me Agent, to Where, calls *people) ([]int64, error) {
	if to.Here {
		if me.ID == rule.User {
			return nil, invalid("here", errcode.FieldUnknown) // the user is on no machine
		}
		all, err := each[int64](ctx, w, "select id from agents where machine = ? and id <> ? and ended_at is null order by name", me.MachineID, me.ID)
		if err == nil && len(all) == 0 {
			err = refuse(NoAgent, Facts{Field: "here"})
		}
		return all, err
	}
	named, err := w.called(ctx, to.To)
	if err != nil {
		return nil, err
	}
	if len(named.who) == 0 {
		return nil, refuse(NoAgent, Facts{Field: "to"})
	}
	calls.join(named)
	var ids []int64
	for _, who := range named.who { // an agent and its helper are one receiver
		if !slices.Contains(ids, who.Agent) {
			ids = append(ids, who.Agent)
		}
	}
	return ids, nil
}

// leaf is an item to be put inside another.
type leaf struct {
	by       rule.Who
	title    string
	text     string
	parent   int64
	answers  int64
	depth    int
	document bool
	first    bool
	chosen   []string // in a vote, for each row
	counts   bool     // it is one of the answers that somebody waits for
}

// newIn is an item that is new in another, and those who may have to hear of it.
func (w work) newIn(ctx context.Context, in node, by rule.Who, named []rule.Who) (rule.Event, error) {
	above, ids, err := w.above(ctx, in.id)
	if err != nil {
		return rule.Event{}, err
	}
	e := rule.Event{By: by, Readers: in.readers, Named: named, Keeper: []rule.Who{rule.Keeper(above)}}
	e.Follow, err = each[int64](ctx, w, followersOf, list(ids), w.now)
	if err == nil && !in.holds && by.Is(in.Author) {
		e.Had, err = w.had(ctx, in.id)
	}
	return e, err
}

// add puts an item inside another. to is the one it was said to, which is the one
// it lies in, or lies beside it.
func (w work) add(ctx context.Context, to node, l leaf, calls people) (planted, error) {
	if to.Left {
		return planted{}, refuse(Over, Facts{})
	}
	e, err := w.newIn(ctx, to, l.by, calls.who)
	if err != nil {
		return planted{}, err
	}
	switch {
	case l.counts:
		e.Counted = []rule.Who{to.Author}
	case l.answers != 0:
		e.Answered = []rule.Who{to.Author}
	}
	var chosen any
	if l.chosen != nil {
		chosen = list(l.chosen)
	}
	id, _, err := one[int64](ctx, w, `insert into items(root, parent, answers, depth, author, helper, title, text, said_at, created_at, document, owner, first, choices)
		values(?, ?, ?, ?, ?5, ?, ?, ?, ?9, ?9, ?10, iif(?10, ?5, null), ?, ?) returning id`, to.root, l.parent, orNull(l.answers), l.depth, l.by.Agent, l.by.Helper, l.title, l.text, w.now, l.document, l.first, chosen)
	if err == nil {
		err = w.folds(ctx, id, l.title, l.text)
	}
	if err == nil {
		err = w.word(ctx, to.root)
	}
	return planted{event: e, id: id, root: to.root, depth: l.depth, to: to.id}, err
}

const (
	// toEverybody has also those who can still come back
	toEverybody = "select id from agents where id > 1 and (ended_at is null or ends_at > ?) order by name"
	satThere    = `update items set sat_on = (select machine from agents where id = author),
		sat_in = (select json_group_object(` + repositoryAt + `, p.copy) from places p where p.agent = author and p.copy is not null) where root = ? and id >= ?`
	awayFrom = "select count(" + elsewhere + "), count(iif(me.machine is i.sat_on and me.environment is (select environment from agents where id = i.author), null, 1)) from news n cross join items i on i.id = n.item cross join agents me on me.id = n.agent where n.item = ? and me.ended_at is null"
	// sentAlone names the only one who got this text, of the last fifty things that somebody wrote
	sentAlone = `select min(a.name) from (select id from items indexed by items_author where author = ?1 and id < ?2 order by id desc limit 50) l cross join items i on i.id = l.id
		cross join receivers v on v.item = i.id join agents a on a.id = v.agent
		where i.created_at > ?3 and i.title = ?4 and i.text = ?5 having count(distinct v.agent) = 1 and min(v.agent) <> ?6`
	firstAt      = "select not exists(select 1 from items indexed by items_author where author = ?1 and path = ?2 and id <> ?3)"
	placesAround = `select distinct p.agent from places p join agents a on a.id = p.agent
		where p.path in (select value from json_each(?)) and p.wakes = ? and (a.ended_at is null or a.ends_at > ?) order by a.name`
	followersOf = `select distinct p.agent from places p join agents a on a.id = p.agent
		where p.item in (select value from json_each(?)) and (a.ended_at is null or a.ends_at > ?) order by a.name`
)
