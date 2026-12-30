//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// facts are what the rules ask about an item, and what a refusal says of it.
type facts struct {
	rule.Item
	author   string // an agent, or a helper as agent/helper
	owner    string
	finisher string    // who finished or dropped it, empty when it was finished by itself
	answers  int64     // the item it answers, 0 for none
	open     []int64   // the unfinished work in it
	busy     []string  // the names of those who have begun it, or work in it
	finished time.Time // when that was
	since    time.Time // since when its owner has it
	asleep   time.Time // since when nothing can wake the owner
	turnEnds time.Time // but for a turn that counts until then
}

// into are the places for [factFields]. done puts what was read there where it belongs.
func (f *facts) into() (into []any, done func() error) {
	var created int64
	var busy, open string
	var finished, since, asleep, turnEnds maybe
	into = []any{
		&f.Author.Agent, &f.Author.Helper, &f.Writer, &f.author, &f.Owner, &f.owner, &f.Document, &f.Dropped, &f.State, &f.Asks, &f.Ended, &f.answers, &f.Voted, &f.Left, &f.TakenBack, &f.Begun, &f.Ready, &open, &f.Closed, &busy,
		&created, &f.finisher, &finished, &since, &asleep, &turnEnds,
	}
	return into, func() error {
		f.Created, f.finished, f.since, f.asleep, f.turnEnds = at(created), finished.Time, since.Time, asleep.Time, turnEnds.Time
		var all []struct {
			Name  string
			Agent int64
		}
		err := errors.Join(json.Unmarshal([]byte(busy), &all), json.Unmarshal([]byte(open), &f.open))
		slices.Sort(f.open)
		f.Open = len(f.open) > 0
		for _, b := range all {
			f.Busy, f.busy = append(f.Busy, b.Agent), append(f.busy, b.Name)
		}
		return err
	}
}

// refuse is the refusal of what by wants for a reason of the rules, nil when there is none.
func (f *facts) refuse(no rule.No, by rule.Who, now time.Time) error {
	says := Facts{}
	switch no {
	case "":
		return nil
	case rule.NotYours:
		says.Name = cmp.Or(f.owner, f.author)
		says.Name, _, _ = strings.Cut(says.Name, "/")
	case rule.HasOwner:
		says.Name, says.Since = f.owner, f.since
		if !now.Before(f.turnEnds) {
			says.Idle = f.asleep
		}
	case rule.StillOpen:
		return &Error{Code: StillOpen, Items: f.open}
	case rule.Voted:
		return &Error{Code: Voted, Items: []int64{f.answers}}
	case rule.HasBegun:
		if i := slices.IndexFunc(f.Busy, func(agent int64) bool { return agent != by.Agent }); i >= 0 {
			says.Name = f.busy[i]
		}
	case rule.WasDropped, rule.Finished:
		says.Name, says.Saved = f.finisher, f.finished
	}
	return refuse(errcode.Code(no), says)
}

// node is an item with what the rules ask about it.
type node struct {
	readers rule.Readers // of its root
	facts
	id     int64
	root   int64
	parent int64 // 0 for a root
	depth  int
	holds  bool // it is work, or a document that was not dropped
}

// hears is the news for the owner of work or a document about what somebody else does with it.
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
		into, done := n.into()
		err = r.Scan(append([]any{&n.id, &n.root, &n.parent, &n.depth, &n.readers.Author, &n.readers.Everybody, &sent}, into...)...)
		if err == nil {
			err = json.Unmarshal([]byte(sent), &n.readers.Sent)
		}
		if err == nil {
			err = done()
		}
		n.holds = n.Document || n.State != ""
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
	// factFields are what [facts] reads of an item i with its author a and its owner o.
	factFields = `i.author, i.helper, coalesce(i.saved_by, i.author), a.name || iif(i.helper = '', '', '/' || i.helper), coalesce(i.owner, 0), coalesce(o.name, ''),
			i.document = 1 and i.state is null, i.document = 1 and i.state is not null, iif(i.document = 1, '', coalesce(i.state, '')), i.asks = 1, i.asks = 1 and i.closed_at is not null, coalesce(i.answers, 0), i.asks = 0 and i.choices is not null, i.left_over = 1,
			i.taken_back_at is not null, i.begun_at is not null, i.ready_at is not null, ` + openNumbers + `, ` + closedNow + `, ` + busyIn + `,
			i.created_at, iif(i.finished_at is null and i.closed_at is null, '', coalesce((select f.name from moves m left join agents f on f.id = m.who where m.item = i.id order by m.id desc limit 1), '')), i.finished_at,
			iif(i.owner is null, null, ` + ownedSince + `), coalesce(o.missed_at, o.asleep_at), o.turn_ends_at`
	// ownedSince is since when the owner of an item has it.
	ownedSince = "coalesce(i.begun_at, (select max(m.happened_at) from moves m where m.item = i.id and m.what in ('taken', 'given', 'opened')), i.created_at)"
	// openIn counts the unfinished work in an item. Of one that lies in another only where it is work.
	openIn = `iif(i.parent is null, (select count(*) from items c indexed by items_work where c.root = i.id and c.state in ('idea', 'open') and c.id <> i.id),
			iif(i.state is null or i.document = 1, 0, (with` + inIt + ` select count(*) from below cross join items c on c.id = below.id where c.state in ('idea', 'open'))))`
	// openNumbers are fifty of them, of work.
	openNumbers = `iif(i.document = 0 and i.state in ('idea', 'open'), (select json_group_array(id) from (with` + inIt + ` select c.id from below cross join items c on c.id = below.id where c.state in ('idea', 'open') limit 50)), '[]')`
	// closedNow says that work was finished and has work in it, none of which was dropped in that step.
	closedNow = `iif(i.finished_at is null or i.document = 1, 0, (with` + inIt + ` select coalesce(max(c.state is not null and c.document = 0), 0) > coalesce(max(c.state = 'dropped' and c.document = 0 and c.finished_at = i.finished_at), 0)
			from below cross join items c on c.id = below.id))`
	// busyIn are those who have begun an item, or work in it.
	busyIn = `iif(i.document = 0 and i.state in ('idea', 'open'), (select json_group_array(json_object('Agent', u.id, 'Name', u.name)) from (select distinct g.id, g.name from items b indexed by items_begun cross join agents g on g.id = b.owner
			where b.root = i.root and b.state = 'open' and b.begun_at is not null
				and exists(with recursive up(id) as (select b.id union all select p.parent from up cross join items p on p.id = up.id where p.parent is not null) select 1 from up where id = i.id)) u), '[]')`
	ruleItem = `select i.id, i.root, coalesce(i.parent, 0), i.depth, r.author, r.path is not null or r.everyone = 1,
			(select json_group_array(v.agent) from receivers v where v.item = r.id), ` + factFields + `
		from items i join items r on r.id = i.root join agents a on a.id = i.author left join agents o on o.id = i.owner where i.id = ?`
	upFrom = `with recursive up(id, parent, n, author, helper, owner, holds) as (
			select id, parent, 0, author, helper, owner, (document = 1) = (state is null) from items where id = ?
			union all select i.id, i.parent, up.n + 1, i.author, i.helper, i.owner, (i.document = 1) = (i.state is null)
				from up cross join items i on i.id = up.parent)
		select id, author, helper, owner, holds from up order by n`
)
