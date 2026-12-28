//go:build linux

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// node is an item with what the rules ask about it.
type node struct {
	readers rule.Readers // of its root
	owner   string       // the name of who has it or dropped it, else of its author
	changed time.Time    // when that was, for one that was dropped
	rule.Item
	id      int64
	root    int64
	parent  int64 // 0 for a root
	answers int64
	depth   int
	holds   bool // it is work, or a document that was not dropped
}

// refuse is the refusal for a reason of the rules, nil when there is none.
func (n *node) refuse(no rule.No) error { return because(no, n.owner, n.changed) }

// because is the refusal for a reason of the rules about an item that an agent has or wrote, or
// dropped then.
func because(no rule.No, who string, dropped time.Time) error {
	switch no {
	case "":
		return nil
	case rule.NotYours, rule.HasOwner:
		return refuse(errcode.Code(no), Facts{Name: who})
	case rule.WasDropped:
		return refuse(errcode.Code(no), Facts{Name: who, Saved: dropped})
	}
	return refuse(errcode.Code(no), Facts{})
}

// hears is the news for the owner of a document about what somebody else does with it.
func (n *node) hears(by rule.Who, why rule.Why) []rule.News {
	if n.Owner == 0 || n.Owner == by.Agent {
		return nil
	}
	return []rule.News{{Agent: n.Owner, Why: why, Wakes: true}}
}

// item is an item that the reader can read. Its refusal does not tell one that is
// not there from one that the reader cannot read.
func (w work) item(ctx context.Context, reader, id int64) (node, error) {
	n, found, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (n node, err error) {
		var sent string
		var created, changed int64
		err = r.Scan(&n.id, &n.root, &n.parent, &n.answers, &n.depth, &n.Author.Agent, &n.Author.Helper, &n.Owner, &n.Document, &n.Dropped, &n.Work, &n.holds,
			&n.TakenBack, &created, &n.owner, &changed, &n.readers.Author, &n.readers.Everybody, &sent)
		n.Created, n.changed = at(created), at(changed)
		if err == nil {
			err = json.Unmarshal([]byte(sent), &n.readers.Sent)
		}
		return n, err
	}, ruleItem, id)
	if err != nil {
		return n, err
	}
	if !found || !n.readers.Can(reader) {
		return n, refuse(NoItem, Facts{})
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
	ruleItem = `select i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), i.depth, i.author, i.helper, coalesce(i.owner, 0), i.document = 1 and i.state is null, i.document = 1 and i.state is not null,
			i.document = 0 and i.state is not null or i.asks = 1, (i.document = 1) = (i.state is null),
			i.taken_back_at is not null, i.created_at, a.name, coalesce(i.changed_at, i.created_at), r.author, r.path is not null or r.everyone = 1,
			(select json_group_array(v.agent) from receivers v where v.item = r.id)
		from items i join items r on r.id = i.root join agents a on a.id = coalesce(i.owner, iif(i.document = 1 and i.state is not null, i.changed_by, null), i.author) where i.id = ?`
	upFrom = `with recursive up(id, parent, n, author, helper, owner, holds) as (
			select id, parent, 0, author, helper, owner, (document = 1) = (state is null) from items where id = ?
			union all select i.id, i.parent, up.n + 1, i.author, i.helper, i.owner, (i.document = 1) = (i.state is null)
				from up cross join items i on i.id = up.parent)
		select id, author, helper, owner, holds from up order by n`
)
