//go:build linux

package store_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/store"
)

func TestQueries(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	storetest.Queries(t, h.DB(), ".")
	noScan(t, h)
}

func noScan(t *testing.T, h *home) {
	t.Helper()
	for name, q := range store.Lists() {
		for _, table := range q.Tables {
			t.Run(name+", "+table, func(t *testing.T) { storetest.NoScan(t, h.DB(), table, q.SQL) })
		}
	}
}

// plan is how SQLite goes about a query.
func (h *home) plan(query string) string {
	h.t.Helper()
	var lines []string
	err := h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		lines, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (line string, err error) {
			var skip any
			err = r.Scan(&skip, &skip, &skip, &line)
			return line, err
		}, "explain query plan "+query, 2, 200, 1<<40, 50, "/workspace", "/workspace/", "/workspace0", 0, `["%word%", "%other%"]`, nil, 0, 1<<40, nil, 0, 1)
		return err
	})
	ok(h.t, err)
	return strings.Join(lines, "\n")
}

// measured is what SQLite notes about a store of 200,000 items, half of them answers
// in one root: a table, an index, and how many rows it has for each value.
const measured = `
agents|agents_ends|2000 1000
agents|agents_here|2000 40 20
agents|agents_session|2000 40 40 1
asked|asked|5000 5 1
asked|asked_open|2000 40 1
items|items_answers|100000 100000 1000
items|items_asks|2000 2 1
items|items_closes|100 1
items|items_left|40000 20
items|items_left_by|40000 2000
items|items_begun|200 2
items|items_called|100 10
items|items_first|100 1
items|items_free|50000 1
items|items_free_in|50000 500
items|items_unbegun|60000 1
items|items_unowned|60000 1000
items|items_untold|2000 100
items|items_owner|50000 500 100
items|items_author|200000 4000 1
items|items_ends|100000 100000
items|items_parent|100000 100000 100000
items|items_path|100000 2500 1 1
items|items_root|200000 2
items|items_work|2000 100 50 2
names|names|2000 1
needs|needs_day|100 2
needs|needs_item|60000 2
needs|needs_needed|60000 2
news|news_new|100000 2000 2000 1
news|news_page|50000 1000 50
news|sqlite_autoindex_news_1|100000 1 1
places|places_agent|5000 100
places|places_path|5000 200 1 1
versions|versions_aside|20000 20
versions|sqlite_autoindex_versions_1|20000 20 1
receivers|receivers|5000 5 1
receivers|receivers_agent|5000 100 1`

// The same for a large store, once SQLite has measured it: it changes its mind about
// the order of things then. An index can also lead to one root and still through all
// of its answers, so this looks at the plans too.
func TestQueries_large(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.put("analyze")
	h.put("delete from sqlite_stat1")
	for line := range strings.Lines(strings.TrimSpace(measured)) {
		f := strings.Split(strings.TrimSpace(line), "|")
		h.put("insert into sqlite_stat1(tbl, idx, stat) values(?, ?, ?)", f[0], f[1], f[2])
	}
	h.stop()
	h.open() // the numbers are read with the tables
	noScan(t, h)
	lists := store.Lists()
	for name, q := range map[string]struct{ list, want, not string }{
		"the end of a root looks only at its work and questions": {"what an end hangs on", "items_work", "items_root"},
		"a list of paths counts numbers, not texts":              {"what lies at a path", "COVERING INDEX items_path", "SCAN items"},
		"a search at a path looks only at what lies there":       {"what is found at a path", "SEARCH i USING INDEX items_root", "SCAN i "},
		"what one wrote is looked up":                            {"what one wrote", "items_author", "SCAN i "},
		"what is one's own is looked up":                         {"what is one's own", "items_owner", "SCAN i "},
		"what everyone was sent is looked up":                    {"what everyone was sent", "COVERING INDEX items_everyone", "SCAN items USING INTEGER"},
		"a search in that looks only at what lies there":         {"what is found with everyone", "SEARCH i USING INDEX items_root", "SCAN i "},
		"what was sent to one is looked up":                      {"what was sent to one", "receivers_agent", "SCAN t"},
		"the last word in a root is the end of an index":         {"a page of items", "SEARCH c USING INDEX items_root (root=?)", "B-TREE FOR ORDER BY"},
		"what lies in a root begins where the page does":         {"what lies in a root", "items_root (root=? AND rowid>?)", "B-TREE FOR ORDER BY"},
		"the next task at a path looks at what is free there":    {"the next task at a path", "items_free_in", "items_root"},
		"what waits at a path looks at the work there":           {"what waits at a path", "items_work", "items_root"},
		"what one has to do is looked up":                        {"the work of an agent", "items_owner (owner=? AND state=?)", "SCAN i "},
		"how much is left at a path is counted from its roots":   {"what is left at a path", "items_left", "items_root"},
		"how much is left of one is looked up":                   {"what is left by one", "items_left_by", "SCAN i "},
		"what a root leaves is its work and its questions":       {"what a root leaves", "items_asks", "items_root"},
		"the questions that wait for one are looked up":          {"how many questions wait for one", "asked_open", "SCAN"},
		"an answer looks only at what the same one has answered": {"what one has answered", "items_answers (answers=? AND author=?)", "items_author"},
		"what lies in an item is looked up by its number":        {"what lies in an item", "i USING INTEGER PRIMARY KEY (rowid=?)", "rowid>?"},
	} {
		if plan := h.plan(lists[q.list].SQL); !strings.Contains(plan, q.want) || strings.Contains(plan, q.not) {
			t.Errorf("%s: want %q and no %q in\n%s", name, q.want, q.not, plan)
		}
	}
}
