//go:build linux

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// Item is an item as its reader sees it.
type Item struct {
	Created   time.Time
	Said      time.Time  // of a root: the last word in it
	Ends      time.Time  // when its root ends, zero while nothing says so
	Finished  time.Time  // when it was done or dropped
	Since     time.Time  // since when its owner has it
	Author    string     // an agent, or a helper as agent/helper
	Owner     string     // the agent that has it, empty for nobody
	State     rule.State // of work, and dropped for such a document
	Result    string     // what came of it, or why it was dropped
	Finisher  string     // who did it, empty for work that was finished with the last in it
	Title     string     // empty for an answer
	Text      string     // in a list only the beginning, and of a document wherever it is not opened
	RootTitle string
	Elsewhere string // where its author sat when it was written, when that was not where its reader does: a machine, or the repository of which both had another working copy. Lists leave it out
	Tag       string // names the state it is in
	At        Where  // where its root lies
	Last      Word   // the newest item in it that was not taken back
	Needs     []Needed
	Question  *Question // nil when it is none
	ID        int64
	Root      int64
	Parent    int64 // the item it lies in, 0 for a root
	Answers   int64 // the item it answers, 0 for none
	HeldBy    int64 // what it lies in that keeps it from starting, when all it needs is there
	Size      int   // of the whole text, in bytes
	Depth     int
	Count     int // how many lie in it
	Open      int // how much of that is unfinished work, not counted for a message or a document in another item
	Document  bool
	First     bool // it is given out before others
	TakenBack bool
	Left      bool // all else that it lay in has gone

	facts facts
	key   int64 // where it stands in the list that gave it
}

// Can is what one can do with an item now. An error is the refusal that the call would give.
type Can struct {
	Words error     // to change title and text
	Drop  error     // to drop it, or take it back
	Until time.Time // when the words of a message can no longer be changed, zero for all else
	Move  error
	Take  error
	Give  error
	Done  error
	// Keep: how long it stays can be said, and Become: it can become work or a document.
	Keep, Become bool
	// Plan: what it needs can be said, and Shelve: it can become an idea.
	Plan, Shelve bool
	// Forget: its older versions can be deleted.
	Forget bool
	// Owned: it is something that somebody can have, and Taken: the one who asks has it and nothing is left to take.
	Owned, Taken bool
	// Work: it can be finished, and Asks: it is a question, which can be closed.
	Work, Asks bool
	// Ask: it can become a question, and Closes: it is one to agents, and when it closes can be said anew.
	Ask, Closes bool
}

// Can says what by can do with the item now.
func (i *Item) Can(by rule.Who, now time.Time) Can {
	f := &i.facts
	says := func(no rule.No) error { return f.refuse(no, by, now) }
	take := f.Take(by)
	c := Can{
		Words: says(f.Change(by, now)), Drop: says(f.Drop(by, now)), Move: says(f.Move(by)), Take: says(take), Give: says(f.Give(by)), Done: says(f.Done(by)),
		Work: f.State != "", Asks: f.Asks, Owned: f.Document || f.Dropped || f.State != "", Taken: take == rule.Already,
	}
	if c.Owned {
		c.Plan = c.Work && c.Move == nil
		c.Shelve = c.Plan && f.Shelve(by) == ""
		c.Forget = c.Words == nil
		return c
	}
	if q := i.Question; q != nil {
		c.Closes = f.Belongs(by) == "" && q.Closed.IsZero() && !slices.ContainsFunc(q.Asked, func(a Asked) bool { return a.Name == "user" })
	}
	c.Until = i.Created.Add(rule.ChangeWithin)
	c.Become = f.Become(by) == ""
	c.Ask = c.Become && c.Words == nil
	c.Keep = f.Belongs(by) == "" && !f.TakenBack && i.Parent == 0
	return c
}

// Word is the last thing that was said to an item, none with no author.
type Word struct {
	Created time.Time
	Author  string
	Line    string // the first line of it, or its title
}

// The pieces of a query on items i with their roots r and the last words l in them.
// Where a query says which index or which table comes first, SQLite took a long way in
// a large store without it. ?1 is the reader, ?2 how many characters of a text it
// gives.
const (
	itemFields = `i.id, i.root, coalesce(i.parent, 0), i.depth, i.revision || '-' || (select mark from clock),
		i.title, substr(coalesce(i.beginning, i.text), 1, ?2), octet_length(i.text), coalesce(i.result, ''), coalesce((select ` + elsewhere + ` from agents me where me.id = ?1 and i.author <> ?1), ''), i.said_at, r.ends_at, r.title, coalesce(r.path, ''), r.everyone,
		(select json_group_array(s.name order by s.id) from receivers v join agents s on s.id = v.agent where v.item = r.id), i.first, ` + openIn + `, ` + needsOf + `, ` + heldBy + `,
		iif(i.parent is null, (select count(*) - 1 from items c where c.root = i.id), (with` + inIt + ` select count(*) from below)),
		l.created_at, coalesce(la.name || iif(l.helper = '', '', '/' || l.helper), ''), coalesce(substr(iif(l.title = '', l.text, l.title), 1, 200), ''), ` + questionOf + `, ` + factFields
	// elsewhere is where the author of i sat, seen from me: another machine by its name, or the path of a repository of which both had
	// another working copy, and else null.
	elsewhere = `iif(i.sat_on <> me.machine, (select name from machines where id = i.sat_on),
			(select min(s.key) from places p cross join json_each(i.sat_in) s where p.agent = me.id and p.copy <> s.value and s.key = ` + repositoryAt + `))`
	repositoryAt = "substr(p.path, 1, 10 + instr(substr(p.path, 12) || '/', '/'))" // of a place p in one, see [Place.repository]
	itemTables   = " from items i" + itemJoins
	itemJoins    = ` join items r on r.id = i.root join agents a on a.id = i.author left join agents o on o.id = i.owner
		left join items l on l.id = iif(i.parent is null,
			(select c.id from items c where c.root = i.id and c.id <> i.id and c.taken_back_at is null order by c.id desc limit 1),
			(with` + inIt + ` select max(c.id) from below cross join items c on c.id = below.id where c.taken_back_at is null))
		left join agents la on la.id = l.author `
	// inIt are the items in i, at any depth.
	inIt = ` recursive below(id) as (select id from items where parent = i.id
			union all select c.id from below cross join items c on c.parent = below.id)`
	needsOf = `iif(i.state is null or i.document = 1, '[]', (select json_group_array(json_object('Item', coalesce(n.needed, 0), 'Day', n.day_at, 'Words', coalesce(n.words, ''), 'Met', n.met_at, 'Dropped', n.dropped_at,
			'Title', coalesce(x.title, ''), 'State', iif(x.id is null, '', ` + asWork + `), 'Asks', coalesce(x.asks, 0), 'Owner', coalesce(x.owner, 0), 'Begun', x.begun_at is not null, 'Ready', x.ready_at is not null) order by n.id)
			from needs n left join items x on x.id = n.needed where n.item = i.id))`
	// heldBy is the nearest thing that i lies in and that keeps it from starting, once i itself needs nothing any more.
	heldBy = `iif(i.document = 0 and i.state = 'open' and i.begun_at is null and i.ready_at is null and not exists(select 1 from needs n where n.item = i.id and n.met_at is null), coalesce((
			with recursive up(id, parent, halt) as (select u.id, u.parent, ` + haltsAbove + ` from items u where u.id = i.parent
				union all select u.id, u.parent, ` + haltsAbove + ` from up cross join items u on u.id = up.parent where not up.halt) select id from up where halt), 0), 0)`
	haltsAbove = `(u.document = 0 and coalesce(u.state, '') in ('idea', 'dropped') or exists(select 1 from needs n where n.item = u.id and n.met_at is null))`
	// readable holds the lists to what rule.Readers says about one item.
	readable = `(?1 = 1 or r.path is not null or r.everyone = 1 or r.author = ?1
		or exists(select 1 from receivers v where v.item = r.id and v.agent = ?1))`
	whole = 1 << 30
)

func (w work) scanItem(r *sql.Rows, more ...any) (i Item, err error) {
	var said int64
	var ends, last maybe
	var to, needs, question string
	into, done := i.facts.into()
	err = r.Scan(slices.Concat([]any{
		&i.ID, &i.Root, &i.Parent, &i.Depth, &i.Tag, &i.Title, &i.Text, &i.Size, &i.Result, &i.Elsewhere, &said, &ends, &i.RootTitle, &i.At.Path, &i.At.Everyone, &to,
		&i.First, &i.Open, &needs, &i.HeldBy, &i.Count, &last, &i.Last.Author, &i.Last.Line, &question,
	}, into, more)...)
	if err == nil {
		err = errors.Join(json.Unmarshal([]byte(to), &i.At.To), i.read(needs), i.asked(question, w.now), done())
	}
	i.Said, i.Ends, i.Last.Created = at(said), ends.Time, last.Time
	i.Last.Line, _, _ = strings.Cut(i.Last.Line, "\n")
	f := &i.facts
	i.Created, i.Author, i.Owner, i.Finisher, i.Finished, i.Since, i.TakenBack = f.Created, f.author, f.owner, f.finisher, f.finished, f.since, f.TakenBack
	i.Answers = f.answers
	i.State, i.Document, i.Left, i.key = f.Stands(), f.Document || f.Dropped, f.Left, i.ID
	if f.Dropped {
		i.State = rule.StateDropped
	}
	return i, err
}

// read takes what the item needs as the query gives it.
func (i *Item) read(needs string) error {
	var all []struct {
		Day, Met, Dropped *int64
		Words, Title      string
		State             rule.State
		Item, Owner       int64
		Begun, Ready      int
		Asks              int
	}
	err := json.Unmarshal([]byte(needs), &all)
	for _, n := range all {
		of := Needed{Item: n.Item, Day: when(n.Day), Words: n.Words, Met: when(n.Met), Dropped: when(n.Dropped), Title: n.Title, Question: n.Asks == 1}
		if of.State = n.State; !of.Question {
			of.State = rule.Item{State: n.State, Owner: n.Owner, Begun: n.Begun == 1, Ready: n.Ready == 1}.Stands()
		}
		i.Needs = append(i.Needs, of)
	}
	return err
}
