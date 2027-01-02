//go:build linux

package store

import (
	"cmp"
	"context"
	"slices"

	"github.com/cplieger/grelot/internal/rule"
)

// put gives an item another place, with all that lies in it, and works out anew when the root it
// lay in ends. Whoever would hear of a new item there and has not had this one hears of it, and owner.
// n lies at the new place from here on.
func (w work) put(ctx context.Context, v *wave, n *node, to Spot, owner []rule.News) (Posted, error) {
	var in node
	var into []int64
	if to.Item != 0 {
		var err error
		if in, into, err = w.placeIn(ctx, *n, v.by, to.Item); err != nil {
			return Posted{}, err
		}
	} else if !n.readers.Everybody { // everybody can read what lies at a path
		return Posted{}, refuse(OtherReaders, Facts{})
	}
	var path string
	_, err := scanned(ctx, w, []any{&path}, "select coalesce(path, '') from items where id = ?", n.id)
	if err != nil || n.parent == in.id && path == to.Path { // it lies there already
		return Posted{}, err
	}
	stays, _, err := one[bool](ctx, w, answerIn, n.id, list(into))
	if err != nil || stays {
		return Posted{}, cmp.Or(err, refuse(AnswerStays, Facts{}))
	}
	was := n.root
	outOf, _, err := one[int64](ctx, w, workAbove, n.id)
	if err != nil {
		return Posted{}, err
	}
	err = w.lay(ctx, n, in, to.Path)
	if err == nil {
		err = w.word(ctx, was)
	}
	if err == nil {
		err = w.movedWork(ctx, v, n.id, outOf)
	}
	if err == nil {
		err = w.reckon(ctx, was)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tellThere(ctx, n, v.by, in, to.Path, owner)
}

// movedWork works out what follows where work was moved, out of other work or not. None may wait for itself
// where it lies now.
func (w work) movedWork(ctx context.Context, v *wave, id, outOf int64) error {
	var has, owned bool
	var root int64
	_, err := scanned(ctx, w, []any{&has, &owned, &root}, worksIn, id)
	if err != nil || !has {
		return err
	}
	err = w.circle(ctx, knot{item: id, end: true})
	if err == nil {
		err = w.placed(ctx, v, id)
	}
	if err == nil && owned {
		err = w.lookedAfter(ctx, root)
	}
	if err == nil && outOf != 0 {
		err = w.settled(ctx, v, outOf)
	}
	if err == nil && outOf != 0 {
		err = w.run(ctx, emptied, outOf, w.now, orNull(v.by.Agent), v.by.Helper)
	}
	return err
}

// lay puts an item with all that lies in it into another one, or at a path when that is none.
func (w work) lay(ctx context.Context, n *node, in node, path string) error {
	n.parent, n.root = in.id, in.root
	depth := in.depth + 1
	if in.id == 0 {
		n.root, depth = n.id, 0
	}
	err := w.run(ctx, moveTree, n.id, n.root, depth-n.depth, orNull(in.id), orNull(path))
	n.depth = depth
	if err == nil {
		err = w.run(ctx, "delete from receivers where item = ? and item <> ?", n.id, n.root)
	}
	if err != nil {
		return err
	}
	return w.word(ctx, n.root)
}

// placed works out what follows when an item is new in another: whether work in it can start there, and
// whether what it lies in now is still finished.
func (w work) placed(ctx context.Context, v *wave, id int64) error {
	if err := w.settle(ctx, v, id); err != nil { // first, or dropped work above it holds it up for a moment, and it is told as free anew
		return err
	}
	return w.refresh(ctx, v, id)
}

// placeIn is the item to put another into, and that with all it lies in. It refuses one that lies in it, one that other agents
// can read, and one so deep down that something would lie too deep.
func (w work) placeIn(ctx context.Context, n node, by rule.Who, id int64) (in node, above []int64, err error) {
	in, err = w.item(ctx, by.Agent, id)
	if err != nil {
		return in, nil, within(err, "in")
	}
	if _, above, err = w.above(ctx, in.id); err != nil {
		return in, nil, err
	}
	deepest, _, err := one[int](ctx, w, deepestIn, n.id)
	switch {
	case err != nil:
	case in.Left:
		err = refuse(Over, Facts{Field: "in"})
	case slices.Contains(above, n.id):
		err = refuse(InItself, Facts{})
	case !n.readers.Same(in.readers):
		err = refuse(OtherReaders, Facts{})
	case in.depth+1+deepest-n.depth > rule.MaxDepth:
		err = refuse(TooDeep, Facts{Most: rule.MaxDepth})
	}
	return in, above, err
}

// tellThere tells those of an item that would hear of it if it were new where it lies now, and
// have not had it. Who wrote it has.
func (w work) tellThere(ctx context.Context, n *node, by rule.Who, in node, path string, owner []rule.News) (Posted, error) {
	var title, text string
	if _, err := scanned(ctx, w, []any{&title, &text}, "select title, text from items where id = ?", n.id); err != nil {
		return Posted{}, err
	}
	calls, err := w.called(ctx, append(rule.Names(title), rule.Names(text)...))
	if err != nil {
		return Posted{}, err
	}
	var e rule.Event
	if in.id != 0 {
		e, err = w.newIn(ctx, in, by, calls.who)
	} else {
		e, err = w.newAt(ctx, path, by, calls.who)
	}
	if err != nil {
		return Posted{}, err
	}
	had, err := each[int64](ctx, w, "select agent from news where item = ?", n.id)
	if err != nil {
		return Posted{}, err
	}
	news, _ := e.Heard()
	for _, o := range owner {
		had = append(had, o.Agent)
	}
	news = slices.DeleteFunc(news, func(h rule.News) bool { return h.Agent == n.Author.Agent || slices.Contains(had, h.Agent) })
	if err := w.forget(ctx, n.id, owner); err != nil {
		return Posted{}, err
	}
	return w.told(ctx, n.id, append(owner, news...), nil, people{})
}

const (
	// moveTree puts ?1 with all that lies in it into the root ?2, ?3 levels further down, and ?1
	// itself into ?4 or at the path ?5. How long a message stays is said by the root.
	moveTree = `with` + inThis + ` update items set root = ?2, depth = depth + ?3, parent = iif(id = ?1, ?4, parent), path = iif(id = ?1, ?5, null), everyone = 0,
		keep = iif(id = ?1 and ?4 is null, keep, null), ends_at = null, called_at = null, user_at = null where id in (select id from tree)`
	// worksIn says whether there is work in ?1, and any that somebody has and has not finished, and what its root is.
	worksIn = `with` + inThis + ` select count(*) > 0, coalesce(max(i.owner is not null and i.state in ('idea', 'open')), 0), coalesce(max(i.root), 0)
		from tree cross join items i on i.id = tree.id where i.state is not null and i.document = 0`
	// deepestIn is how far down it goes in ?1, with room for the answers to each question.
	deepestIn = `with` + inThis + ` select max(i.depth + i.asks) from tree cross join items i on i.id = tree.id`
	// answerIn says whether ?1, or something in it, was said in a question that it would leave where it lies in none of ?2:
	// it answers that, or it is a word of the user in one to them. What answers a question in ?1 goes with it.
	answerIn = `with recursive tree(id, goes) as (select ?1, false union all select c.id, tree.goes or p.asks = 1 and ` + toUserIn + ` from tree cross join items p on p.id = tree.id cross join items c on c.parent = p.id),
			up(id, parent) as (select p.id, p.parent from items i cross join items p on p.id = i.parent where i.id = ?1 union all select p.id, p.parent from up cross join items p on p.id = up.parent)
		select exists(select 1 from tree cross join items i on i.id = tree.id cross join items q on q.id = i.answers where q.asks = 1 and q.id not in (select id from tree) and q.id not in (select value from json_each(?2)))
			or exists(select 1 from up cross join items p on p.id = up.id where p.asks = 1 and ` + toUserIn + ` and p.id not in (select value from json_each(?2)))
				and exists(select 1 from tree cross join items i on i.id = tree.id where ` + ofUser + ` and not tree.goes)`
	toUserIn = "exists(select 1 from asked a where a.item = p.id and a.who = 1)"
	// inThis are the item ?1 and all that lies in it.
	inThis = ` recursive tree(id) as (select ?1 union all select c.id from tree cross join items c on c.parent = tree.id)`
)
