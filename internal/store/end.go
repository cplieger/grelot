//go:build linux

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// ending is what the end of a root hangs on. It finds none that has ended already.
func (w work) ending(ctx context.Context, root int64) (r rule.Root, found bool, err error) {
	var finished, opened maybe
	var said, keep int64
	var some bool
	found, err = scanned(ctx, w, []any{&r.Unfinished, &finished, &said, &opened, &keep, &r.Document, &r.Dropped, &r.Everyone, &some}, endFacts, root)
	if err != nil || !found {
		return r, found, err
	}
	r.Finished, r.Opened, r.Said, r.Keep = finished.Time, opened.Time, at(said), time.Duration(keep)*time.Millisecond
	if some {
		r.Unread, err = w.unreadIn(ctx, root)
	}
	return r, true, err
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
	r, found, err := w.ending(ctx, root)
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
		select exists(select 1 from items i indexed by items_work where i.root = r.id and i.state in ('idea', 'open'))
				or exists(select 1 from items q indexed by items_asks where q.root = r.id and q.asks = 1 and q.closed_at is null),
			(select max(i.rests_at) from items i indexed by items_work where i.root = r.id and i.state is not null and i.document = 0),
			r.said_at, r.opened_at, coalesce(r.keep, 0),
			exists(select 1 from items d indexed by items_documents where d.root = r.id and d.document = 1 and d.state is null
				and not exists(with recursive up(id, parent, is_work) as (select u.id, u.parent, u.state is not null and u.document = 0 from items u where u.id = d.parent
						union all select u.id, u.parent, u.state is not null and u.document = 0 from up cross join items u on u.id = up.parent where not up.is_work)
					select 1 from up where is_work)),
			exists(select 1 from items d indexed by items_work where d.root = r.id and d.state = 'dropped' and d.document = 1), r.everyone, r.path is null and r.everyone = 0
		from items r where r.id = ? and r.parent is null and r.left_over = 0`
	// the news of one agent first: it has less to read than a root can hold
	stillToRead = `select iif(a.ended_at is null, null, a.ends_at)
		from (select agent from receivers where item = ?1 union select author from items where id = ?1) v join agents a on a.id = v.agent
		where exists(select 1 from news n cross join items i on i.id = n.item where n.agent = v.agent and n.printed_at is null and i.root = ?1)`
)
