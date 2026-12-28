//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Entry is one item in an inbox.
type Entry struct {
	Why   rule.Why
	Item  Item
	Wakes bool
}

// Unread counts what an agent has not read.
type Unread struct {
	Waking int
	Quiet  int
}

// Inbox is a page of what is new for an agent, what woke it first.
type Inbox struct {
	Entries []Entry
	Left    Unread // what the page had no room for
}

// entryCost is what an entry takes in a page beside its title and text.
const entryCost = 100

const (
	entryFields = "select " + itemFields + ", n.why, n.wakes, n.id" + itemTables + "join news n on n.item = i.id where n.agent = ?1 and " + readable
	newEntries  = entryFields + " and n.printed_at is null order by n.wakes desc, n.id limit 200"
	lastEntries = entryFields + " and n.page = (select page from agents where id = ?1) order by n.wakes desc, n.id"
)

// Inbox gives out what is new for an agent, up to this many bytes and at least one
// item. What it gives out is read from then on, and the next wake is armed.
func (s *Store) Inbox(ctx context.Context, agent int64, bytes int) (Inbox, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Inbox, error) {
		if err := w.armed(ctx, agent); err != nil {
			return Inbox{}, err
		}
		page, ids, err := w.page(ctx, agent, bytes)
		if err != nil {
			return Inbox{}, err
		}
		if len(ids) > 0 {
			err = w.printed(ctx, agent, page, ids)
		}
		if err != nil {
			return Inbox{}, err
		}
		left, err := w.unread(ctx, agent)
		return Inbox{Entries: page, Left: left}, err
	})
}

// Again gives the last page once more, without what has changed or ended since.
func (s *Store) Again(ctx context.Context, agent int64) (Inbox, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Inbox, error) {
		if err := w.armed(ctx, agent); err != nil {
			return Inbox{}, err
		}
		page, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (Entry, error) {
			e, _, err := scanEntry(r)
			return e, err
		}, lastEntries, agent, whole)
		if err != nil {
			return Inbox{}, err
		}
		left, err := w.unread(ctx, agent)
		return Inbox{Entries: page, Left: left}, err
	})
}

// Unread counts what is new for an agent.
func (s *Store) Unread(ctx context.Context, agent int64) (Unread, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (Unread, error) {
		if _, err := w.living(ctx, agent); err != nil {
			return Unread{}, err
		}
		return w.unread(ctx, agent)
	})
}

func (w work) unread(ctx context.Context, agent int64) (n Unread, err error) {
	_, err = scanned(ctx, w, []any{&n.Waking, &n.Quiet}, countUnread, agent)
	return n, err
}

// page reads what is new until the bytes are used up. It keeps the order, so a
// large item is not passed over.
func (w work) page(ctx context.Context, agent int64, bytes int) (page []Entry, ids []int64, err error) {
	rows, err := w.QueryContext(ctx, newEntries, agent, whole)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, id, err := scanEntry(rows)
		if err != nil {
			return nil, nil, err
		}
		if bytes -= len(e.Item.Title) + len(e.Item.Text) + entryCost; bytes < 0 && len(page) > 0 {
			break
		}
		page, ids = append(page, e), append(ids, id)
	}
	return page, ids, rows.Err()
}

func scanEntry(r *sql.Rows) (e Entry, news int64, err error) {
	e.Item, err = scanItem(r, &e.Why, &e.Wakes, &news)
	return e, news, err
}

// printed marks a page as read. What was sent to certain agents may have waited
// for this one.
func (w work) printed(ctx context.Context, agent int64, page []Entry, ids []int64) error {
	n, _, err := one[int64](ctx, w, "update agents set page = page + 1 where id = ? returning page", agent)
	if err == nil {
		err = w.run(ctx, "update news set printed_at = ?, page = ? where id in (select value from json_each(?))", w.now, n, list(ids))
	}
	if err != nil {
		return err
	}
	done := map[int64]bool{}
	for _, e := range page {
		if e.Item.At.Path != "" || e.Item.At.Everyone || done[e.Item.Root] {
			continue
		}
		done[e.Item.Root] = true
		if err := w.reckon(ctx, e.Item.Root); err != nil {
			return err
		}
	}
	return nil
}

const (
	countUnread = `select count(*) filter (where n.wakes = 1), count(*) filter (where n.wakes = 0)
		from news n join items i on i.id = n.item join items r on r.id = i.root where n.agent = ?1 and n.printed_at is null and ` + readable
)
