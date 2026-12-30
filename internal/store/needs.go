//go:build linux

package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Need is something that has to come before work can start, just one of these.
type Need struct {
	Day   time.Time // it has come
	Words string    // until somebody takes them out
	Part  string    // work of the same new tree, by its word
	Item  int64     // other work, which has to be done
}

// Needed is a need as one sees it, with what became of it.
type Needed struct {
	Need
	Met      time.Time  // since when it stands in the way no longer
	Dropped  time.Time  // when the work was dropped
	Title    string     // of the work, empty once that is gone
	State    rule.State // the same. A question is open, done when it is closed, or dropped
	Question bool
}

func (n *Need) check(field string) error {
	given := 0
	for _, is := range []bool{n.Item != 0, !n.Day.IsZero(), n.Words != "", n.Part != ""} {
		if is {
			given++
		}
	}
	switch {
	case given == 0:
		return invalid(field, errcode.FieldRequired)
	case given > 1:
		return invalid(field, errcode.FieldDuplicate)
	case n.Words != "":
		return oneLine(field+".words", n.Words, rule.MaxDescription)
	}
	return nil
}

func checkNeeds(field string, needs []Need) error {
	if len(needs) > rule.MaxNeeds {
		return tooLong(field, rule.MaxNeeds, errcode.RangeItems)
	}
	for i := range needs {
		if err := needs[i].check(fmt.Sprintf("%s[%d]", field, i)); err != nil {
			return err
		}
	}
	return nil
}

// need gives work these needs, in the place of those it has. field is where they stand in the call, and
// parts are the numbers of a tree that is new.
func (w work) need(ctx context.Context, by rule.Who, item int64, readers rule.Readers, needs []Need, field string, parts map[string]int64) error {
	if err := checkNeeds(field, needs); err != nil {
		return err
	}
	if err := w.run(ctx, "delete from needs where item = ?", item); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for i, n := range needs {
		at := fmt.Sprintf("%s[%d]", field, i)
		if n.Part != "" {
			n.Item = parts[n.Part]
		}
		switch {
		case n.Part != "" && n.Item == 0:
			return invalid(at+".part", errcode.FieldUnknown)
		case seen[n.Item]:
			return invalid(at, errcode.FieldDuplicate)
		case n.Item != 0:
			if err := w.canNeed(ctx, by, readers, n.Item); err != nil {
				return within(err, at+".item")
			}
			seen[n.Item] = true
		}
		var day any
		if !n.Day.IsZero() {
			day = n.Day.UnixMilli()
		}
		if err := w.run(ctx, newNeed, item, orNull(n.Item), day, orNull(n.Words), w.now); err != nil {
			return err
		}
	}
	return nil
}

// canNeed says whether work that these can read can need an item: other work or a question, which all of them can read.
func (w work) canNeed(ctx context.Context, by rule.Who, readers rule.Readers, id int64) error {
	x, err := w.item(ctx, by.Agent, id)
	switch {
	case err != nil:
		return err
	case x.State == "" && !x.Asks:
		return refuse(NoWork, Facts{})
	case !x.readers.Everybody && !x.readers.Same(readers):
		return refuse(OtherReaders, Facts{})
	}
	return nil
}

// knot is the start of work, or its end.
type knot struct {
	item int64
	end  bool
}

// circle refuses work that would wait for itself, with the numbers along the way. The end of work waits
// for its start and for the end of all in it, and its start for what it needs and for the start of what it
// lies in. What is finished counts too, since it can be opened again. It looks at all that these wait for.
func (w work) circle(ctx context.Context, from ...knot) error {
	left := map[knot]bool{} // false while the way leads through it
	var way []knot
	var walk func(knot) error
	walk = func(k knot) error {
		if done, seen := left[k]; done {
			return nil
		} else if seen {
			e := &Error{Code: Circle}
			for _, k := range append(way[slices.Index(way, k):], k) {
				e.Items = append(e.Items, k.item)
			}
			e.Items = slices.Compact(e.Items)
			return e
		}
		left[k], way = false, append(way, k)
		next, err := w.waitsOn(ctx, k)
		for _, n := range next {
			if err == nil {
				err = walk(n)
			}
		}
		left[k], way = true, way[:len(way)-1]
		return err
	}
	for _, k := range from {
		if err := walk(k); err != nil {
			return err
		}
	}
	return nil
}

func (w work) waitsOn(ctx context.Context, k knot) ([]knot, error) {
	query := startWaitsOn
	if k.end {
		query = endWaitsOn
	}
	next, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (n knot, err error) {
		err = r.Scan(&n.item, &n.end)
		return n, err
	}, query, k.item)
	if k.end {
		next = append([]knot{{item: k.item}}, next...)
	}
	return next, err
}

const (
	newNeed = `insert into needs(item, needed, day_at, words, met_at, dropped_at) values(?1, ?2, ?3, ?4,
		iif(?3 <= ?5, ?3, (select ` + restsSince + ` from items x where x.id = ?2 and ` + asWork + ` = 'done')), (select ` + restsSince + ` from items x where x.id = ?2 and ` + asWork + ` = 'dropped'))`
	startWaitsOn = "select needed, 1 from needs where item = ?1 and needed is not null union all select id, 0 from (" + workAbove + ")"
	endWaitsOn   = "with" + partIn + " select id, 1 from part"
)
