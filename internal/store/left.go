//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// What is left of a root for [rule.Keeping.Left], each with left_over set: the lines, which are its finished work without
// their text and its questions to the user; the items in such a question that hold a word of the user, as answers to it, with their
// text also where they are lines, and with all versions and sentences of the user; and the root itself, which says where that was, who can read it and when all of it goes, and has no words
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
	err = w.runIf(ctx, err, plainWords, list(words), list(lines))
	err = w.runIf(ctx, err, leaveLines, root, list(lines), list(words))
	err = w.runIf(ctx, err, leaveWords, list(words), root)
	err = w.runIf(ctx, err, "update items set "+emptyShell+" where id = ?1 and left_over = 0", root)
	err = w.runIf(ctx, err, "delete from items where root = ? and left_over = 0", root)
	err = w.runIf(ctx, err, "update items set over_at = ?1 where id = ?2", w.now, root)
	err = w.runIf(ctx, err, endLeft+" and id = ?4", millis(w.keep.Left), w.shortened, millis(rule.Regret), root)
	for _, traces := range []string{
		"delete from news where item in " + inRoots, "delete from places where item in " + inRoots, "delete from needs where item in " + inRoots,
		"delete from asked where item in " + inRoots + " and who <> 1",
	} {
		err = w.runIf(ctx, err, traces, root)
	}
	// Of the user all stays that they wrote or said in a question to them.
	err = w.runIf(ctx, err, "delete from versions where item in "+inRoots+" and (1 not in (title_by, text_by) or item not in "+ofWords+")", root, list(words))
	err = w.runIf(ctx, err, "update moves set words = '' where words <> '' and item in "+inRoots+" and item not in "+ofWords, root, list(words))
	return w.runIf(ctx, err, "delete from moves where item in "+inRoots+" and words = '' and id <> (select max(m.id) from moves m where m.item = moves.item)", root)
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
	// ofUser says of an item i that it holds a word of the user: a sentence, or a title or a text that was not taken back.
	ofUser = `(i.taken_back_at is null and (1 in (coalesce(i.title_by, i.author), coalesce(i.text_by, i.author)) or exists(select 1 from versions v where v.item = i.id and 1 in (v.title_by, v.text_by)))
		or exists(select 1 from moves m where m.item = i.id and m.words <> ''))`
	// leftWords are such items in questions to the user, each with the nearest of these.
	leftWords = `select id, said from (select i.id, coalesce((select q.id from items q where q.id = i.answers and q.root = i.root and q.asks = 1 and ` + toUser + `),
				(with recursive up(id, parent, n, is_it) as (select q.id, q.parent, 0, q.asks = 1 and ` + toUser + ` from items q where q.id = i.parent
						union all select q.id, q.parent, up.n + 1, q.asks = 1 and ` + toUser + ` from up cross join items q on q.id = up.parent where not up.is_it)
					select id from up where is_it)) as said
			from items i indexed by items_root where i.root = ?1 and ` + ofUser + `)
		where said is not null`
	inTree     = "parent = iif(id = ?1, null, ?1), depth = iif(id = ?1, 0, 1)"
	leaveLines = `update items set left_over = 1, ` + inTree + `, answers = null, text = iif(asks = 1 or id in (select value ->> 'ID' from json_each(?3)), text, ''), text_fold = iif(asks = 1 or id in (select value ->> 'ID' from json_each(?3)), text_fold, null), first = 0, opened_at = null, called_at = null, user_at = null, kept = 0
		where id in (select value from json_each(?2))`
	leaveWords = `update items set left_over = 1, parent = v.value ->> 'In', answers = v.value ->> 'In', depth = iif(v.value ->> 'In' = ?2, 1, 2) from json_each(?1) v where items.id = v.value ->> 'ID'`
	plainWords = "update items set " + plain + ` where id in (select value ->> 'ID' from json_each(?1)) and id not in (select value from json_each(?2))`
	// plain is what an item is that is no document, no work and no question. A vote keeps what could be chosen.
	plain = `document = 0, state = null, was = null, result = null, owner = null, begun_at = null, finished_at = null, rests_at = null, ready_at = null, free_at = null,
		asks = 0, closes_at = null, closes_after = null, all_at = null, enough_at = null, keep = null, first = 0, opened_at = null, told_at = null, called_at = null, user_at = null, kept = 0`
	noWords    = "title = '', text = '', title_fold = null, text_fold = null"
	emptyShell = "left_over = 1, " + noWords + ", answers = null, choices = null, rows = null, taken_back_at = null, " + plain
	inRoots    = "(select id from items where root = ?1)"
	ofWords    = "(select value ->> 'ID' from json_each(?2))"
	// endLeft works out when what is left ends: ?1 after its root did, or never. What is from before ?2 stays for ?3 from then.
	endLeft = "update items set ends_at = iif(?1 = 0, null, iif(over_at <= ?2, max(over_at + ?1, ?2 + ?3), over_at + ?1)) where over_at is not null"
	endRoot = "delete from items where root = ?"
)
