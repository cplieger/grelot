//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Emptied is what [Store.Empty] did.
type Emptied struct {
	Messages, Names            int64 // gone, and the names of those who were there
	Work, Documents, Questions int64 // still there: Questions are those to the user
}

// Empty ends all talk and every name at once, and all of it or nothing. What stays is work, documents with their older versions, the
// questions to the user with all that the user said to them, and what is left of what has ended. A message in which some of that
// lies stays as its place, without a word. Nobody has the unfinished work and the documents any more, but for what the user has.
// Every session registers anew, as somebody new. What the user follows and has not read stays theirs.
func (s *Store) Empty(ctx context.Context) (e Emptied, err error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Emptied, error) {
		stays, err := w.staying(ctx)
		if err != nil {
			return e, err
		}
		shells, err := each[int64](ctx, w, holdStaying, list(stays))
		if err == nil {
			_, err = scanned(ctx, w, []any{&e.Messages, &e.Names, &e.Work, &e.Documents, &e.Questions}, countEmptied, list(stays))
		}
		for _, wipe := range []string{
			"delete from versions where item in (select value from json_each(?1))", "delete from moves where item in (select value from json_each(?1))",
			"update items set title = '', text = '', answers = null, choices = null, rows = null, taken_back_at = coalesce(taken_back_at, ?2), " + plain + " where id in (select value from json_each(?1)) and ?2 > 0",
		} {
			err = w.runIf(ctx, err, wipe, list(shells), w.now)
		}
		err = w.runIf(ctx, err, "delete from items where id not in (select value from json_each(?1) union all select value from json_each(?2))", list(stays), list(shells))
		err = w.runIf(ctx, err, "insert into moves(item, happened_at, who, what) select id, ?, owner, 'free' from items where "+ownedByAgent, w.now)
		err = w.runIf(ctx, err, "update items set owner = null, begun_at = null, free_at = ?, told_at = null, freed_by = null where "+ownedByAgent, w.now)
		err = w.runIf(ctx, err, "update agents set ended_at = coalesce(ended_at, ?1), ends_at = min(ends_at, ?1), turn_ends_at = null, signalled_at = null, before = null, asleep_at = coalesce(asleep_at, ?1) where id > 1", w.now)
		for _, all := range []string{"names where agent > 1", "news where agent > 1", "places where agent > 1", "storewire_answers"} {
			err = w.runIf(ctx, err, "delete from "+all)
		}
		err = w.runIf(ctx, err, "update clock set mark = "+newMark)
		err = w.runIf(ctx, err, wipes, w.now)
		if err != nil {
			return e, err
		}
		err = w.recountUser(ctx)
		if err != nil {
			return e, err
		}
		return e, w.reckonAll(ctx, "select id from items where parent is null and left_over = 0")
	})
}

// recountUser counts anew what waits for the user: the word of an agent behind theirs can be gone.
func (w work) recountUser(ctx context.Context) error {
	waiting, err := each[int64](ctx, w, waitForUser)
	for _, q := range waiting {
		if err == nil {
			err = w.recount(ctx, &wave{}, q, rule.User)
		}
	}
	return err
}

// staying are the items that [Store.Empty] keeps. A question among agents that unfinished work waits for stays too, taken back:
// whoever takes the work sees what it lacks, and decides.
func (w work) staying(ctx context.Context) (all []int64, err error) {
	open, err := each[int64](ctx, w, neededTalk)
	for _, id := range open {
		err = w.runIf(ctx, err, "update items set taken_back_at = ? where id = ?", w.now, id)
		if err == nil {
			err = w.closes(ctx, &wave{}, id)
		}
	}
	if err != nil {
		return nil, err
	}
	all, err = each[int64](ctx, w, stayAlways)
	if err != nil {
		return nil, err
	}
	asked, err := each[int64](ctx, w, "select distinct q.root from items q indexed by items_asks where q.asks = 1 and q.left_over = 0 and "+toUser)
	for _, root := range asked {
		if err != nil {
			break
		}
		var words []int64
		words, err = each[int64](ctx, w, "select id from ("+leftWords+")", root)
		all = append(all, words...)
	}
	return append(all, open...), err
}

const (
	ownedByAgent = "owner > 1 and (state in ('idea', 'open') or document = 1)"
	stayAlways   = "select q.id from items q where q.left_over = 1 or q.state is not null or q.document = 1 or q.asks = 1 and " + toUser
	waitForUser  = "select q.id from asked a indexed by asked_open join items q on q.id = a.item where a.who = 1 and a.waits = 1 and q.closed_at is null"
	neededTalk   = `select distinct q.id from needs n join items i on i.id = n.item join items q on q.id = n.needed
		where i.state in ('idea', 'open') and n.met_at is null and n.dropped_at is null and q.asks = 1 and q.closed_at is null and not ` + toUser
	// holdStaying are the messages above what stays.
	holdStaying = `with recursive stays(id) as materialized (select value from json_each(?1)),
			up(id) as (select i.parent from stays s join items i on i.id = s.id where i.parent is not null union select i.parent from up join items i on i.id = up.id where i.parent is not null)
		select id from up where id not in (select id from stays)`
	countEmptied = `select (select count(*) from items where id not in (select value from json_each(?1))),
			(select count(*) from agents where id > 1 and ended_at is null),
			(select count(*) from items where state is not null and document = 0), (select count(*) from items where document = 1),
			(select count(*) from items q where q.asks = 1 and ` + toUser + `)`
)
