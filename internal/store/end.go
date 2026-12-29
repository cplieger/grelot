//go:build linux

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// ending is what the end of a root hangs on. alone says that nothing in it leaves
// anything behind: no work and no question.
func (w work) ending(ctx context.Context, root int64) (r rule.Root, alone, found bool, err error) {
	var finished, opened maybe
	var said, keep int64
	var some bool
	found, err = scanned(ctx, w, []any{&r.Unfinished, &finished, &said, &opened, &keep, &r.Document, &r.Holds, &r.Dropped, &some, &alone}, endFacts, root)
	if err != nil || !found {
		return r, alone, found, err
	}
	r.Finished, r.Opened, r.Said, r.Keep = finished.Time, opened.Time, at(said), time.Duration(keep)*time.Millisecond
	if some {
		r.Unread, err = w.unreadIn(ctx, root)
	}
	return r, alone, true, err
}

// unreadIn are those a root is private to, its author too, who have still to read
// something in it.
func (w work) unreadIn(ctx context.Context, root int64) ([]rule.Unread, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (rule.Unread, error) {
		var until maybe
		err := r.Scan(&until)
		return rule.Unread{Until: until.Time}, err
	}, stillToRead, root)
}

// reckon works out anew when a root ends. Whatever changes something in a root
// calls it.
func (w work) reckon(ctx context.Context, root int64) error {
	r, _, found, err := w.ending(ctx, root)
	if err != nil || !found {
		return err
	}
	var end any
	if t, ends := r.Ends(); ends {
		end = t.UnixMilli()
	}
	return w.run(ctx, "update items set ends_at = ?2 where id = ?1 and ends_at is not ?2", root, end)
}

const (
	endFacts = `
		select exists(select 1 from items i indexed by items_work where i.root = r.id and i.state in ('idea', 'open')
					and not exists(select 1 from items c indexed by items_parent where c.parent = i.id and c.state is not null and c.document = 0))
				or exists(select 1 from items q indexed by items_asks where q.root = r.id and q.asks = 1 and q.closed_at is null),
			(select max(i.finished_at) from items i indexed by items_work where i.root = r.id and i.state is not null and i.document = 0),
			max(r.said_at, coalesce((select max(q.closed_at) from items q indexed by items_asks where q.root = r.id and q.asks = 1), 0)),
			r.opened_at, coalesce(r.keep, 0), r.document = 1 and r.state is null,
			exists(select 1 from items d indexed by items_documents where d.root = r.id and d.document = 1 and d.state is null),
			exists(select 1 from items d indexed by items_work where d.root = r.id and d.state = 'dropped' and d.document = 1), r.path is null and r.everyone = 0,
			not exists(select 1 from items i indexed by items_work where i.root = r.id and i.state is not null and i.document = 0)
				and not exists(select 1 from items q indexed by items_asks where q.root = r.id and q.asks = 1)
		from items r where r.id = ? and r.parent is null`
	// the news of one agent first: it has less to read than a root can hold
	stillToRead = `select iif(a.ended_at is null, null, a.ends_at)
		from (select agent from receivers where item = ?1 union select author from items where id = ?1) v join agents a on a.id = v.agent
		where exists(select 1 from news n cross join items i on i.id = n.item where n.agent = v.agent and n.printed_at is null and i.root = ?1)`
)
