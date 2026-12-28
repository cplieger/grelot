//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Edit is a new title or text for a message. What is nil stays.
type Edit struct {
	Title *string
	Text  *string
	From  string // the [Item.Tag] it was made from, empty for whatever is there
	// Attempt is the same for the same change sent again, and for nothing else. Empty for one
	// that nobody sends again.
	Attempt string
	By      rule.Who
	Item    int64
}

// Change gives a message another title or text, by its author and within
// [rule.ChangeWithin]. Who had read it gets it once more, as it reached them. Who
// had not finds only the new text. Who is called in it and was not woken by it is
// woken now. It counts as a word. The same change sent again does nothing, unless
// another one came in between.
func (s *Store) Change(ctx context.Context, e Edit) (Posted, error) {
	if err := e.check(); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.ownMessage(ctx, e.By, e.Item)
		if err != nil {
			return Posted{}, err
		}
		last, err := w.lastChange(ctx, n.id)
		switch {
		case err != nil:
			return Posted{}, err
		case e.Attempt != "" && last.attempt == e.Attempt && last.from == e.From:
			p := Posted{Again: true}
			p.Item, err = w.as(ctx, n.id)
			return p, err
		}
		if err = n.inTime(w.time()); err == nil && e.From != "" && e.From != last.tag {
			err = refuse(Newer, Facts{Name: last.by, Saved: at(last.at)})
		}
		if err != nil {
			return Posted{}, err
		}
		if n.answers != 0 && e.Text != nil && strings.TrimSpace(*e.Text) == "" {
			return Posted{}, invalid("text", errcode.FieldRequired)
		}
		return w.edit(ctx, n, e)
	})
}

func (e Edit) check() error {
	if e.Title == nil && e.Text == nil {
		return invalid("", errcode.FieldRequired)
	}
	if e.Title != nil {
		if err := oneLine("title", *e.Title, rule.MaxTitle); err != nil {
			return err
		}
	}
	if e.Text != nil {
		return checkText(*e.Text)
	}
	return nil
}

// change is the last one that was made to an item: the state it left and the one it was made
// from, by their tags, and who made it when.
type change struct {
	tag, from, attempt, by string
	at                     int64
}

func (w work) lastChange(ctx context.Context, id int64) (c change, err error) {
	_, err = scanned(ctx, w, []any{&c.tag, &c.from, &c.attempt, &c.by, &c.at}, lastChange, id)
	return c, err
}

func (w work) edit(ctx context.Context, n node, e Edit) (Posted, error) {
	var hadTitle, hadText string
	_, err := scanned(ctx, w, []any{&hadTitle, &hadText}, "select title, text from items where id = ?", n.id)
	if err != nil {
		return Posted{}, err
	}
	title, text := *cmp.Or(e.Title, &hadTitle), *cmp.Or(e.Text, &hadText)
	err = w.run(ctx, "update items set title = ?2, text = ?3, "+changedNow+" where id = ?1", n.id, title, text, w.now, e.By.Agent, orNull(e.From), orNull(e.Attempt))
	if err == nil && title == hadTitle && text == hadText {
		var now Item
		now, err = w.as(ctx, n.id)
		return Posted{Item: now}, err
	}
	if err != nil {
		return Posted{}, err
	}
	err = w.run(ctx, "update items set said_at = ? where id = ?", w.now, n.root)
	if err != nil {
		return Posted{}, err
	}
	before, err := w.takeNews(ctx, n.id)
	if err != nil {
		return Posted{}, err
	}
	calls, err := w.called(ctx, append(rule.Names(title), rule.Names(text)...))
	if err != nil {
		return Posted{}, err
	}
	called, cannot := rule.Event{By: e.By, Named: calls.who, Readers: n.readers}.Heard()
	news, kept := reread(before, called)
	for _, k := range kept {
		if err := w.addNews(ctx, n.id, k); err != nil {
			return Posted{}, err
		}
	}
	return w.tell(ctx, n.id, n.root, news, cannot, calls)
}

// had is one who had an item in its inbox.
type had struct {
	rule.News
	read bool
}

// reread says who hears of a changed message: who had read it, as it reached them,
// and who is called in it now without having been woken by it. kept is what becomes
// of the news of the others, who find only the new text.
func reread(before []had, called []rule.News) (news, kept []rule.News) {
	for _, b := range before {
		i := slices.IndexFunc(called, func(n rule.News) bool { return n.Agent == b.Agent })
		switch {
		case i >= 0 && !b.Wakes:
			continue
		case i >= 0:
			called = slices.Delete(called, i, i+1)
		}
		if b.read {
			news = append(news, rule.News{Agent: b.Agent, Why: rule.Changed, Wakes: b.Wakes})
		} else {
			kept = append(kept, b.News)
		}
	}
	return append(news, called...), kept
}

// Drop takes a message back, by its author and within [rule.ChangeWithin]. Its
// title and text are gone, and the answers of others stay. Who had read it hears
// that, as it reached them. Who had not never hears of it.
func (s *Store) Drop(ctx context.Context, by rule.Who, id int64) (Posted, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.ownMessage(ctx, by, id)
		if err == nil {
			err = n.inTime(w.time())
		}
		if err == nil {
			err = w.run(ctx, "update items set title = ?2, text = ?3, taken_back_at = ?4, "+changedNow+" where id = ?1", id, "", "", w.now, by.Agent, nil, nil)
		}
		if err != nil {
			return Posted{}, err
		}
		before, err := w.takeNews(ctx, id)
		if err == nil {
			err = w.run(ctx, "delete from news where item = ?", id)
		}
		if err != nil {
			return Posted{}, err
		}
		var news []rule.News
		for _, b := range before {
			if b.read {
				news = append(news, rule.News{Agent: b.Agent, Why: rule.TakenBack, Wakes: b.Wakes})
			}
		}
		return w.tell(ctx, n.id, n.root, news, nil, people{})
	})
}

// ownMessage is a message of the one who asks for it.
func (w work) ownMessage(ctx context.Context, by rule.Who, id int64) (node, error) {
	if _, err := w.speaker(ctx, by); err != nil {
		return node{}, err
	}
	n, err := w.item(ctx, by.Agent, id)
	switch {
	case err != nil:
	case n.holds:
		err = refuse(NoMessage, Facts{})
	case !by.Is(n.author):
		err = refuse(NotYours, Facts{})
	}
	return n, err
}

// inTime refuses a change of a message that comes too late.
func (n *node) inTime(now time.Time) error {
	switch {
	case n.takenBack:
		return refuse(TakenBack, Facts{})
	case now.Sub(at(n.created)) > rule.ChangeWithin:
		return refuse(HourOver, Facts{})
	}
	return nil
}

// takeNews takes an item out of the inboxes of all who can still come back, and says
// how they had it.
func (w work) takeNews(ctx context.Context, id int64) ([]had, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (h had, err error) {
		err = r.Scan(&h.Agent, &h.Why, &h.Wakes, &h.read)
		return h, err
	}, takeNews, id, w.now)
}

const (
	// changedNow is what every change of an item leaves behind: a state that it never was in.
	changedNow = "revision = revision + 1, changed_at = ?4, changed_by = ?5, changed_from = ?6, attempt = ?7"
	lastChange = `select i.revision || '-' || (select mark from clock), coalesce(i.changed_from, ''), coalesce(i.attempt, ''), a.name, coalesce(i.changed_at, i.created_at)
		from items i join agents a on a.id = coalesce(i.changed_by, i.author) where i.id = ?`
	takeNews = `delete from news where item = ?1 and agent in (select id from agents where ended_at is null or ends_at > ?2)
		returning agent, why, wakes, printed_at is not null`
)
