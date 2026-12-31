//go:build linux

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Stock is how much there is.
type Stock struct {
	Oldest    time.Time // when the oldest unread that wakes came, zero without any
	Items     []OfKind
	Unowned   int // work that is to be done and that nobody has
	Questions int // to the user, without an answer
	Unread    int // what wakes agents that are there
}

// OfKind is how many items are of one kind and stand in one way.
type OfKind struct {
	Kind, State string
	N           int
}

// Count counts what is there. It reads small indexes, and of the items only the work that nobody has begun and what was dropped.
func (s *Store) Count(ctx context.Context) (Stock, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (c Stock, err error) {
		c.Items, err = sqlitestore.All(ctx, w, func(r *sql.Rows) (o OfKind, err error) {
			err = r.Scan(&o.Kind, &o.State, &o.N)
			return o, err
		}, stock)
		if err == nil {
			c.Unowned, _, err = one[int](ctx, w, "select count(*) from items indexed by items_unbegun where state = 'open' and begun_at is null and owner is null")
		}
		if err == nil {
			c.Questions, _, err = one[int](ctx, w, waitForOne, rule.User)
		}
		if err == nil {
			var oldest maybe
			_, err = scanned(ctx, w, []any{&c.Unread, &oldest}, "select count(*), min(n.came_at) from news n join agents a on a.id = n.agent where n.printed_at is null and n.wakes = 1 and a.ended_at is null and a.id > 1")
			c.Oldest = oldest.Time
		}
		return c, err
	})
}

// stock gives each kind and state, also with none.
const stock = `with work(state, n) as (
		select state, count(*) from items indexed by items_work where state is not null and state <> 'open' group by state
		union all select 'taken', count(*) from items indexed by items_begun where state = 'open' and begun_at is not null
		union all select case when ready_at is null then 'waiting' when owner is null then 'free' else 'given' end, count(*) from items indexed by items_unbegun where state = 'open' and begun_at is null group by 1),
	dropped(n) as (select count(*) from items indexed by items_work where state = 'dropped' and document = 1),
	open_documents(n) as (select count(*) from items indexed by items_documents where document = 1 and state is null),
	places(n) as (select count(*) from items indexed by items_places where left_over = 1 and asks = 0 and state is null),
	questions(closed, n) as (select closed_at is not null, count(*) from items indexed by items_asks where asks = 1 group by 1)
	select 'work', s.value, coalesce((select n from work where state = s.value), 0) - iif(s.value = 'dropped', (select n from dropped), 0) from json_each('["idea","waiting","free","given","taken","done","dropped"]') s
	union all select 'document', 'open', n from open_documents
	union all select 'document', 'dropped', n from dropped
	union all select 'question', 'open', coalesce((select n from questions where not closed), 0)
	union all select 'question', 'closed', coalesce((select n from questions where closed), 0)
	union all select 'message', 'left', n from places
	union all select 'message', 'open', (select count(*) from items) - (select n from places) - (select coalesce(sum(n), 0) from work) - (select n from open_documents) - (select coalesce(sum(n), 0) from questions)`
