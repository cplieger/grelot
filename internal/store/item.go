//go:build linux

package store

import (
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// Item is an item as its reader sees it.
type Item struct {
	Created   time.Time
	Said      time.Time // of a root: the last word in it
	Ends      time.Time // when its root ends, zero while nothing says so
	Author    string    // an agent, or a helper as agent/helper
	Owner     string    // the agent that has it, empty for nobody
	Title     string    // empty for an answer
	Text      string    // in a list only the beginning, and of a document wherever it is not opened
	RootTitle string
	Tag       string // names the state it is in
	At        Where  // where its root lies
	Last      Word   // the newest item in it that was not taken back
	ID        int64
	Root      int64
	Parent    int64 // the item it lies in, 0 for a root
	Answers   int64 // the item it answers, 0 for none
	Size      int   // of the whole text, in bytes
	Depth     int
	Count     int // how many lie in it
	Document  bool
	TakenBack bool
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
	itemFields = `i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), i.depth, i.revision || '-' || (select mark from clock),
		a.name || iif(i.helper = '', '', '/' || i.helper), i.title, substr(coalesce(i.beginning, i.text), 1, ?2), octet_length(i.text),
		i.document, coalesce(o.name, ''), i.taken_back_at is not null, i.created_at, i.said_at, r.ends_at, r.title, coalesce(r.path, ''), r.everyone,
		(select json_group_array(s.name order by s.id) from receivers v join agents s on s.id = v.agent where v.item = r.id),
		iif(i.parent is null, (select count(*) - 1 from items c where c.root = i.id), (with` + inIt + ` select count(*) from below)),
		l.created_at, coalesce(la.name || iif(l.helper = '', '', '/' || l.helper), ''), coalesce(substr(iif(l.title = '', l.text, l.title), 1, 200), '')`
	itemTables = " from items i" + itemJoins
	itemJoins  = ` join items r on r.id = i.root join agents a on a.id = i.author left join agents o on o.id = i.owner
		left join items l on l.id = iif(i.parent is null,
			(select c.id from items c where c.root = i.id and c.id <> i.id and c.taken_back_at is null order by c.id desc limit 1),
			(with` + inIt + ` select max(c.id) from below cross join items c on c.id = below.id where c.taken_back_at is null))
		left join agents la on la.id = l.author `
	// inIt are the items in i, at any depth.
	inIt = ` recursive below(id) as (select id from items where parent = i.id
			union all select c.id from below cross join items c on c.parent = below.id)`
	// readable holds the lists to what rule.Readers says about one item.
	readable = `(?1 = 1 or r.path is not null or r.everyone = 1 or r.author = ?1
		or exists(select 1 from receivers v where v.item = r.id and v.agent = ?1))`
	whole = 1 << 30
)

func scanItem(r *sql.Rows, more ...any) (i Item, err error) {
	var created, said int64
	var ends, last maybe
	var to string
	err = r.Scan(append([]any{
		&i.ID, &i.Root, &i.Parent, &i.Answers, &i.Depth, &i.Tag, &i.Author, &i.Title, &i.Text, &i.Size,
		&i.Document, &i.Owner, &i.TakenBack, &created, &said, &ends, &i.RootTitle, &i.At.Path, &i.At.Everyone, &to,
		&i.Count, &last, &i.Last.Author, &i.Last.Line,
	}, more...)...)
	if err == nil {
		err = json.Unmarshal([]byte(to), &i.At.To)
	}
	i.Created, i.Said, i.Ends, i.Last.Created = at(created), at(said), ends.Time, last.Time
	i.Last.Line, _, _ = strings.Cut(i.Last.Line, "\n")
	return i, err
}
