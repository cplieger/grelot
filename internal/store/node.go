//go:build linux

package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// node is an item with what the rules ask about it.
type node struct {
	author    rule.Who
	readers   rule.Readers // of its root
	id        int64
	root      int64
	parent    int64 // 0 for a root
	answers   int64
	created   int64
	depth     int
	holds     bool // it is work or a document
	takenBack bool
}

// item is an item that the reader can read. Its refusal does not tell one that is
// not there from one that the reader cannot read.
func (w work) item(ctx context.Context, reader, id int64) (node, error) {
	n, found, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (n node, err error) {
		var sent string
		err = r.Scan(&n.id, &n.root, &n.parent, &n.answers, &n.depth, &n.author.Agent, &n.author.Helper, &n.holds, &n.takenBack, &n.created,
			&n.readers.Author, &n.readers.Everybody, &sent)
		if err == nil {
			err = json.Unmarshal([]byte(sent), &n.readers.Sent)
		}
		return n, err
	}, ruleItem, id)
	if err != nil {
		return n, err
	}
	if !found || !n.readers.Can(reader) {
		return n, refuse(NotFound, "there is no item %d that you can read", id)
	}
	return n, nil
}

// above are the item and all it lies in, the nearest first.
func (w work) above(ctx context.Context, id int64) (above []rule.Above, ids []int64, err error) {
	err = sqlitestore.Each(ctx, w, func(r *sql.Rows) error {
		var a rule.Above
		var i int64
		scanned := r.Scan(&i, &a.Author.Agent, &a.Author.Helper, &a.Owner, &a.Holds)
		above, ids = append(above, a), append(ids, i)
		return scanned
	}, upFrom, id)
	return above, ids, err
}

const (
	ruleItem = `select i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), i.depth, i.author, i.helper, i.state is not null or i.document = 1,
			i.taken_back_at is not null, i.created_at, r.author, r.path is not null or r.everyone = 1,
			(select json_group_array(v.agent) from receivers v where v.item = r.id)
		from items i join items r on r.id = i.root where i.id = ?`
	upFrom = `with recursive up(id, parent, n, author, helper, owner, holds) as (
			select id, parent, 0, author, helper, owner, state is not null or document = 1 from items where id = ?
			union all select i.id, i.parent, up.n + 1, i.author, i.helper, i.owner, i.state is not null or i.document = 1
				from up cross join items i on i.id = up.parent)
		select id, author, helper, owner, holds from up order by n`
)
