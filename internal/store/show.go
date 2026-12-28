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

// How much of a list one call gives.
const (
	pageLimit = 50
	pageMost  = 200
	lineText  = 200  // characters of a text in a list
	insideMax = 1000 // items in one that is opened
	partText  = 4000 // characters of the text of each of them
)

const (
	lines   = "select " + itemFields + itemTables + "where " + readable + " and i.id < ?3 "
	newest  = " order by i.id desc limit ?4"
	linesAt = lines + "and i.parent is null and (i.path = ?5 or (i.path >= ?6 and i.path < ?7))" + newest
	linesTo = lines + "and i.parent is null and i.id in (select item from receivers where agent = ?5)" + newest
	linesBy = lines + "and i.author = ?5" + newest

	oneItem   = "select " + itemFields + itemTables + "where " + readable + " and i.id = ?3"
	allInside = `with recursive below(id) as (select id from items where parent = ?3 union all select c.id from below join items c on c.parent = below.id) select ` +
		itemFields + itemTables + "where " + readable + " and i.id in (select id from below) order by i.id limit ?4"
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
	Inside  []Item // all that lies in it, the oldest first
	Readers []Reader
	Item    Item
	More    bool // it holds more than Inside has
}

// Reader is one who has an item in its inbox, or had.
type Reader struct {
	Read  time.Time // zero while it has not
	Name  string
	Why   rule.Why
	Wakes bool
}

// Show opens an item, which moves the end of finished work.
func (s *Store) Show(ctx context.Context, by rule.Who, id int64) (Shown, error) {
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
		return w.shown(ctx, by.Agent, id)
	})
}

func (w work) shown(ctx context.Context, reader, id int64) (s Shown, err error) {
	items, err := w.items(ctx, oneItem, reader, whole, id)
	if err != nil || len(items) == 0 {
		return s, err
	}
	s.Item = items[0]
	if items, err = w.items(ctx, allInside, reader, partText, id, insideMax+1); err != nil {
		return s, err
	}
	s.Inside, s.More = items[:min(len(items), insideMax)], len(items) > insideMax
	s.Readers, err = sqlitestore.All(ctx, w, func(r *sql.Rows) (h Reader, err error) {
		var read maybe
		err = r.Scan(&h.Name, &h.Why, &h.Wakes, &read)
		h.Read = read.Time
		return h, err
	}, readersOf, id)
	return s, err
}

const (
	readersOf = `select coalesce(a.name, a.last_name), n.why, n.wakes, n.printed_at from news n join agents a on a.id = n.agent where n.item = ? order by a.id`
)
