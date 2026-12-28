//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"strings"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Page says which part of a list one wants.
type Page struct {
	Before int64 // the last number of the page before, 0 for the first page
	Limit  int   // 50 when 0, at most 200
}

// List is a page of items, the newest first, each with the beginning of its text.
type List struct {
	Items []Item
	More  bool
}

// Part says which of the items in an opened one one wants.
type Part struct {
	After int64 // the last number of the part before, 0 for the first part
	Limit int   // 200 when 0, at most 1,000
}

// How much of a list one call gives.
const (
	pageLimit = 50
	pageMost  = 200
	lineText  = 200 // characters of a text in a list
	partLimit = 200
	partMost  = 1000
	partText  = 4000 // characters of a text in an item that is opened
)

const (
	lines = itemFields + itemTables + "where "
	// The numbers first, from an index: a text is only read for what is on the page.
	linesAt = "select " + lines + `i.id in (select id from items indexed by items_path
			where path >= ?5 and path < ?7 and (path = ?5 or path >= ?6) and id < ?3 order by id desc limit ?4)
		and ` + readable + " order by i.id desc"
	linesTo = "select " + lines + `i.id in (select r.id from receivers t cross join items r on r.id = t.item
			where t.agent = ?5 and t.item < ?3 and ` + readable + ` order by t.item desc limit ?4) order by i.id desc`
	linesBy = "select " + lines + readable + " and i.id < ?3 and i.author = ?5 order by i.id desc limit ?4"

	oneItem    = "select " + lines + readable + " and i.id = ?3"
	insideRoot = "select " + itemFields + " from items i indexed by items_root" + itemJoins + "where " + readable + " and i.root = ?3 and i.id <> ?3 and i.id > ?5 order by i.id limit ?4"
	insideItem = "with recursive below(id) as (select id from items where parent = ?3 union all select c.id from below cross join items c on c.parent = below.id) select " +
		lines + readable + " and i.id in (select id from below) and +i.id > ?5 order by i.id limit ?4"
)

// At lists what lies at a path and below it.
func (s *Store) At(ctx context.Context, reader int64, path string, p Page) (List, error) {
	if err := checkPath(path); err != nil {
		return List{}, err
	}
	below := strings.TrimSuffix(path, "/") + "/"
	return seen(ctx, s, func(ctx context.Context, w work) (List, error) {
		return w.list(ctx, reader, p, linesAt, path, below, below[:len(below)-1]+"0") // 0 comes right behind the slash
	})
}

// With lists what was sent to an agent, or to the user.
func (s *Store) With(ctx context.Context, reader int64, name string, p Page) (List, error) {
	return s.of(ctx, reader, name, p, linesTo)
}

// By lists what an agent, or the user, has written, answers too.
func (s *Store) By(ctx context.Context, reader int64, name string, p Page) (List, error) {
	return s.of(ctx, reader, name, p, linesBy)
}

func (s *Store) of(ctx context.Context, reader int64, name string, p Page, query string) (List, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (List, error) {
		c, err := w.called(ctx, []string{name})
		if err != nil {
			return List{}, err
		}
		if len(c.who) == 0 {
			return List{}, refuse(NotFound, "nobody is called @%s: `grelot who` lists all agents", name)
		}
		return w.list(ctx, reader, p, query, c.who[0].Agent)
	})
}

func (w work) list(ctx context.Context, reader int64, p Page, query string, args ...any) (List, error) {
	if _, err := w.living(ctx, reader); err != nil {
		return List{}, err
	}
	limit := min(cmp.Or(max(p.Limit, 0), pageLimit), pageMost)
	items, err := w.items(ctx, query, append([]any{reader, lineText, cmp.Or(p.Before, math.MaxInt64), limit + 1}, args...)...)
	return List{Items: items[:min(len(items), limit)], More: len(items) > limit}, err
}

func (w work) items(ctx context.Context, query string, args ...any) ([]Item, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (Item, error) { return scanItem(r) }, query, args...)
}

// Shown is an opened item.
type Shown struct {
	Inside  []Item // a part of what lies in it, the oldest first
	Readers []Reader
	Item    Item
	More    bool // more follows after Inside
}

// Reader is one who has an item in its inbox, or had.
type Reader struct {
	Read  time.Time // zero while it has not
	Name  string
	Why   rule.Why
	Wakes bool
}

// Show opens an item, which moves the end of finished work.
func (s *Store) Show(ctx context.Context, by rule.Who, id int64, p Part) (Shown, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Shown, error) {
		if _, err := w.speaker(ctx, by); err != nil {
			return Shown{}, err
		}
		n, err := w.item(ctx, by.Agent, id)
		if err == nil {
			err = w.run(ctx, "update items set opened_at = ? where id = ?", w.now, n.root)
		}
		if err == nil {
			err = w.reckon(ctx, n.root)
		}
		if err != nil {
			return Shown{}, err
		}
		return w.shown(ctx, by.Agent, n, p)
	})
}

func (w work) shown(ctx context.Context, reader int64, n node, p Part) (s Shown, err error) {
	items, err := w.items(ctx, oneItem, reader, whole, n.id)
	if err != nil || len(items) == 0 {
		return s, err
	}
	s.Item = items[0]
	inside := insideItem
	if n.parent == 0 {
		inside = insideRoot
	}
	limit := min(cmp.Or(max(p.Limit, 0), partLimit), partMost)
	if items, err = w.items(ctx, inside, reader, partText, n.id, limit+1, p.After); err != nil {
		return s, err
	}
	s.Inside, s.More = items[:min(len(items), limit)], len(items) > limit
	s.Readers, err = sqlitestore.All(ctx, w, func(r *sql.Rows) (h Reader, err error) {
		var read maybe
		err = r.Scan(&h.Name, &h.Why, &h.Wakes, &read)
		h.Read = read.Time
		return h, err
	}, readersOf, n.id)
	return s, err
}

const readersOf = `select a.name, n.why, n.wakes, n.printed_at from news n join agents a on a.id = n.agent where n.item = ? order by a.id`
