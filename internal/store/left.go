//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// What is left of a root for [rule.LeftFor], each with left_over set: the lines, which are its finished work without
// their text and its questions to the user; what the user wrote in such a question, in whatever item and as they wrote it last, as
// answers to it, and with its text also where it is a line of its own; and the root itself, which says where that was, who can read it and when all of it goes, and has no words
// unless it is a line too.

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
	}, leftWords, root)
	for _, v := range words {
		if err == nil {
			err = w.asUserWrote(ctx, v.ID)
		}
	}
	err = w.runIf(ctx, err, plainWords, list(words), list(lines))
	err = w.runIf(ctx, err, leaveLines, root, list(lines), list(words))
	err = w.runIf(ctx, err, leaveWords, list(words), root)
	err = w.runIf(ctx, err, "update items set "+emptyShell+" where id = ?1 and left_over = 0", root)
	err = w.runIf(ctx, err, "delete from items where root = ? and left_over = 0", root)
	err = w.runIf(ctx, err, "update items set ends_at = ? where id = ?", w.now+millis(rule.LeftFor), root)
	for _, traces := range []string{
		"delete from news where item in " + inRoots, "delete from places where item in " + inRoots, "delete from needs where item in " + inRoots, "delete from versions where item in " + inRoots,
		"delete from asked where item in " + inRoots + " and who <> 1",
		"delete from moves where item in " + inRoots + " and id <> (select max(m.id) from moves m where m.item = moves.item)",
		"update moves set words = '' where words <> '' and item in " + inRoots,
	} {
		err = w.runIf(ctx, err, traces, root)
	}
	return err
}

// asUserWrote puts back what the user wrote last, where somebody else has changed it since.
func (w work) asUserWrote(ctx context.Context, id int64) error {
	var title string
	var packed []byte
	found, err := scanned(ctx, w, []any{&title, &packed}, "select v.title, v.text from items i cross join versions v on v.id = "+newestOfUser+" where i.id = ? and coalesce(i.saved_by, i.author) <> 1", id)
	if err != nil || !found {
		return err
	}
	text, err := unpack(packed)
	return w.runIf(ctx, err, "update items set title = ?, text = ? where id = ?", title, text, id)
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
	// isLine says of an item i that it is a line.
	isLine = "i.left_over = 1 and (i.asks = 1 or i.state is not null)"
	// ofUser says of an item i that the user wrote what it says, or an older version of it.
	ofUser = "(coalesce(i.saved_by, i.author) = 1 or i.document = 1 and exists(select 1 from versions v where v.item = i.id and v.saved_by = 1))"
	// leftWords are such items in questions to the user, each with the nearest of these.
	leftWords = `select id, said from (select i.id, coalesce((select q.id from items q where q.id = i.answers and q.root = i.root and q.asks = 1 and ` + toUser + `),
				(with recursive up(id, parent, n, is_it) as (select q.id, q.parent, 0, q.asks = 1 and ` + toUser + ` from items q where q.id = i.parent
						union all select q.id, q.parent, up.n + 1, q.asks = 1 and ` + toUser + ` from up cross join items q on q.id = up.parent where not up.is_it)
					select id from up where is_it)) as said
			from items i indexed by items_root where i.root = ?1 and ` + ofUser + ` and i.taken_back_at is null)
		where said is not null`
	inTree     = "parent = iif(id = ?1, null, ?1), depth = iif(id = ?1, 0, 1)"
	leaveLines = `update items set left_over = 1, ` + inTree + `, answers = null, text = iif(asks = 1 or id in (select value ->> 'ID' from json_each(?3)), text, ''), first = 0, opened_at = null, called_at = null, user_at = null, kept = 0
		where id in (select value from json_each(?2))`
	leaveWords = `update items set left_over = 1, parent = v.value ->> 'In', answers = v.value ->> 'In', depth = iif(v.value ->> 'In' = ?2, 1, 2) from json_each(?1) v where items.id = v.value ->> 'ID'`
	plainWords = "update items set author = 1, helper = '', choices = iif(asks = 1, null, choices), " + plain + ` where id in (select value ->> 'ID' from json_each(?1)) and id not in (select value from json_each(?2))`
	// plain is what an item is that is no document, no work and no question.
	plain = `document = 0, state = null, was = null, result = null, owner = null, begun_at = null, finished_at = null, rests_at = null, ready_at = null, free_at = null,
		asks = 0, rows = null, closes_at = null, closes_after = null, closed_at = null, all_at = null, enough_at = null, keep = null, first = 0, opened_at = null, told_at = null, called_at = null, user_at = null, kept = 0`
	emptyShell = "left_over = 1, title = '', text = '', answers = null, choices = null, taken_back_at = null, " + plain
	inRoots    = "(select id from items where root = ?)"
	endRoot    = "delete from items where root = ?"
)
