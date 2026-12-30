//go:build linux

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
)

// Piece is an item that comes with a new one, in the same save.
type Piece struct {
	At       time.Time // when it was begun, done or dropped, now when zero
	Word     string    // names it among the others
	In       string    // the word of the part it lies in, empty for the new item itself. That one comes first
	Title    string
	Text     string
	State    rule.State // of work: idea, open, taken, done or dropped
	Owner    string     // of work, by name
	Result   string     // what came of it, or why it was dropped
	Needs    []Need
	Document bool
	First    bool
}

func (p *Piece) check(field string) error {
	if err := oneLine(field+".word", p.Word, 64); err != nil {
		return err
	}
	if err := oneLine(field+".title", p.Title, rule.MaxTitle); err != nil {
		return err
	}
	none, open := p.State == "", p.State == rule.StateIdea || p.State == rule.StateOpen
	for _, wrong := range []struct {
		field   string
		is      bool
		problem errcode.Code
	}{
		{".document", p.Document && !none, errcode.FieldDuplicate},
		{".owner", p.State == rule.StateTaken && p.Owner == "", errcode.FieldRequired},
		{".owner", none && p.Owner != "", errcode.FieldUnknown},
		{".needs", none && p.Needs != nil, errcode.FieldUnknown},
		{".first", none && p.First, errcode.FieldUnknown},
		{".result", p.Result != "" && !p.State.Finished(), errcode.FieldUnknown},
		{".at", !p.At.IsZero() && (none || open), errcode.FieldUnknown},
	} {
		if wrong.is {
			return invalid(field+wrong.field, wrong.problem)
		}
	}
	if err := maybeLine(field+".result", p.Result); err != nil {
		return err
	}
	return within(checkText(p.Text, p.Document), field+".text")
}

// checkTree looks at all that comes with a new item.
func (n *New) checkTree() error {
	if len(n.Inside) > rule.MaxParts {
		return tooLong("inside", rule.MaxParts, errcode.RangeItems)
	}
	size, words := len(n.Text), map[string]bool{"": true}
	for i := range n.Inside {
		p, field := &n.Inside[i], fmt.Sprintf("inside[%d]", i)
		if err := p.check(field); err != nil {
			return err
		}
		switch {
		case words[p.Word]:
			return invalid(field+".word", errcode.FieldDuplicate)
		case !words[p.In]:
			return invalid(field+".in", errcode.FieldUnknown)
		}
		words[p.Word], size = true, size+len(p.Text)
	}
	if size > rule.MaxTree {
		return tooLong("inside", rule.MaxTree, errcode.RangeBytes)
	}
	return nil
}

// owners are the agents that the parts of a new item belong to.
func (w work) owners(ctx context.Context, readers rule.Readers, parts []Piece) (map[string]int64, error) {
	all := map[string]int64{}
	for i := range parts {
		p := &parts[i]
		if p.Owner == "" {
			continue
		}
		field := fmt.Sprintf("inside[%d].owner", i)
		c, err := w.called(ctx, []string{p.Owner})
		switch {
		case err != nil:
			return nil, err
		case len(c.who) == 0:
			return nil, refuse(NoAgent, Facts{Field: field})
		}
		all[p.Owner] = c.who[0].Agent
		if !p.State.Finished() {
			err = w.canOwn(ctx, readers, c.who[0].Agent)
		} else if !readers.Can(c.who[0].Agent) {
			err = refuse(CannotRead, Facts{})
		}
		if err != nil {
			return nil, within(err, field)
		}
	}
	return all, nil
}

// planted is an item that is new, before anybody has heard of it.
type planted struct {
	event rule.Event
	id    int64
	root  int64
	to    int64 // the item it was said to, or put into, 0 for a root
	depth int
}

// plant makes a new item what it is meant to be, and puts all into it that came with it. Of a tree only
// the item itself is news.
func (w work) plant(ctx context.Context, v *wave, at planted, n *New, owners map[string]int64) error {
	works, numbers, err := w.plantParts(ctx, at, n, owners)
	v.tree, v.plants = map[int64]bool{at.id: true}, true
	for _, id := range works {
		v.tree[id] = true
	}
	v.needs = works
	if err == nil {
		err = w.plantNeeds(ctx, at, n, numbers)
	}
	if err == nil && len(at.event.Owns) > 0 {
		err = w.lookedAfter(ctx, at.root)
	}
	for _, id := range slices.Backward(works) { // what lies further down comes later
		if err == nil {
			err = w.settled(ctx, v, id)
		}
	}
	if err == nil {
		err = w.refresh(ctx, v, at.id)
	}
	if err == nil && at.depth == 0 { // who follows the place hears of all that is free in it with the item itself
		err = w.run(ctx, "update items set told_at = ? where id in (select value from json_each(?)) and ready_at is not null", w.now, list(works))
	}
	v.plants, v.posted.Finished = false, nil
	if err == nil && at.depth > 0 {
		err = w.placed(ctx, v, at.id)
	}
	delete(numbers, "")
	v.posted.Numbers = numbers
	return err
}

// plantParts puts all parts into a new item, and gives what of it is work and the number of each word.
func (w work) plantParts(ctx context.Context, at planted, n *New, owners map[string]int64) (works []int64, numbers map[string]int64, err error) {
	if n.State != "" {
		works, err = append(works, at.id), w.becomes(ctx, at.id, n.State)
	}
	numbers = map[string]int64{"": at.id}
	depth := map[string]int{"": at.depth}
	for i := range n.Inside {
		if err != nil {
			break
		}
		p := &n.Inside[i]
		depth[p.Word] = depth[p.In] + 1
		if depth[p.Word] > rule.MaxDepth {
			return nil, nil, refuse(TooDeep, Facts{Field: fmt.Sprintf("inside[%d]", i), Most: rule.MaxDepth})
		}
		if p.At.After(w.time()) { // nothing was done tomorrow
			return nil, nil, invalid(fmt.Sprintf("inside[%d].at", i), errcode.FieldMalformed)
		}
		numbers[p.Word], err = w.plantPart(ctx, n.By, at.root, numbers[p.In], depth[p.Word], p, owners[p.Owner])
		if err == nil {
			err = w.folds(ctx, numbers[p.Word], p.Title, p.Text)
		}
		if p.State != "" {
			works = append(works, numbers[p.Word])
		}
	}
	return works, numbers, err
}

// plantPart puts one part into a new item.
func (w work) plantPart(ctx context.Context, by rule.Who, root, in int64, depth int, p *Piece, owner int64) (int64, error) {
	when := w.now
	if !p.At.IsZero() {
		when = p.At.UnixMilli()
	}
	state, was, begun, finished := p.State, rule.State(""), int64(0), int64(0)
	switch {
	case p.State == rule.StateTaken:
		state, begun = rule.StateOpen, when
	case p.State.Finished():
		was, finished = rule.StateOpen, when
	case p.Document:
		owner = by.Agent
	}
	var free any
	if owner == 0 && (state == rule.StateOpen || state == rule.StateIdea) {
		free = w.now
	}
	id, _, err := one[int64](ctx, w, `insert into items(root, parent, depth, author, helper, title, text, document, owner, state, was, first, begun_at, finished_at, rests_at, free_at, result, said_at, created_at)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?14, ?14, ?, ?, ?17, ?17) returning id`, root, in, depth, by.Agent, by.Helper, p.Title, p.Text, p.Document, orNull(owner),
		orNull(state), orNull(was), p.First, orNull(begun), orNull(finished), free, orNull(p.Result), w.now)
	if err != nil || p.State == "" || owner == 0 && finished == 0 {
		return id, err
	}
	what := map[rule.State]string{rule.StateDone: "done", rule.StateDropped: "dropped", rule.StateTaken: "taken"}[p.State]
	if what == "" {
		what = "given"
	}
	if owner == 0 {
		owner = by.Agent
	}
	said := ""
	if by.Agent == rule.User {
		said = p.Result
	}
	return id, w.run(ctx, "insert into moves(item, happened_at, who, what, words) values(?, ?, ?, ?, ?)", id, when, owner, what, said)
}

// plantNeeds says what the work in a tree needs, once all of it is there.
func (w work) plantNeeds(ctx context.Context, at planted, n *New, numbers map[string]int64) error {
	from := []knot{}
	need := func(id int64, needs []Need, field string) error {
		if needs == nil {
			return nil
		}
		from = append(from, knot{item: id})
		return w.need(ctx, n.By, id, at.event.Readers, needs, field, numbers)
	}
	if err := need(at.id, n.Needs, "needs"); err != nil {
		return err
	}
	for i := range n.Inside {
		if err := need(numbers[n.Inside[i].Word], n.Inside[i].Needs, fmt.Sprintf("inside[%d].needs", i)); err != nil {
			return err
		}
	}
	return inWords(w.circle(ctx, from...), n, numbers)
}

// inWords says of a circle in a new tree where it was in the call. The numbers of its parts are gone with the refusal.
func inWords(err error, n *New, numbers map[string]int64) error {
	e, ok := errors.AsType[*Error](err)
	if !ok || e.Code != Circle {
		return err
	}
	words := map[int64]string{}
	for word, id := range numbers {
		words[id] = word
	}
	for _, id := range e.Items {
		word, ours := words[id]
		if !ours {
			word = strconv.FormatInt(id, 10)
		}
		e.Parts = append(e.Parts, word)
	}
	e.Items = nil
	e.Field = n.needing(e.Parts)
	return e
}

// needing is where the first need stands that leads from one part to the next along a way.
func (n *New) needing(way []string) string {
	for k := range len(way) - 1 {
		names := func(d Need) bool { return d.Part == way[k+1] || strconv.FormatInt(d.Item, 10) == way[k+1] }
		if way[k] == "" && slices.ContainsFunc(n.Needs, names) {
			return "needs"
		}
		for i := range n.Inside {
			if p := &n.Inside[i]; p.Word == way[k] && slices.ContainsFunc(p.Needs, names) {
				return fmt.Sprintf("inside[%d].needs", i)
			}
		}
	}
	return ""
}
