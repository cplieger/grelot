//go:build linux

package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Edit is a new title or text for a message. What is nil stays.
type Edit struct {
	Title *string
	Text  *string
	By    rule.Who
	Item  int64
}

// Change gives a message another title or text, by its author and within
// [rule.ChangeWithin]. Who had read it gets it once more, as it reached them. Who
// had not finds only the new text. Who is called in it only now hears of it.
func (s *Store) Change(ctx context.Context, e Edit) (Posted, error) {
	if e.Title == nil && e.Text == nil {
		return Posted{}, refuse(Invalid, "nothing to change: give a title or a text")
	}
	if e.Title != nil && !oneLine(*e.Title, rule.MaxTitle) {
		return Posted{}, refuse(Invalid, "a title is one line of 1 to %d characters: put the rest into the text", rule.MaxTitle)
	}
	if e.Text != nil {
		if err := checkText(*e.Text); err != nil {
			return Posted{}, err
		}
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.ownMessage(ctx, e.By, e.Item)
		if err != nil {
			return Posted{}, err
		}
		if n.answers != 0 && e.Text != nil && strings.TrimSpace(*e.Text) == "" {
			return Posted{}, refuse(Invalid, "an answer needs a text: `grelot drop %d` takes it back", n.id)
		}
		return w.edit(ctx, n, e)
	})
}

func (w work) edit(ctx context.Context, n node, e Edit) (Posted, error) {
	var title, text string
	changed, err := scanned(ctx, w, []any{&title, &text}, `update items set title = coalesce(?2, title), text = coalesce(?3, text), revision = revision + 1
			where id = ?1 and (title <> ?2 or text <> ?3) returning title, text`, n.id, e.Title, e.Text)
	if err != nil || !changed {
		return Posted{Item: n.id}, err
	}
	had, err := each[int64](ctx, w, "select agent from news where item = ?", n.id)
	if err != nil {
		return Posted{}, err
	}
	again, err := w.readOnce(ctx, n.id, rule.Changed)
	if err != nil {
		return Posted{}, err
	}
	calls, err := w.called(ctx, append(rule.Names(title), rule.Names(text)...))
	if err != nil {
		return Posted{}, err
	}
	called, cannot := rule.Event{By: e.By, Named: calls.who, Readers: n.readers}.Heard()
	called = slices.DeleteFunc(called, func(n rule.News) bool { return slices.Contains(had, n.Agent) })
	return w.tell(ctx, n.id, n.root, append(again, called...), cannot, calls)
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
		again, err := w.readOnce(ctx, id, rule.TakenBack)
		if err == nil {
			err = w.run(ctx, "delete from news where item = ?", id)
		}
		if err != nil {
			return Posted{}, err
		}
		return w.tell(ctx, n.id, n.root, again, nil, people{})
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
		err = refuse(Invalid, "item %d is no message", id)
	case !by.Is(n.author):
		err = refuse(NotYours, "somebody else wrote item %d: `grelot reply %d`", id, id)
	case n.takenBack:
		err = refuse(NotFound, "item %d was taken back", id)
	case w.now-n.created > millis(rule.ChangeWithin):
		err = refuse(TooLate, "item %d is more than an hour old: `grelot reply %d` reaches everybody who had it", id, id)
	}
	return n, err
}

// readOnce takes the news of an item from those who have read it, and returns what
// they get in its place.
func (w work) readOnce(ctx context.Context, id int64, why rule.Why) ([]rule.News, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (rule.News, error) {
		n := rule.News{Why: why}
		err := r.Scan(&n.Agent, &n.Wakes)
		return n, err
	}, takeRead, id, w.now)
}

const (
	takeRead = `delete from news where item = ?1 and printed_at is not null
		and agent in (select id from agents where ended_at is null or ends_at > ?2) returning agent, wakes`
)
