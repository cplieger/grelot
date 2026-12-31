//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/core/errcode"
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
	Given   Given
	Left    Unread // what the page had no room for
	// Unarmed says that the store could only read: [Store.Rearm] lets the next wake come.
	Unarmed bool
}

// Given says what a page gave out: all that was new, up to a number among the news
// that wake and to one among the others.
type Given struct {
	Mark   string // of the store that gave it
	Agent  int64  // whose it is
	Waking int64
	Quiet  int64
	Page   int64 // the last page that was printed before this one was given out
}

// entryCost is what an entry takes in a page beside its title, its text and its receivers.
const entryCost = 100

const (
	entryFields = "select " + itemFields + ", n.why, n.wakes, n.id from news n cross join items i on i.id = n.item" + itemJoins + "where n.agent = ?1 and " + readable
	newEntries  = entryFields + " and n.printed_at is null order by n.wakes desc, n.id limit 200"
	lastEntries = entryFields + " and n.page = (select page from agents where id = ?1) order by n.wakes desc, n.id"
)

// Most is how much of an inbox is given out at once. Without a number of items the bytes count alone.
type Most struct{ Bytes, Items int }

// Inbox gives out what is new for an agent, up to this much and at least one
// item, and arms the next wake. It gives the same again until [Store.Printed] says
// that the agent has it.
func (s *Store) Inbox(ctx context.Context, agent int64, most Most) (Inbox, error) {
	return left(ctx, s, func(ctx context.Context, w work, leave bool) (Inbox, error) {
		if err := w.armed(ctx, agent, leave); err != nil {
			return Inbox{}, err
		}
		in, err := w.page(ctx, agent, most)
		in.Given.Agent, in.Unarmed = agent, !leave
		if err == nil {
			_, err = scanned(ctx, w, []any{&in.Given.Mark, &in.Given.Page}, "select (select mark from clock), page from agents where id = ?", agent)
		}
		if err != nil {
			return Inbox{}, err
		}
		in.Left, err = w.unread(ctx, agent)
		for _, e := range in.Entries {
			if e.Wakes {
				in.Left.Waking--
			} else {
				in.Left.Quiet--
			}
		}
		return in, err
	})
}

// Printed notes that a page of its inbox was printed for the agent of a session. All
// of it that is still new is read now, but not what has changed since it was given
// out: that is news again.
func (s *Store) Printed(ctx context.Context, on Session, g Given) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		if err := w.marked(ctx, g.Mark); err != nil {
			return err
		}
		me, err := w.caller(ctx, on)
		if err == nil && me.ID != g.Agent {
			err = invalid("page", errcode.FieldUnknown)
		}
		if err != nil {
			return err
		}
		read, err := each[int64](ctx, w, readNews, me.ID, w.now, g.Waking, g.Quiet)
		if err != nil || len(read) == 0 {
			return err
		}
		err = w.run(ctx, rereadNews, me.ID, g.Waking, g.Quiet, g.Page)
		if err == nil {
			err = w.run(ctx, "update agents set page = page + 1 where id = ?", me.ID)
		}
		if err != nil {
			return err
		}
		w.happened("inbox.page.read", "agent", me.Name, "items", len(read))
		return w.reckonAll(ctx, privateRoots, list(read)) // they may have waited for this one
	})
}

// Again gives the last page that was printed once more, without what has changed or
// ended since.
func (s *Store) Again(ctx context.Context, agent int64) (Inbox, error) {
	return left(ctx, s, func(ctx context.Context, w work, leave bool) (Inbox, error) {
		if err := w.armed(ctx, agent, leave); err != nil {
			return Inbox{}, err
		}
		page, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (Entry, error) {
			e, _, err := w.scanEntry(r)
			return e, err
		}, lastEntries, agent, whole)
		if err != nil {
			return Inbox{}, err
		}
		left, err := w.unread(ctx, agent)
		return Inbox{Entries: page, Left: left, Unarmed: !leave}, err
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

// page reads what is new until that much is used up. It keeps the order, so a
// large item is not passed over.
func (w work) page(ctx context.Context, agent int64, most Most) (in Inbox, err error) {
	rows, err := w.QueryContext(ctx, newEntries, agent, whole)
	if err != nil {
		return in, err
	}
	defer rows.Close()
	for bytes := most.Bytes; (most.Items == 0 || len(in.Entries) < most.Items) && rows.Next(); {
		e, id, err := w.scanEntry(rows)
		if err != nil {
			return in, err
		}
		for _, name := range e.Item.At.To {
			bytes -= len(name) + len(`"",`)
		}
		if bytes -= len(e.Item.Title) + len(e.Item.Text) + entryCost; bytes < 0 && len(in.Entries) > 0 {
			break
		}
		in.Entries = append(in.Entries, e)
		if e.Wakes {
			in.Given.Waking = id
		} else {
			in.Given.Quiet = id
		}
	}
	return in, rows.Err()
}

func (w work) scanEntry(r *sql.Rows) (e Entry, news int64, err error) {
	e.Item, err = w.scanItem(r, &e.Why, &e.Wakes, &news)
	return e, news, err
}

const (
	readNews = `update news set printed_at = ?2, page = (select page + 1 from agents where id = ?1)
		where agent = ?1 and printed_at is null and id <= iif(wakes = 1, ?3, ?4) returning item`
	// what another page gave out as well, and was printed since
	rereadNews = `update news set page = (select page + 1 from agents where id = ?1)
		where agent = ?1 and page > ?4 and id <= iif(wakes = 1, ?2, ?3)`
	privateRoots = `select distinct r.id from items i join items r on r.id = i.root
		where i.id in (select value from json_each(?)) and r.path is null and r.everyone = 0`
)

const countUnread = `select count(*) filter (where n.wakes = 1), count(*) filter (where n.wakes = 0)
		from news n join items i on i.id = n.item join items r on r.id = i.root where n.agent = ?1 and n.printed_at is null and ` + readable
