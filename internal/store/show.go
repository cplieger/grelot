//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Which says what a list holds: the roots at one path and below it, those that were sent
// to an agent or to everyone, all that an agent wrote, or what it has. Just one of these is given.
type Which struct {
	Since    time.Time // only what was said, or had something said to it, since then
	Until    time.Time // only what was written until then
	At       string
	With     string   // an agent or the user, by name
	By       string   // the same. At another place only what this one wrote there, also inside the roots
	Has      string   // an agent or the user: the unfinished work that it has, and then its documents
	Find     []string // only what has each of these in its title or text, also inside the roots. They are as [textfold.Fold] writes them
	Said     bool     // what was said something in last comes first, and not the newest
	Up       bool     // the other way round
	Everyone bool
	Mine     bool         // the questions that wait for the reader, the unfinished work and the documents that it has, and then what it wrote
	State    []rule.State // only work that stands in one of these ways, also inside the roots
	Left     bool         // only the lines that are left of what has ended. A search finds these too, any other list does not have them
}

// Page says which part of a list one wants.
type Page struct {
	From  int64 // the [Item.Key] of the last one of the page before, 0 for the first page
	Limit int   // 50 when 0, at most 200
	Back  bool  // the page before that begins with From
	Count bool  // [List.Stand] too
}

// List is a page of items, each with the beginning of its text: at a path what has unfinished work first, of
// one's own what waits for one's answer, then the work and then the documents that one has, and in all of this the newest first.
type List struct {
	Items  []Item
	Offset int // how many come before them
	Total  int
	Left   int // how many lines there are of what has ended, which the list does not have
	// Stand is how much work there is by how it stands, whatever [Which.State] asks for, for a caller that wants it.
	Stand map[rule.State]int64
}

// Part says which of the items in an opened one one wants.
type Part struct {
	After int64 // the last number of the part before, 0 for the first part
	Limit int   // 200 when 0, at most 1,000
	// Only asks for the unfinished or the finished ones alone.
	Only Inside
	// Then asks of a document what it said at that time, zero for what it says now.
	Then time.Time
}

// Inside says which of the items in an opened one one wants: all when it is empty. What lies in finished work goes with that.
type Inside string

// What [Part.Only] can be. Of an item that is finished itself the first one leaves nothing out.
const (
	InsideUnfinished Inside = "unfinished"
	InsideFinished   Inside = "finished"
)

// How much of a list one call gives.
const (
	pageLimit = 50
	pageMost  = 200
	lineText  = 200 // characters of a text in a list
	partLimit = 200
	partMost  = 1000
	partText  = 4000 // characters of a text in an item that is opened
)

// A list looks for the numbers alone, all of them, since it says how many there are.
// ?1 is the reader, ?2 whether it goes back, ?3 from where and ?4 how far, ?5 the path
// or the agent, ?6 and ?7 the bounds of what lies below the path, ?8 since when and ?9
// what to find, ?10 how work has to stand, ?11 whether it has what is left of ended roots: 0 for not, 1 for that too and 2
// for nothing else, ?12 the last one before the time until which it was written, ?13 who wrote it, ?14 whether the last word orders it, and ?15 -1 for the other way round.
const (
	without = 0
	too     = 1
	alone   = 2
)

const (
	hits = " raw(key, id) as materialized ("
	tail = `), hit(key, id) as (select key * ?15, id from raw), page(key, id) as materialized (select key, id from hit where iif(?2, key > ?3, key < ?3) order by iif(?2, key, -key) limit ?4)
		select (select count(*) from hit), (select count(*) from hit where key > coalesce((select max(key) from page), ?3 - 1)), (select json_group_array(json_array(key, id)) from page)`
	stood = ") select " + stands + ", count(*) from raw h cross join items i on i.id = h.id where i.state is not null and i.document = 0 group by 1"
	// said, saidI and saidR begin a key of items, i or r: the last word in milliseconds since 2025 with the end of the number behind
	// it, for two in the same one, or else what follows.
	said  = "iif(?14, (said_at - 1735689600000) * 1048576 + (id & 1048575), "
	saidI = "iif(?14, (i.said_at - 1735689600000) * 1048576 + (i.id & 1048575), "
	saidR = "iif(?14, (r.said_at - 1735689600000) * 1048576 + (r.id & 1048575), "

	atPath = "path >= ?5 and path < ?7 and (path = ?5 or path >= ?6)"
	found  = " and i.id <= ?12 and (?13 is null or i.author = ?13) and (?11 = 1 or ?11 = 0 and i.left_over = 0 or ?11 = 2 and " + isLine + ") and i.said_at >= ?8 and " + pieces + " and (?10 is null or i.document = 0 and " + stands + " in (select value from json_each(?10)))"
	// pieces takes a condition for each thing to find, see [finds]: ?9 has all of them.
	pieces = "/* pieces */ true"
	// stands says of an item what [rule.Item.Stands] does.
	stands = `case when i.state is not 'open' then i.state when i.begun_at is not null then 'taken' when i.ready_at is null then 'waiting' when i.owner is null then 'free' else 'given' end`
	mine   = "select " + saidI + "i.id + iif(" + waitsForMe + ", 1 << 53, iif(i.owner = ?1, iif(i.state in ('idea', 'open'), 1 << 52, iif(i.document = 1, 1 << 51, 0)), 0))), i.id from (select id from items where author = ?1 " +
		"union select id from items where owner = ?1 and (state in ('idea', 'open') or state is null) union select a.item from asked a cross join items q on q.id = a.item where a.who = ?1 and a.waits = 1 and q.closed_at is null) m cross join items i on i.id = m.id "
	// in the order of the table, or a search everywhere jumps through the whole file
	rootsAt  = "(select id from items indexed by items_path where " + atPath + " and (?11 < 2 or left_over = 1) order by id limit -1) r"
	forAll   = "items indexed by items_everyone where everyone = 1 and (?11 < 2 or left_over = 1)"
	itsLines = " cross join items i indexed by items_left on i.root = r.id where " + isLine
	inRoot   = " cross join items i indexed by items_root on i.root = r.id "
	receives = " from receivers t cross join items r on r.id = t.item where t.agent = ?5 and " + readable

	listAt       = "with" + hits + "select " + said + "id + iif(state in ('idea', 'open'), 1 << 52, 0)), id from items indexed by items_path where " + atPath + " and said_at >= ?8 and left_over = 0 and id <= ?12" + tail
	findAt       = "with" + hits + "select " + saidI + "i.id), i.id from " + rootsAt + inRoot + "where true" + found + tail
	listWith     = "with" + hits + "select " + saidR + "r.id), r.id" + receives + " and r.said_at >= ?8 and r.left_over = 0 and r.id <= ?12" + tail
	findWith     = "with" + hits + "select " + saidI + "i.id), i.id from (select r.id" + receives + ") r" + inRoot + "where true" + found + tail
	listEveryone = "with" + hits + "select " + said + "id), id from " + forAll + " and said_at >= ?8 and left_over = 0 and id <= ?12" + tail
	findEveryone = "with" + hits + "select " + saidI + "i.id), i.id from (select id from " + forAll + " order by id limit -1) r" + inRoot + "where true" + found + tail
	listBy       = "with" + hits + "select " + saidI + "i.id), i.id from items i join items r on r.id = i.root where i.author = ?5 and i.said_at >= ?8 and i.left_over = 0 and i.id <= ?12 and " + readable + tail
	hasOne       = "select " + saidI + "i.id + iif(i.document = 1, 0, 1 << 52)), i.id from items i indexed by items_owner join items r on r.id = i.root where i.owner = ?5 and (i.state in ('idea', 'open') or i.state is null) and " + readable
	listHas      = "with" + hits + hasOne + " and i.said_at >= ?8 and i.left_over = 0 and i.id <= ?12" + tail
	findHas      = "with" + hits + hasOne + found + tail
	listMine     = "with" + hits + mine + "where i.said_at >= ?8 and i.left_over = 0 and i.id <= ?12" + tail
	findMine     = "with" + hits + mine + "where true" + found + tail
	findBy       = "with" + hits + "select " + saidI + "i.id), i.id from items i join items r on r.id = i.root where i.author = ?5 and " + readable + found + tail

	leftAt       = "select count(*) from " + "(select id from items indexed by items_path where " + atPath + " and left_over = 1) r" + itsLines + ofLeft
	leftWith     = "select count(*) from (select r.id" + receives + " and r.left_over = 1) r" + itsLines + ofLeft
	leftEveryone = "select count(*) from (select id from items indexed by items_everyone where everyone = 1 and left_over = 1) r" + itsLines + ofLeft
	leftBy       = "select count(*) from items i indexed by items_left_by join items r on r.id = i.root where i.author = coalesce(?5, ?1) and " + isLine + " and " + readable + ofLeft
	// ofLeft has a count of what is left keep to what a list is asked for.
	ofLeft = " and i.said_at >= ?8 and i.id <= ?12 and (?13 is null or i.author = ?13)"
)

const (
	lines      = itemFields + itemTables + "where "
	theseItems = "select " + lines + "i.id in (select value from json_each(?1)) order by i.id desc"
	oneItem    = "select " + lines + readable + " and i.id = ?3"
	liesIn     = "lies(id) as (select id from items where parent = ?3 union all select c.id from lies cross join items c on c.parent = lies.id)"
	over       = "over(id) as (select id from items indexed by items_work where root = ?6 and state in ('done', 'dropped') and ?7 <> '' and "
	andBelow   = " union select c.id from over cross join items c on c.parent = over.id)"
	chosen     = " and (?7 = '' or (i.id in (select id from over)) = (?7 = '" + string(InsideFinished) + "')) order by i.id limit ?4"
	insideRoot = "with recursive " + over + "id <> ?3" + andBelow + " select " + itemFields + " from items i indexed by items_root" + itemJoins + "where " + readable + " and i.root = ?3 and i.id <> ?3 and i.id > ?5" + chosen
	insideItem = "with recursive " + liesIn + ", " + over + "id in (select id from lies)" + andBelow + " select " + lines + readable + " and i.id in (select id from lies) and +i.id > ?5" + chosen
	finishedIn = "with recursive lies(id) as (select id from items where parent = ?1 union all select c.id from lies cross join items c on c.parent = lies.id) select count(*) from lies cross join items i on i.id = lies.id where i.state in ('done', 'dropped')"
)

// searchLasts is after how long a search is ended. A test shortens it.
var searchLasts = 5 * time.Second

// List gives a page of what reader can read of all this.
func (s *Store) List(ctx context.Context, reader int64, which Which, p Page) (List, error) {
	if err := which.check(); err != nil {
		return List{}, err
	}
	if !which.looks() {
		return s.list(ctx, reader, which, p)
	}
	within, cancel := context.WithTimeout(ctx, searchLasts)
	defer cancel()
	l, err := s.list(within, reader, which, p)
	if err != nil && within.Err() != nil && ctx.Err() == nil {
		err = refuse(SearchTooSlow, Facts{})
	}
	return l, err
}

func (s *Store) list(ctx context.Context, reader int64, which Which, p Page) (List, error) {
	p.Limit = min(cmp.Or(max(p.Limit, 0), pageLimit), pageMost)
	p.From = cmp.Or(p.From, math.MaxInt64)
	return seen(ctx, s, func(ctx context.Context, w work) (List, error) {
		if _, err := w.living(ctx, reader); err != nil {
			return List{}, err
		}
		q, args, err := w.listing(ctx, which)
		if err != nil {
			return List{}, err
		}
		l, keys, err := w.numbers(ctx, q.list, reader, p, args)
		if err == nil && p.Back && len(keys) < p.Limit { // fewer come before it than a page holds
			l, keys, err = w.numbers(ctx, q.list, reader, Page{From: math.MaxInt64, Limit: p.Limit}, args)
		}
		if err == nil && which.left() == without && q.left != "" {
			l.Left, _, err = one[int](ctx, w, q.left, append([]any{reader, nil, nil, nil}, args[:9]...)...)
		}
		if err == nil && p.Count {
			l.Stand, err = w.tally(ctx, q.find, reader, args)
		}
		if err == nil {
			l.Items, err = w.inOrder(ctx, keys)
		}
		return l, err
	})
}

// key is where an item stands in a list: the keys go down.
type key struct{ key, id int64 }

// inOrder are the items of a page by the keys that the list has for them.
func (w work) inOrder(ctx context.Context, keys []key) ([]Item, error) {
	ids := make([]int64, len(keys))
	for i := range keys {
		ids[i] = keys[i].id
	}
	all, err := w.items(ctx, theseItems, list(ids), lineText)
	for i := range all {
		all[i].key = keys[slices.Index(ids, all[i].ID)].key
	}
	slices.SortFunc(all, func(a, b Item) int { return cmp.Compare(b.key, a.key) })
	return all, err
}

// tally counts the work that a search would find, by how it stands.
func (w work) tally(ctx context.Context, find string, reader int64, args []any) (map[rule.State]int64, error) {
	args = slices.Clone(args)
	args[5] = nil
	all := map[rule.State]int64{}
	err := sqlitestore.Each(ctx, w, func(r *sql.Rows) error {
		var state rule.State
		var n int64
		err := r.Scan(&state, &n)
		all[state] = n
		return err
	}, strings.TrimSuffix(find, tail)+stood, append([]any{reader, nil, nil, nil}, args...)...)
	return all, err
}

// Key is where an item stands in the list that gave it, for [Page.From].
func (i *Item) Key() int64 { return i.key }

// looks says whether it looks into the roots, and at more than their numbers.
func (which *Which) looks() bool {
	return len(which.Find) > 0 || len(which.State) > 0 || which.Left || which.within()
}

// within says whether it asks what one wrote at a place.
func (which *Which) within() bool {
	return which.By != "" && (which.At != "" || which.With != "" || which.Has != "" || which.Everyone)
}

// left says whether it has what is left of ended roots.
func (which *Which) left() int {
	switch {
	case which.Left:
		return alone
	case len(which.Find) > 0:
		return too
	}
	return without
}

func (which Which) check() error {
	place := ""
	for _, p := range []struct {
		name  string
		given bool
	}{{"at", which.At != ""}, {listOf, which.With != ""}, {"has", which.Has != ""}, {"by", which.By != "" && !which.within()}, {"everyone", which.Everyone}, {"mine", which.Mine}} {
		switch {
		case !p.given:
		case place != "":
			return invalid(p.name, errcode.FieldDuplicate)
		default:
			place = p.name
		}
	}
	switch place {
	case "":
		return invalid("at", errcode.FieldRequired)
	case "at":
		return checkPath("at", which.At)
	}
	return nil
}

// listing are the queries for all this, with their arguments from ?5 on.
func (w work) listing(ctx context.Context, which Which) (q queries, args []any, err error) {
	var state any
	if len(which.State) > 0 {
		state = list(which.State)
	}
	since := int64(math.MinInt64)
	if !which.Since.IsZero() {
		since = which.Since.UnixMilli()
	}
	args = []any{nil, nil, nil, since, patterns(which.Find), state, which.left(), int64(math.MaxInt64), nil, which.Said, 1}
	if which.Up {
		args[10] = -1
	}
	if !which.Until.IsZero() { // whoever read the time of each item would read more than an index
		if args[7], _, err = one[int64](ctx, w, lastBefore, which.Until.UnixMilli()); err != nil {
			return q, nil, err
		}
	}
	if which.within() {
		if args[8], err = w.oneNamed(ctx, which.By, "by"); err != nil {
			return q, nil, err
		}
	}
	switch {
	case which.Everyone:
		q = queries{listEveryone, findEveryone, leftEveryone}
	case which.Mine:
		q = queries{listMine, findMine, leftBy}
	case which.At != "":
		q = queries{listAt, findAt, leftAt}
		args[0] = which.At
		args[1], args[2] = bounds(which.At)
	default:
		q = queries{listBy, findBy, leftBy}
		name, field := which.By, "by"
		switch {
		case which.With != "":
			q, name, field = queries{listWith, findWith, leftWith}, which.With, listOf
		case which.Has != "":
			q, name, field = queries{list: listHas, find: findHas}, which.Has, "has"
		}
		if args[0], err = w.oneNamed(ctx, name, field); err != nil {
			return q, nil, err
		}
	}
	q.find = finds(q.find, len(which.Find))
	if which.looks() {
		q.list = q.find
	}
	return q, args, nil
}

func (w work) oneNamed(ctx context.Context, name, field string) (any, error) {
	c, err := w.called(ctx, []string{name})
	if err == nil && len(c.who) == 0 {
		err = refuse(NoAgent, Facts{Field: field})
	}
	if err != nil {
		return nil, err
	}
	return c.who[0].Agent, nil
}

// queries are those for one place: its list, a search there, and how many lines the list does not have.
type queries struct{ list, find, left string }

// lastBefore is the last item that was written until a time.
const lastBefore = "select coalesce((select id from items where created_at <= ? order by id desc limit 1), 0)"

// listOf is the list of what was sent to one.
const listOf = "with"

// bounds are what lies below a path lies between: 0 comes right behind the slash.
func bounds(path string) (from, to string) {
	path = strings.TrimSuffix(path, "/")
	return path + "/", path + "0"
}

// unlike takes the special meaning from what somebody wants to find.
var unlike = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// patterns are the things to find as LIKE takes them, in one argument. The longest comes first: fewer have it, and the others are
// asked for only there.
func patterns(pieces []string) string {
	all := make([]string, len(pieces))
	for i, p := range slices.SortedStableFunc(slices.Values(pieces), func(a, b string) int { return cmp.Compare(len(b), len(a)) }) {
		all[i] = "%" + unlike.Replace(p) + "%"
	}
	return list(all)
}

// finds is a search for n things. Each has to stand in the title or in the text. LIKE goes through 100 MB in a tenth of the time
// that instr() takes.
func finds(query string, n int) string {
	all := make([]string, n)
	for i := range all {
		all[i] = fmt.Sprintf(`(coalesce(i.title_fold, i.title) like (?9 ->> '$[%[1]d]') escape '\' or coalesce(i.text_fold, i.text) like (?9 ->> '$[%[1]d]') escape '\')`, i)
	}
	if n == 0 {
		return query
	}
	return strings.Replace(query, pieces, strings.Join(all, " and "), 1)
}

func (w work) numbers(ctx context.Context, query string, reader int64, p Page, args []any) (l List, keys []key, err error) {
	var page string
	_, err = scanned(ctx, w, []any{&l.Total, &l.Offset, &page}, query, append([]any{reader, p.Back, p.From, p.Limit}, args...)...)
	if err == nil {
		var pairs [][2]int64
		err = json.Unmarshal([]byte(page), &pairs)
		for _, p := range pairs {
			keys = append(keys, key{p[0], p[1]})
		}
	}
	return l, keys, err
}

func (w work) items(ctx context.Context, query string, args ...any) ([]Item, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (Item, error) { return w.scanItem(r) }, query, args...)
}

// Shown is an opened item.
type Shown struct {
	Inside  []Item // a part of what lies in it, the oldest first
	Readers []Reader
	// NeededBy is the unfinished work that needs it and that the reader can read, a thousand at most.
	NeededBy []int64
	Item     Item
	More     bool     // more follows after Inside
	Finished int      // how much finished and dropped work Inside leaves out
	Version  *Version // when it was asked for what the item said at some time
	// UserTitle and UserText are when the user last had a title and a text of theirs in it, zero where those of now are
	// theirs or there were none.
	UserTitle, UserText time.Time
	Said                []Word // what the user said when they finished or dropped it, but for the result it has now
	Unheard             bool   // others have said something in it, and its reader hears of nothing they say next
}

// Reader is one who has an item in its inbox, or had.
type Reader struct {
	Read  time.Time // zero while it has not
	Name  string
	Why   rule.Why
	Wakes bool
	Gone  bool // its name has ended, and nobody can come back to it
}

// Show opens an item, which moves the end of finished work.
func (s *Store) Show(ctx context.Context, by rule.Who, id int64, p Part) (Shown, error) {
	return left(ctx, s, func(ctx context.Context, w work, leave bool) (Shown, error) { return w.show(ctx, by, id, p, leave) })
}

// Look shows the same without opening it, for a page that reads itself again.
func (s *Store) Look(ctx context.Context, by rule.Who, id int64, p Part) (Shown, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (Shown, error) { return w.show(ctx, by, id, p, false) })
}

func (w work) show(ctx context.Context, by rule.Who, id int64, p Part, opens bool) (s Shown, err error) {
	if _, err = w.speaker(ctx, by); err != nil {
		return s, err
	}
	n, err := w.item(ctx, by.Agent, id)
	if err == nil && opens && !n.Left {
		err = w.run(ctx, "update items set opened_at = ? where id = ?", w.now, n.root)
		if err == nil {
			err = w.reckon(ctx, n.root)
		}
	}
	if err != nil {
		return s, err
	}
	s, err = w.shown(ctx, by.Agent, n, p)
	if err == nil && p.After == 0 && s.Item.Count > 0 && !n.Left && by.Agent != rule.User && by.Helper == "" {
		s.Unheard, err = w.unheardIn(ctx, by.Agent, &n)
	}
	return s, err
}

// unheardIn says whether an agent neither follows an item, or one it lies in, nor has written, has or was asked anything in the
// root. Whoever had the item in the inbox hears what its author adds to it.
func (w work) unheardIn(ctx context.Context, agent int64, n *node) (bool, error) {
	_, ids, err := w.above(ctx, n.id)
	if err != nil {
		return false, err
	}
	out, _, err := one[bool](ctx, w, takesNoPart, n.root, agent, list(ids), n.id)
	return out, err
}

// inFull gives an opened document all of its text, or one or work what it said at the time that was asked for, and else what more
// the user wrote in it.
func (w work) inFull(ctx context.Context, s *Shown, n *node, p Part) (err error) {
	if p.After == 0 && (n.Document || n.Dropped) {
		s.Item.Text, _, err = one[string](ctx, w, "select text from items where id = ?", n.id)
	}
	switch {
	case err != nil:
	case p.Then.IsZero():
		err = w.ofUser(ctx, s)
	case n.holds || n.Dropped || n.Left:
		s.Version, err = w.was(ctx, &s.Item, p.Then)
	default:
		err = invalid("at", errcode.FieldUnknown)
	}
	return err
}

func (w work) shown(ctx context.Context, reader int64, n node, p Part) (s Shown, err error) {
	most := whole
	if p.After != 0 { // who goes on has the text
		most = partText
	}
	items, err := w.items(ctx, oneItem, reader, most, n.id)
	if err != nil || len(items) == 0 {
		return s, err
	}
	s.Item = items[0]
	err = w.inFull(ctx, &s, &n, p)
	if err != nil {
		return s, err
	}
	inside := insideItem
	if n.parent == 0 {
		inside = insideRoot
	}
	limit := min(cmp.Or(max(p.Limit, 0), partLimit), partMost)
	if p.Only == InsideUnfinished && (n.State.Finished() || n.Dropped) {
		p.Only = ""
	}
	if items, err = w.items(ctx, inside, reader, partText, n.id, limit+1, p.After, n.root, p.Only); err != nil {
		return s, err
	}
	if p.Only == InsideUnfinished {
		if s.Finished, _, err = one[int](ctx, w, finishedIn, n.id); err != nil {
			return s, err
		}
	}
	s.Inside, s.More = items[:min(len(items), limit)], len(items) > limit
	if s.NeededBy, err = each[int64](ctx, w, neededBy, reader, n.id); err != nil {
		return s, err
	}
	s.Readers, err = sqlitestore.All(ctx, w, func(r *sql.Rows) (h Reader, err error) {
		var read maybe
		err = r.Scan(&h.Name, &h.Why, &h.Wakes, &read, &h.Gone)
		h.Read = read.Time
		return h, err
	}, readersOf, n.id, w.now)
	return s, err
}

const (
	takesNoPart = `select not exists(select 1 from items indexed by items_root where root = ?1 and (author = ?2 or owner = ?2))
		and not exists(select 1 from places where agent = ?2 and item in (select value from json_each(?3)))
		and not exists(select 1 from items q indexed by items_asks cross join asked a on a.item = q.id where q.root = ?1 and q.asks = 1 and a.who = ?2)
		and not exists(select 1 from news where item = ?4 and agent = ?2)`
	readersOf = `select a.name, n.why, n.wakes, n.printed_at, a.ended_at is not null and a.ends_at <= ?2 from news n join agents a on a.id = n.agent where n.item = ?1 order by a.id`
	neededBy  = "select i.id from needs n cross join items i on i.id = n.item cross join items r on r.id = i.root where n.needed = ?2 and i.state in ('idea', 'open') and " + readable + " order by i.id limit 1000"
)
