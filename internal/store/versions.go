//go:build linux

package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"io"
	"strings"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Version is a document or work as somebody has saved it.
type Version struct {
	Saved   time.Time
	By      string // an agent, or the user
	Title   string
	Size    int  // of its text, in bytes
	Current bool // it is what the document says today

	id int64
}

// Key is where a version stands among those of its document: a later one has a higher number.
func (v *Version) Key() int64 { return v.id }

// Versions are the older versions of an item that by can read, the newest first. Only a document and work have any.
func (s *Store) Versions(ctx context.Context, by rule.Who, id int64) ([]Version, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]Version, error) {
		if _, err := w.speaker(ctx, by); err != nil {
			return nil, err
		}
		if _, err := w.item(ctx, by.Agent, id); err != nil {
			return nil, err
		}
		return sqlitestore.All(ctx, w, func(r *sql.Rows) (v Version, err error) {
			var saved int64
			err = r.Scan(&v.id, &saved, &v.By, &v.Title, &v.Size)
			v.Saved = at(saved)
			return v, err
		}, versionsOf, id)
	})
}

// setAside keeps what an item says before a save puts other words there. It runs in that save, behind the new revision.
func (w work) setAside(ctx context.Context, id int64, text string) error {
	packed, err := pack(text)
	if err != nil {
		return err
	}
	return w.run(ctx, `insert into versions(item, saved_at, saved_by, title_by, text_by, aside_at, revision, title, size, text)
		select id, coalesce(saved_at, created_at), coalesce(saved_by, author), coalesce(title_by, author), coalesce(text_by, author), ?2, revision - 1, title, ?3, ?4 from items where id = ?1`, id, w.now, len(text), packed)
}

// was makes of an opened item what it said at a time: the version that was saved just then, or last before that, or the
// oldest there is.
func (w work) was(ctx context.Context, i *Item, then time.Time) (*Version, error) {
	v := Version{Title: i.Title, Size: i.Size, Current: true}
	var saved int64
	_, err := scanned(ctx, w, []any{&saved, &v.By}, "select coalesce(i.saved_at, i.created_at), a.name from items i join agents a on a.id = coalesce(i.saved_by, i.author) where i.id = ?", i.ID)
	if err != nil {
		return nil, err
	}
	v.Saved = at(saved)
	old := Version{}
	var packed []byte
	found, err := scanned(ctx, w, []any{&old.id, &saved, &old.By, &old.Title, &old.Size, &packed}, versionAt, i.ID, then.UnixMilli(), saved)
	if err != nil || !found {
		return &v, err
	}
	old.Saved, i.Title, i.Size = at(saved), old.Title, old.Size
	i.Text, err = unpack(packed)
	return &old, err
}

// ofUser gives an opened item what else the user wrote in it: when they last had a title and a text of theirs in it, where those of
// now are not, and each sentence they said when they finished it, but for the one that is the result of now.
func (w work) ofUser(ctx context.Context, s *Shown) error {
	var title, text maybe
	_, err := scanned(ctx, w, []any{&title, &text}, userVersions, s.Item.ID)
	if err != nil {
		return err
	}
	s.UserTitle, s.UserText = title.Time, text.Time
	s.Said, err = sqlitestore.All(ctx, w, func(r *sql.Rows) (o Word, err error) {
		var said int64
		err = r.Scan(&said, &o.Line)
		o.Created = at(said)
		return o, err
	}, `select happened_at, words from moves m where item = ?1 and words <> ''
		and not (words = ?2 and id = (select max(id) from moves where item = ?1 and what in ('done', 'dropped'))) order by id`, s.Item.ID, s.Item.Result)
	return err
}

// forgets deletes the older versions of a document or work, and says how many are left: what the user wrote goes only by
// their own word, and of a version with a title or a text of theirs the other one goes.
// The file is written anew the next night, so that none of it is left there.
func (w work) forgets(ctx context.Context, id int64, by rule.Who) (left int, err error) {
	err = w.run(ctx, "delete from versions where item = ?1 and (?2 = 1 or 1 not in (title_by, text_by))", id, by.Agent)
	err = w.runIf(ctx, err, "update versions set title = iif(title_by = 1, title, ''), text = iif(text_by = 1, text, x''), size = iif(text_by = 1, size, 0) where item = ?", id)
	err = w.runIf(ctx, err, "update moves set words = '' where item = ?1 and ?2 = 1 and words <> ''", id, by.Agent)
	err = w.runIf(ctx, err, wipes, w.now)
	if err != nil {
		return 0, err
	}
	left, _, err = one[int](ctx, w, "select count(*) from versions where item = ?", id)
	return left, err
}

// thins deletes the versions that were set aside as long ago as [rule.Keeping.Version] says, and of those that were for a day all but the last of
// each day of that zone. What the user wrote stays.
func (w work) thins(ctx context.Context, zone *time.Location) error {
	if w.spared != 0 {
		return nil // the next night does it
	}
	var err error
	if w.keep.Version != 0 {
		_, east := w.time().In(zone).Zone()
		err = w.run(ctx, oldVersions, w.now-millis(w.keep.Version))
		err = w.runIf(ctx, err, thinVersions, w.now-millis(rule.EachVersionLasts), east*1000)
		err = w.runIf(ctx, err, keptVersions, w.now-millis(rule.EachVersionLasts), east*1000)
	}
	return w.runIf(ctx, err, "update clock set thinned_at = ?", w.now)
}

func pack(text string) ([]byte, error) {
	var b bytes.Buffer
	z, err := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	if err == nil {
		_, err = io.WriteString(z, text)
	}
	if err == nil {
		err = z.Close()
	}
	return b.Bytes(), err
}

func unpack(packed []byte) (string, error) {
	if len(packed) == 0 { // somebody has deleted it
		return "", nil
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	_, err = io.Copy(&b, io.LimitReader(z, rule.MaxDocument)) // no document is longer
	return b.String(), err
}

const (
	versionsOf = "select v.id, v.saved_at, a.name, v.title, v.size from versions v join agents a on a.id = v.saved_by where v.item = ? order by v.id desc"
	versionAt  = `select v.id, v.saved_at, a.name, v.title, v.size, v.text from versions v join agents a on a.id = v.saved_by
		where v.id = coalesce((select max(id) from versions where item = ?1 and saved_at = ?2), iif(?3 <= ?2, null,
			coalesce((select max(id) from versions where item = ?1 and saved_at <= ?2), (select min(id) from versions where item = ?1))))`
	userVersions = `select iif(coalesce(i.title_by, i.author) = 1, null, (select v.saved_at from versions v where v.item = i.id and v.title_by = 1 order by v.id desc limit 1)),
			iif(coalesce(i.text_by, i.author) = 1, null, (select v.saved_at from versions v where v.item = i.id and v.text_by = 1 order by v.id desc limit 1))
		from items i where i.id = ?`
	oldVersions  = "delete from versions where aside_at between 0 and ? and 1 not in (title_by, text_by)"
	thinVersions = `delete from versions where thinned = 0 and aside_at between 0 and ?1 and 1 not in (title_by, text_by)
		and exists(select 1 from versions v where v.item = versions.item and v.id > versions.id and (v.saved_at + ?2) / 86400000 = (versions.saved_at + ?2) / 86400000)`
	// keptVersions are looked at no more, or in another time zone two days could become one. One of the day of the words of now is
	// not the last of that day yet.
	keptVersions = `update versions set thinned = 1 where thinned = 0 and aside_at between 0 and ?1
		and not exists(select 1 from items i where i.id = versions.item and (coalesce(i.saved_at, i.created_at) + ?2) / 86400000 = (versions.saved_at + ?2) / 86400000)`
	// wipes notes that words were deleted which can still be somewhere in the file.
	wipes = "update clock set wiped_at = coalesce(wiped_at, ?1), wiped_last_at = ?1"
)
