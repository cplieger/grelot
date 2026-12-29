//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// What is left of a root for [rule.LeftFor], each with left_over set: the lines, which are its finished work without
// their text and its questions to the user, each with an end of its own; what the user said in such a question, as
// answers to it; and the root itself, which says where that was and who can read it, and has no words unless it is a
// line too.

// leave ends a root. What has to be left of it is left, and all else goes.
func (w work) leave(ctx context.Context, root int64) error {
	lines, err := each[int64](ctx, w, leftLines, root)
	if err != nil || len(lines) == 0 {
		return w.runIf(ctx, err, endRoot, root)
	}
	type word struct {
		ID, In int64
	}
	words, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (v word, err error) {
		err = r.Scan(&v.ID, &v.In)
		return v, err
	}, leftWords, root, list(lines))
	err = w.runIf(ctx, err, leaveWords, list(words), root)
	err = w.runIf(ctx, err, leaveLines, root, list(lines), millis(rule.LeftFor)) // behind them: their day is that of a question
	err = w.runIf(ctx, err, "update items set "+emptyShell+" where id = ?1 and left_over = 0", root)
	err = w.runIf(ctx, err, "delete from items where root = ? and left_over = 0", root)
	for _, traces := range []string{
		"delete from news where item in " + inRoots, "delete from places where item in " + inRoots, "delete from needs where item in " + inRoots,
		"delete from asked where item in " + inRoots + " and who <> 1",
		"delete from moves where item in " + inRoots + " and id <> (select max(m.id) from moves m where m.item = moves.item)",
		"update moves set words = '' where words <> '' and item in " + inRoots,
	} {
		err = w.runIf(ctx, err, traces, root)
	}
	return err
}

// lineOver takes a line away with what the user said in it, and the root with the last line.
func (w work) lineOver(ctx context.Context, id, root int64) error {
	err := w.run(ctx, "delete from items where answers = ? and left_over = 1", id)
	if id == root { // what it holds is still there
		err = w.runIf(ctx, err, "update items set "+emptyShell+" where id = ?", id)
	} else {
		err = w.runIf(ctx, err, "delete from items where id = ?", id)
	}
	return w.runIf(ctx, err, "delete from items where root = ?1 and not exists(select 1 from items i indexed by items_left where i.root = ?1 and i.left_over = 1 and i.ends_at is not null)", root)
}

// runIf runs a statement unless something went wrong before it.
func (w work) runIf(ctx context.Context, before error, query string, args ...any) error {
	if before != nil {
		return before
	}
	return w.run(ctx, query, args...)
}

const (
	toUser    = "exists(select 1 from asked a where a.item = q.id and a.who = 1)"
	leftLines = "select id from items i indexed by items_work where i.root = ?1 and i.state in ('done', 'dropped') and i.document = 0 union all select q.id from items q indexed by items_asks where q.root = ?1 and q.asks = 1 and " + toUser
	// leftWords are the items of the user that are no lines, each with the nearest question to them that it was said in.
	leftWords = `select id, said from (select c.id, coalesce((select q.id from items q where q.id = c.answers and q.root = c.root and q.asks = 1 and ` + toUser + `),
				(with recursive up(id, parent, n, is_it) as (select q.id, q.parent, 0, q.asks = 1 and ` + toUser + ` from items q where q.id = c.parent
						union all select q.id, q.parent, up.n + 1, q.asks = 1 and ` + toUser + ` from up cross join items q on q.id = up.parent where not up.is_it)
					select id from up where is_it)) as said
			from items c indexed by items_root where c.root = ?1 and c.author = 1 and c.taken_back_at is null and c.id not in (select value from json_each(?2)))
		where said is not null`
	inTree = "parent = iif(id = ?1, null, ?1), depth = iif(id = ?1, 0, 1)"
	// a question without a word of the user has the day of its end
	leaveLines = `update items set left_over = 1, ` + inTree + `, answers = null, text = iif(asks = 1, text, ''), first = 0, opened_at = null, called_at = null, user_at = null, kept = 0,
			ends_at = ?3 + iif(asks = 1, coalesce((select max(c.created_at) from items c where c.answers = items.id and c.left_over = 1), closed_at), rests_at)
		where id in (select value from json_each(?2))`
	leaveWords = `update items set left_over = 1, parent = v.value ->> 'In', answers = v.value ->> 'In', depth = iif(v.value ->> 'In' = ?2, 1, 2), ends_at = null,
			choices = iif(asks = 1, null, choices), ` + plain + ` from json_each(?1) v where items.id = v.value ->> 'ID'`
	// plain is what an item is that is no document, no work and no question.
	plain = `document = 0, state = null, was = null, result = null, owner = null, begun_at = null, finished_at = null, rests_at = null, ready_at = null, free_at = null,
		asks = 0, rows = null, closes_at = null, closes_after = null, closed_at = null, keep = null, first = 0, opened_at = null, told_at = null, called_at = null, user_at = null, kept = 0`
	emptyShell = "left_over = 1, title = '', text = '', answers = null, choices = null, ends_at = null, taken_back_at = null, " + plain
	inRoots    = "(select id from items where root = ?)"
	endRoot    = "delete from items where root = ?"
)
