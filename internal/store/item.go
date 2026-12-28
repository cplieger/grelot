//go:build linux

package store

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Item is an item as its reader sees it.
type Item struct {
	Created   time.Time
	Ends      time.Time // when its root ends, zero while nothing says so
	Author    string    // an agent, or a helper as agent/helper
	Title     string    // empty for an answer
	Text      string    // in a list only the beginning
	RootTitle string
	At        Where // where its root lies
	ID        int64
	Root      int64
	Parent    int64 // the item it lies in, 0 for a root
	Answers   int64 // the item it answers, 0 for none
	Size      int   // of the whole text, in bytes
	Depth     int
	Revision  int
	TakenBack bool
}

// The pieces of a query on items i with their roots r. Where a query says which index
// or which table comes first, SQLite took a long way in a large store without it. ?1 is the reader, ?2 how many
// characters of a text it gives.
const (
	itemFields = `i.id, i.root, coalesce(i.parent, 0), coalesce(i.answers, 0), i.depth, i.revision,
		a.name || iif(i.helper = '', '', '/' || i.helper), i.title, substr(i.text, 1, ?2), octet_length(i.text),
		i.taken_back_at is not null, i.created_at, r.ends_at, r.title, coalesce(r.path, ''), r.everyone,
		(select json_group_array(s.name order by s.id) from receivers v join agents s on s.id = v.agent where v.item = r.id)`
	itemTables = " from items i" + itemJoins
	itemJoins  = " join items r on r.id = i.root join agents a on a.id = i.author "
	// readable holds the lists to what rule.Readers says about one item.
	readable = `(?1 = 1 or r.path is not null or r.everyone = 1 or r.author = ?1
		or exists(select 1 from receivers v where v.item = r.id and v.agent = ?1))`
	whole = 1 << 30
)

func scanItem(r *sql.Rows, more ...any) (i Item, err error) {
	var created int64
	var ends maybe
	var to string
	err = r.Scan(append([]any{
		&i.ID, &i.Root, &i.Parent, &i.Answers, &i.Depth, &i.Revision, &i.Author, &i.Title, &i.Text, &i.Size,
		&i.TakenBack, &created, &ends, &i.RootTitle, &i.At.Path, &i.At.Everyone, &to,
	}, more...)...)
	if err == nil {
		err = json.Unmarshal([]byte(to), &i.At.To)
	}
	i.Created, i.Ends = at(created), ends.Time
	return i, err
}
