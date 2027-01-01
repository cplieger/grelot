//go:build linux

// Package store keeps all that grelot knows: the agents, their places, the items
// and the news about them. Every call is one save or one read, and takes and
// gives plain Go types.
package store

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/go/storewire/needsapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
)

const (
	// FileName is the name of the one file of the store, for the commands of the server. It is that of the app, so that a backup is
	// grelot-<time>.db.
	FileName = App
	// PeopleName is that of the file beside it, which is not this package's, and has as many backups.
	PeopleName = "accounts"
	newMark    = "lower(hex(randomblob(6)))"
)

//go:embed tables.sql
var tables string

// answers are the kept answers of the calls that make something. They lie in the same file, so
// that one is saved together with what the call has made. No backup has them: they are for a call that is sent again within minutes.
var answers = func() sqlitestore.Part {
	p := storewire.Part()
	p.NoBackup = append(p.NoBackup, "storewire_answers")
	return p
}()

var part = sqlitestore.Part{
	Name:  "app",
	Steps: []sqlitestore.Step{{SQL: tables}, {SQL: connections}},
	// The keys are those of one server, and a backup can go to another. See [keysOf].
	Secret: []string{"machines.key", "connections.sealed", "connections.off_mark"},
	Sealed: []string{"connections.sealed"},
}

// anew has a store that was put back take no page and no wake of before for one of its own, and wake again whoever has something
// to read in it. Where no file of today says which numbers were given out since, those of the items go on far behind the last one,
// 10,000 for each day of the backup and one more: a link of today must not lead to something else.
func anew(ctx context.Context, today, tx *sqlitestore.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, "update clock set restored = 1, mark = "+newMark)
	if err == nil {
		_, err = tx.ExecContext(ctx, "update agents set signalled_at = null where signalled_at is not null")
	}
	if err == nil && today != nil {
		if err = keysOf(ctx, today, tx); err == nil {
			err = movedSince(ctx, today, tx, now)
		}
	}
	if err == nil && today == nil {
		if _, err = tx.ExecContext(ctx, "insert into sqlite_sequence(name, seq) select 'items', 0 where not exists(select 1 from sqlite_sequence where name = 'items')"); err == nil {
			_, err = tx.ExecContext(ctx, "update sqlite_sequence set seq = seq + 10000 * (1 + max(0, ?1 - (select ran_at from clock)) / 86400000) where name = 'items'", now.UnixMilli())
		}
	}
	return err
}

// keysOf gives the machines the keys that they have today. One that came since the backup is there again too, with no agents, or has
// those of the machine of its name when the backup is of another server, as in [Store.Machine]. A key that the backup has itself stays
// where it is there.
func keysOf(ctx context.Context, today, tx *sqlitestore.Tx) error {
	type machine struct {
		id, created int64
		name, key   string
	}
	all, err := sqlitestore.All(ctx, today, func(r *sql.Rows) (m machine, err error) {
		return m, r.Scan(&m.id, &m.created, &m.name, &m.key)
	}, "select id, created_at, name, key from machines where key is not null")
	var since []machine
	for _, m := range all {
		if err != nil {
			break
		}
		var known int64
		if known, _, err = sqlitestore.One(ctx, tx, value[int64], "update or ignore machines set key = ?, name = ? where id = ? and created_at = ? returning id", m.key, m.name, m.id, m.created); known == 0 {
			since = append(since, m)
		}
	}
	w := work{Tx: tx}
	there := make([]string, len(all)) // and no other key is one any more
	for i, m := range all {
		there[i] = m.key
	}
	for _, m := range since {
		if err == nil {
			err = w.takesOver(ctx, m.key, m.name, there)
		}
		err = w.runIf(ctx, err, "insert or ignore into machines(name, key, created_at) values(?, ?, ?)", m.name, m.key, m.created)
	}
	return err
}

// movedSince leaves each agent on the machine where it is today, when that is another one than in the backup. Its next session there
// is the agent, and none on the machine of before.
func movedSince(ctx context.Context, today, tx *sqlitestore.Tx, now time.Time) error {
	type agent struct {
		id, created int64
		key         string
	}
	all, err := sqlitestore.All(ctx, today, func(r *sql.Rows) (a agent, err error) {
		return a, r.Scan(&a.id, &a.created, &a.key)
	}, "select a.id, a.created_at, m.key from agents a cross join machines m on m.id = a.machine where m.key is not null")
	for _, a := range all {
		if err == nil {
			_, err = tx.ExecContext(ctx, "update agents set machine = m.id, "+nowhere+" from machines m where m.key = ?2 and agents.id = ?3 and agents.created_at = ?4 and agents.machine <> m.id", now.UnixMilli(), a.key, a.id, a.created)
		}
	}
	return err
}

// Config says where the store is.
type Config struct {
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// Logger takes what the library says about its files, and that something was not
	// saved which a read left behind. It is slog.Default() when nil.
	Logger *slog.Logger
	// Dir is the folder of the app's data. The live files lie in sqlite-live
	// below it, the backups in backups.
	Dir string
	// Key is where the server has its own key, in Dir when empty. It is in no backup.
	Key string
	// Place is where folders for the backups are mounted, [Mounts] for a server. Empty is nowhere.
	Place string
	// Version is the app's.
	Version string
	// Beside are the files of others that open and are backed up together with the store.
	Beside []sqlitestore.File
	// Old takes only a store that is there: a first start is not for a command to make.
	Old bool
}

// Mounts is where the folders lie that the backups can go to, each a mount of its own.
const Mounts = "/backups"

// afar are the names of our backups where folders for them are mounted, in which other programs can have theirs.
func (c Config) afar() (all []string) {
	if c.Place == "" {
		return nil
	}
	own := App + "-*.db"
	all = []string{filepath.Join(c.Place, own)}
	mounts, _ := os.ReadDir(c.Place) // where it cannot be read, the library says so of the name above
	for _, m := range mounts {
		if m.IsDir() && m.Name() != "lost+found" { // each new disk has that one, closed to everybody
			all = append(all, filepath.Join(c.Place, m.Name(), own))
		}
	}
	return all
}

// shareWait is how long a folder on a share has to say what is in it.
const shareWait = 5 * time.Second

// found are the backups that are there. With an error there can be more.
func (c Config) found(ctx context.Context) ([]string, error) {
	type look struct {
		err error
		all []string
	}
	done := make(chan look, 1)
	go func() { // a share that is gone can hold up whoever asks it, for ever
		var l look
		for _, names := range append(c.afar(), filepath.Join(c.backups(), "*.db")) {
			dir, pattern := filepath.Split(names)
			there, err := os.ReadDir(dir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				l.err = errors.Join(l.err, err)
			}
			for _, f := range there {
				if is, _ := filepath.Match(pattern, f.Name()); is {
					l.all = append(l.all, filepath.Join(dir, f.Name()))
				}
			}
		}
		done <- l
	}()
	ctx, cancel := context.WithTimeout(ctx, shareWait)
	defer cancel()
	select {
	case l := <-done:
		return l.all, l.err
	case <-ctx.Done():
		return nil, fmt.Errorf("a folder for the backups does not answer: %w", ctx.Err())
	}
}

// KeyFile is the path of the server's own key.
func (c Config) KeyFile() string { return cmp.Or(c.Key, filepath.Join(c.Dir, "keys", "grelot.key")) }

func (c Config) library() sqlitestore.Config {
	return c.with(NewSettings())
}

func (c Config) with(s *Settings) sqlitestore.Config {
	now, ours := c.Now, part
	if now == nil {
		now = time.Now
	}
	ours.Restored = func(ctx context.Context, today, tx *sqlitestore.Tx) error { return anew(ctx, today, tx, now()) }
	ours.WentBack = ours.Restored
	return sqlitestore.Config{
		Dir: filepath.Join(c.Dir, "sqlite-live"), Version: c.Version, Logger: c.Logger, Signs: append([]string{c.KeyFile()}, c.afar()...), // a share is asked last
		Files: append([]sqlitestore.File{{Name: FileName, Parts: []sqlitestore.Part{answers, s.All.Part(), settingsapi.Part(), needsapi.Part(), ours}}}, c.Beside...),
	}
}

// Store is the open store.
type Store struct {
	set *sqlitestore.Set
	db  *sqlitestore.DB
	now func() time.Time
	log *slog.Logger

	sections *Settings
	spared   sparing

	started int64
	ran     time.Time     // see Ran
	gap     time.Duration // how far the clock can be from the last beat without a move of the deadlines
}

// Files are the open files of the server. One of them can be lost while the others work.
type Files struct {
	*sqlitestore.Set
	sections *Settings
	c        Config
}

// OpenFiles opens the files. A folder without files and without backups is a first start and gets new ones. Its errors are those
// of the library.
func OpenFiles(ctx context.Context, c Config) (*Files, error) {
	sections := NewSettings()
	config := c.with(sections)
	set, err := sqlitestore.Open(ctx, config)
	if errors.Is(err, sqlitestore.ErrMissing) && !c.Old {
		missing := err
		if set, err = sqlitestore.Create(ctx, config); err != nil && c.keyless() { // there are backups, or nobody can tell
			if set, err = sqlitestore.CreateAnew(ctx, config); err == nil { // the first setup shows them
				c.saysFound(ctx)
			}
		}
		if errors.Is(err, sqlitestore.ErrExists) { // the other files are there
			err = missing
		}
	}
	if err != nil {
		return nil, err
	}
	return &Files{set, sections, c}, nil
}

// Open opens the files with the store in them. Closing the store closes them.
func Open(ctx context.Context, c Config) (*Store, error) {
	f, err := OpenFiles(ctx, c)
	if err != nil {
		return nil, err
	}
	s, err := f.Store(ctx)
	if err != nil {
		return nil, errors.Join(err, f.Close(context.WithoutCancel(ctx)))
	}
	return s, nil
}

// Store opens the store and moves the deadlines when the server was off. Nobody can be woken until [Store.Reachable] says so
// again.
func (f *Files) Store(ctx context.Context) (*Store, error) {
	set, c := f.Set, f.c
	s := &Store{set: set, sections: f.sections, spared: settingsapi.SparedBefore, now: c.Now, log: c.Logger, gap: rule.OffAtStart}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.started = s.now().UnixMilli()
	var err error
	if s.db, err = set.DB(FileName); err == nil {
		var ran maybe
		_, err = seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
			return scanned(ctx, w, []any{&ran}, "select ran_at from clock")
		})
		s.ran = ran.Time
	}
	if err == nil {
		err = s.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return s.sections.ask(ctx, tx, c.holds(ctx, tx)) })
	}
	if err == nil {
		err = s.save(ctx, func(ctx context.Context, w work) error { return w.start(ctx, s.ran) })
	}
	if err != nil {
		return nil, err
	}
	s.gap = rule.OffAfter
	return s, nil
}

// holds says that there is something that the settings could end or remove. When nobody can read that, there is.
func (c Config) holds(ctx context.Context, tx *sqlitestore.Tx) bool {
	is, _, err := sqlitestore.One(ctx, tx, value[bool], "select exists(select 1 from items) or exists(select 1 from agents where id > 1)")
	backups, unread := c.found(ctx)
	return is || len(backups) > 0 || errors.Join(err, unread) != nil
}

// saysFound says that a store begins empty where backups of one from before lie, or can lie.
func (c Config) saysFound(ctx context.Context) {
	log := c.Logger
	if log == nil {
		log = slog.Default()
	}
	all, err := c.found(ctx)
	if err != nil {
		log = log.With("error", err.Error())
	}
	log.Warn("store.backups.found", "count", len(all), "files", all[:min(len(all), 10)], "detail", "The store begins empty, and backups of an earlier one are there, or a folder for them cannot be read. To have one back, stop the server and run grelotd store restore <name>, with --from=<folder> when it lies in a folder below "+Mounts+". To begin empty, make your account: the backups stay where they are.")
}

// keyless says that there is no key of a server, which makes its own once there is a store. With one the store was here, and is lost.
func (c Config) keyless() bool {
	_, err := os.Lstat(c.KeyFile())
	return errors.Is(err, fs.ErrNotExist)
}

// Close waits for what runs and closes the store.
func (s *Store) Close(ctx context.Context) error { return s.set.Close(ctx) }

// Files are the open files, of which the store is one.
func (s *Store) Files() *sqlitestore.Set { return s.set }

// DB is the file, for the answers that are kept in it.
func (s *Store) DB() *sqlitestore.DB { return s.db }

// Stopped is closed when nobody knows how a save ended. The store then refuses
// everything until it is opened again.
func (s *Store) Stopped() <-chan struct{} { return s.db.Stopped() }

// OnNews calls do with each agent that got news which wakes it, once that is saved.
// do does not call the store. stop ends it.
func (s *Store) OnNews(do func(agent int64)) (stop func()) {
	return s.db.OnSaved(func(all []sqlitestore.Change) {
		for _, c := range all {
			if c.Kind != kindNews {
				continue
			}
			for _, key := range c.Keys {
				if agent, err := strconv.ParseInt(key, 10, 64); err == nil {
					do(agent)
				}
			}
		}
	})
}

// kindNews are the news that wake, each change with the agents they are for.
const kindNews = "news"

// work is one save or one read. All of it happens at one time.
type work struct {
	*sqlitestore.Tx
	sections *Settings
	now      int64
	started  int64        // when the store was opened
	sparing  sparing      // reads spared
	spared   int64        // what is from before it stays for now, for a save. 0 when nobody has just made a time shorter
	keep     rule.Keeping // how long things stay, for a save
	log      *slog.Logger // its lines come once this save is on the disk
}

// sparing is [settingsapi.SparedBefore].
type sparing func(ctx context.Context, q sqlitestore.Queryer, section string) (time.Time, error)

func (s *Store) work(tx *sqlitestore.Tx) work {
	return work{Tx: tx, sections: s.sections, sparing: s.spared, now: s.now().UnixMilli(), started: s.started}
}

// begin is the beginning of every save: the deadlines move when the clock has, and what holds now is read.
func (w *work) begin(ctx context.Context, gap time.Duration) (off time.Duration, err error) {
	if off, err = w.catchUp(ctx, gap); err == nil {
		w.keep, err = w.keeping(ctx)
	}
	if err == nil {
		var before time.Time
		if before, err = w.sparing(ctx, w.Tx, sectionKeeping); !before.IsZero() {
			w.spared = before.UnixMilli()
		}
	}
	if err != nil {
		return off, err
	}
	was, err := Applied(ctx, *w)
	if err == nil && w.keep.Shorter(&was) { // somebody has confirmed the settings since
		err = w.resettle(ctx, was)
	}
	return off, err
}

// saved is what do returns when all it did is on the disk.
func saved[T any](ctx context.Context, s *Store, do func(context.Context, work) (T, error)) (T, error) {
	var off time.Duration
	var lines pending
	v, err := result(ctx, s, s.db.Save, func(ctx context.Context, w work) (v T, err error) {
		lines.records = nil
		w.log = slog.New(&lines)
		if off, err = w.begin(ctx, s.gap); err != nil {
			return v, err
		}
		return do(ctx, w)
	})
	if err == nil && off != 0 {
		s.log.InfoContext(ctx, "clock.gap.moved", "seconds", off.Seconds())
	}
	if err == nil {
		lines.write(ctx, s.log.Handler())
	}
	return v, err
}

// pending are lines for the log that wait until the save is on the disk.
type pending struct{ records []slog.Record }

// Enabled takes every line: who writes it at last says which.
func (*pending) Enabled(context.Context, slog.Level) bool { return true }

// Handle keeps a line.
func (p *pending) Handle(_ context.Context, r slog.Record) error { //nolint:gocritic // the form of slog.Handler
	p.records = append(p.records, r.Clone())
	return nil
}

// WithAttrs is not used here.
func (p *pending) WithAttrs([]slog.Attr) slog.Handler { return p }

// WithGroup is not used here.
func (p *pending) WithGroup(string) slog.Handler { return p }

func (p *pending) write(ctx context.Context, to slog.Handler) {
	for i := range p.records {
		if r := p.records[i]; to.Enabled(ctx, r.Level) {
			_ = to.Handle(ctx, r)
		}
	}
}

// happened writes a line once the save is on the disk. None of its fields is something that somebody wrote.
func (w work) happened(event string, fields ...any) {
	if w.log != nil {
		w.log.Info(event, fields...)
	}
}

// seen is what do reads, all of it from one moment.
func seen[T any](ctx context.Context, s *Store, do func(context.Context, work) (T, error)) (T, error) {
	return result(ctx, s, s.db.Read, do)
}

// left is what do reads, together with what that leaves behind: with leave it saves it. A
// store that is full, busy or no longer in its place is logged and stops no read.
func left[T any](ctx context.Context, s *Store, do func(ctx context.Context, w work, leave bool) (T, error)) (T, error) {
	v, err := saved(ctx, s, func(ctx context.Context, w work) (T, error) { return do(ctx, w, true) })
	if !errors.Is(err, sqlitestore.ErrFull) && !errors.Is(err, sqlitestore.ErrBusy) && !errors.Is(err, sqlitestore.ErrGone) {
		return v, err
	}
	s.log.WarnContext(ctx, "store.trace.failed", "error", err.Error())
	return seen(ctx, s, func(ctx context.Context, w work) (T, error) { return do(ctx, w, false) })
}

type during = func(context.Context, func(context.Context, *sqlitestore.Tx) error) error

func result[T any](ctx context.Context, s *Store, in during, do func(context.Context, work) (T, error)) (T, error) {
	var v, none T
	err := in(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		v, err = do(ctx, s.work(tx))
		return err
	})
	if err != nil {
		return none, err
	}
	return v, nil
}

func (s *Store) save(ctx context.Context, do func(context.Context, work) error) error {
	_, err := saved(ctx, s, func(ctx context.Context, w work) (struct{}, error) { return struct{}{}, do(ctx, w) })
	return err
}

// oneByOne does something with each of these, in a save of its own, and gives what came of those that were saved. One that fails
// holds up none of the others, and the error names each. It gives up when no save would succeed.
func oneByOne[T any](ctx context.Context, s *Store, ids []int64, do func(work, context.Context, int64) (T, error)) (all []T, err error) {
	for _, id := range ids {
		v, failed := saved(ctx, s, func(ctx context.Context, w work) (T, error) { return do(w, ctx, id) })
		if failed == nil {
			all = append(all, v)
			continue
		}
		err = errors.Join(err, fmt.Errorf("%d: %w", id, failed))
		for _, whole := range []error{ctx.Err(), sqlitestore.ErrFull, sqlitestore.ErrBusy, sqlitestore.ErrUnknown, sqlitestore.ErrGone, sqlitestore.ErrClosed} {
			if whole != nil && errors.Is(failed, whole) {
				return all, err
			}
		}
	}
	return all, err
}

func (w work) time() time.Time { return at(w.now) }

func (w work) run(ctx context.Context, query string, args ...any) error {
	_, err := w.ExecContext(ctx, query, args...)
	return err
}

// one reads the only column of the first row.
func one[T any](ctx context.Context, w work, query string, args ...any) (v T, found bool, err error) {
	return sqlitestore.One(ctx, w, value[T], query, args...)
}

// each reads the only column of every row.
func each[T any](ctx context.Context, w work, query string, args ...any) ([]T, error) {
	return sqlitestore.All(ctx, w, value[T], query, args...)
}

// scanned reads the first row into these places.
func scanned(ctx context.Context, w work, into []any, query string, args ...any) (found bool, err error) {
	_, found, err = sqlitestore.One(ctx, w, func(r *sql.Rows) (struct{}, error) { return struct{}{}, r.Scan(into...) }, query, args...)
	return found, err
}

func value[T any](r *sql.Rows) (v T, err error) {
	err = r.Scan(&v)
	return v, err
}

// list is values as one argument, for json_each.
func list[T any](all []T) string {
	b, err := json.Marshal(all)
	if err != nil || all == nil {
		return "[]"
	}
	return string(b)
}

func at(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

// maybe reads a time that a row may lack, as the zero time then.
type maybe struct{ time.Time }

var _ sql.Scanner = (*maybe)(nil) // rows take it as any

// Scan takes a count of milliseconds or NULL.
func (m *maybe) Scan(v any) error {
	var ms sql.Null[int64]
	if err := ms.Scan(v); err != nil {
		return err
	}
	m.Time = time.Time{}
	if ms.Valid {
		m.Time = at(ms.V)
	}
	return nil
}

func millis(d time.Duration) int64 { return d.Milliseconds() }

// orNull is v, or NULL for the zero value.
func orNull[T comparable](v T) any {
	if v == *new(T) {
		return nil
	}
	return v
}
