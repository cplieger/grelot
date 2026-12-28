//go:build linux

package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Edit is a new title or text for a message. What is nil stays.
type Edit struct {
	Title *string
	Text  *string
	From  string // the [Item.Tag] it was made from, empty for whatever is there
	By    rule.Who
	Item  int64
}

// Change gives a message another title or text, by its author and within
// [rule.ChangeWithin]. Who had read it gets it once more, as it reached them. Who
// had not finds only the new text. Who is called in it and was not woken by it is
// woken now. It counts as a word.
func (s *Store) Change(ctx context.Context, e Edit) (Posted, error) {
	if err := e.check(); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.ownMessage(ctx, e.By, e.Item)
		if err == nil && e.From != "" {
			err = w.unchanged(ctx, n.id, e.From)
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

// unchanged refuses a change that was made from another state of an item. Only its
// author changes a message.
func (w work) unchanged(ctx context.Context, id int64, tag string) error {
	now, err := w.as(ctx, id)
	if err == nil && now.Tag != tag {
		err = refuse(Newer, Facts{Name: now.Author})
	}
	return err
}

func (w work) edit(ctx context.Context, n node, e Edit) (Posted, error) {
	var title, text string
	changed, err := scanned(ctx, w, []any{&title, &text}, `update items set title = coalesce(?2, title), text = coalesce(?3, text), revision = revision + 1
			where id = ?1 and (title <> ?2 or text <> ?3) returning title, text`, n.id, e.Title, e.Text)
	if err != nil {
		return Posted{}, err
	}
	if !changed {
		var now Item
		now, err = w.as(ctx, n.id)
		return Posted{Item: now}, err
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
			err = w.run(ctx, "update items set title = '', text = '', taken_back_at = ?, revision = revision + 1 where id = ?", w.now, id)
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

// ownMessage is a message its author can still change.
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
	case n.takenBack:
		err = refuse(TakenBack, Facts{})
	case w.now-n.created > millis(rule.ChangeWithin):
		err = refuse(HourOver, Facts{})
	}
	return n, err
}

// takeNews takes an item out of the inboxes of all who can still come back, and says
// how they had it.
func (w work) takeNews(ctx context.Context, id int64) ([]had, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (h had, err error) {
		err = r.Scan(&h.Agent, &h.Why, &h.Wakes, &h.read)
		return h, err
	}, takeNews, id, w.now)
}

const takeNews = `delete from news where item = ?1 and agent in (select id from agents where ended_at is null or ends_at > ?2)
		returning agent, why, wakes, printed_at is not null`
