//go:build linux

package store_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func (h *home) config() store.Config {
	return store.Config{Dir: h.dir, Version: "test", Now: h.now, Logger: slog.New(slog.NewTextHandler(h.log, nil))}
}

func (h *home) backups() *backup.Backups {
	h.t.Helper()
	b, err := backup.New(h.config().Backup(func() *sqlitestore.Set {
		if h.Store == nil { // it was never open
			return nil
		}
		return h.Files()
	}))
	ok(h.t, err)
	return b
}

// backup makes one, and gives its name and the file.
func (h *home) backup(why backup.Reason) (name string, file []byte) {
	h.t.Helper()
	made, err := h.backups().Run(h.t.Context(), why, "")
	ok(h.t, err)
	if len(made) != 1 {
		h.t.Fatalf("made %+v", made)
	}
	file, err = os.ReadFile(filepath.Join(h.dir, "backups", made[0].Name))
	ok(h.t, err)
	return made[0].Name, file
}

func (h *home) restore(name string) {
	h.t.Helper()
	h.putBack(name)
	ok(h.t, store.Confirm(h.t.Context(), store.Config{Dir: h.dir, Now: h.now, Version: "test"}))
	h.open()
}

// putBack restores a backup, with settings that nobody has confirmed, and leaves the store closed.
func (h *home) putBack(name string) {
	h.t.Helper()
	h.stop()
	ok(h.t, h.backups().Restore(h.t.Context(), backup.Choice{Names: []string{name}}))
}

// "Everything of the store is in a backup", but the kept answers of calls that were sent twice: a call of before a restore is
// none that this store has answered.
func TestBackup_tables(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.fill()
	at := h.now().UnixMilli()
	h.put("update machines set key = 'sentinel'")
	h.put("insert into settingsapi_waits values('trusts', 1)")
	h.put("insert into settingsapi_shorter values('keeping', 1, 0)")
	h.put("insert into needs_first values('store_log_long', 'grelot', 1)")
	h.put("insert into needs_mutes values('store_log_long', 'grelot', 'x', 1, 'user', null, null, '')")
	h.put("insert into needs_seen values('user', 1)")
	h.put(`update agents set environment = 'e', system = 'linux', before = 'b', taken_at = ?1, reminded_at = ?1, work_asked_at = ?1, missed_at = ?1, wake = 1, got_wake = 1, signalled_at = ?1, page = 1, ended_at = ?1 where id = 2`, at)
	h.put(`update items set answers = 1, helper = 'h', sat_on = 1, sat_in = '[]', owner = 2, state = 'done', was = 'open', begun_at = ?1, finished_at = ?1, choices = '["a"]', rows = 1, closes_after = 1, closed_at = ?1,
		freed_by = 2, freed_helper = 'h', told_at = ?1, user_at = ?1, taken_back_at = ?1, changed_at = ?1, changed_by = 2, changed_from = 'open', attempt = 'a', saved_at = ?1, saved_by = 2, title_by = 2, text_by = 2, result = 'r'`, at)
	h.put(`insert into items(id, root, parent, depth, author, document, keep, title, text, said_at, created_at) values(2, 1, 1, 1, 2, 1, null, 't', 'text', ?1, ?1), (3, 1, 1, 1, 2, 0, 5, 't', 'text', ?1, ?1)`, at)
	h.put("insert into receivers values(1, 2)")
	h.put("insert into connections values(1, 'marotte', 'marotte', 'claude', 1, 1, 'tool:1', '{}', '[\"key\"]', 'sealed', 1, ?1, 401, 'mark', 1, ?1)", at)
	h.put("insert into asked(item, who, answered_at, choice) values(1, 2, ?, '[]')", at)
	h.put("insert into needs(item, needed, met_at, dropped_at) values(1, 2, ?1, ?1)", at)
	h.put("insert into needs(item, day_at) values(1, ?1)", at)
	h.put("insert into needs(item, words) values(1, 'words')")
	h.put("insert into moves(item, happened_at, who, what, words) values(1, ?, 2, 'done', 'words')", at)
	h.put("insert into places(agent, path, wakes, copy) values(2, '/workspace/x', 1, 'c')")
	h.put("insert into places(agent, item, wakes) values(2, 1, 1)")
	h.put("insert into repositories values('/workspace/x', 'example.org/x')")
	h.put("insert into news(agent, item, why, wakes, came_at, printed_at, page) values(2, 1, 'named', 1, 1, ?, 1)", at)
	h.put("insert into storewire_answers values(zeroblob(32), ?, zeroblob(32), zeroblob(32), 200, 'c', 'r', 'json', 'e', 'l', 1, x'00')", at)
	h.put("insert into settings_sections values('log', '{}', 't', 'w', 'm', 'user', ?, '{}')", at)
	h.put("insert into settings_secrets values('log', 's', 1, 'sealed', ?)", at)
	h.put("insert into settings_changes(at, who, section, fields) values(?, 'user', 'log', 'level')", at)
	storetest.Backup(t, h.DB(), "testdata/backup.txt")
}

// A text that was taken away is in no backup from then on, and leaves the store itself the night after.
func TestBackup_words(t *testing.T) {
	t.Parallel()
	const key = "sentinel-key-0123456789abcdef"
	long := key + " " + strings.Repeat("a", 6000)
	for name, away := range map[string]func(*cast){
		"a message is taken back": func(c *cast) { c.drop("ann", c.post("ann", atX, long).Item.ID) },
		"a message says something else": func(c *cast) {
			c.change("ann", c.post("ann", atX, long).Item.ID, "nothing")
		},
		"an older version is deleted": func(c *cast) {
			id := c.document("ann", atX, long).ID
			c.forward(time.Minute)
			c.save("ann", id, "without")
			c.edit("ann", store.Edit{Item: id, Forget: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCast(t)
			away(c)
			live := func() (found bool) { // the log beside the file too
				ok(t, filepath.WalkDir(filepath.Join(c.dir, "sqlite-live"), func(p string, d os.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return err
					}
					b, err := os.ReadFile(p)
					found = found || bytes.Contains(b, []byte(key))
					return err
				}))
				return found
			}
			if !live() {
				t.Fatal("it is gone already, so the test would see nothing")
			}
			made, file := c.backup(backup.Nightly)
			if bytes.Contains(file, []byte(key)) {
				t.Errorf("it stands in %s", made)
			}
			c.forward(18 * time.Hour) // three in the night
			if did, err := c.Night(t.Context()); err != nil || !did || live() {
				t.Errorf("Night() = %t, %v, and it stands in the store: %t", did, err, live())
			}
		})
	}
}

// again is the content of a store as text, without what a start and a restore change by themselves: the mark, and which wakes are
// out. No time passes in it.
func (h *home) again() string {
	h.t.Helper()
	h.put("update agents set signalled_at = null where signalled_at is not null")
	return clockRow.ReplaceAllString(h.dump(), "$1")
}

var clockRow = regexp.MustCompile(`(?m)^((?:clock|sqlitestore_\S+|settings_unsaved) \S*).*$|^settingsapi_.*\n|^storewire_answers.*\n`)

// lived is a store with something of everything in it.
func lived(t *testing.T) *cast {
	t.Helper()
	c := newCast(t)
	old := c.task("ann", atX)
	q := c.ask("ann", in(old), store.Ask{Who: []string{"user"}}).ID
	c.reply("user", q, "the words of the user")
	c.done("ann", old)
	for range 3 {
		c.passes(15 * day)
	}
	if !c.show("user", old).Item.Left {
		t.Fatal("nothing is left of the old work")
	}
	c.watch()
	d := c.document("eve", atX, "version one").ID
	c.forward(time.Minute)
	c.save("eve", d, "version two")
	c.done("ann", c.task("ann", in(d)))
	c.task("ann", in(c.task("ann", atX)))
	vote := c.ask("ann", atX, store.Ask{Who: []string{"eve", "joe"}, Choices: []string{"yes", "no"}}).ID
	c.choose("eve", vote, "yes")
	c.ask("ann", atX, store.Ask{Who: []string{"user"}})
	c.post("ann", toEve, "to eve alone")
	return c
}

// watch lets nobody lose their name for a long time.
func (c *cast) watch() {
	c.put("update agents set ended_at = null, ends_at = ? where id > 1", c.now().Add(1000*day).UnixMilli())
	c.put("update names set until_at = null where agent > 1")
}

// "Backup, restore into an empty folder and over a newer store": what comes back is letter for letter what was there, and no number
// is given twice.
func TestBackup_comesBack(t *testing.T) {
	t.Parallel()
	for _, over := range []string{"an empty folder", "a newer store"} {
		t.Run(over, func(t *testing.T) {
			t.Parallel()
			c := lived(t)
			name, file := c.backup(backup.ByHand)
			want, last, newest := c.again(), int64(0), get[int64](c.home, "select max(id) from items")
			if over == "an empty folder" {
				c.stop()
				want = regexp.MustCompile(`(?m)^(machines .*) key of \w+ `).ReplaceAllString(want, "$1 <nil> ") // the keys are those of the server that is gone
				ok(t, errors.Join(os.RemoveAll(c.dir), os.MkdirAll(filepath.Join(c.dir, "backups"), 0o700), os.WriteFile(filepath.Join(c.dir, "backups", name), file, 0o600)))
			} else {
				last = c.post("ann", atX, "since then").Item.ID
				c.agent("later", "/workspace/x")
			}
			c.restore(name)
			if got := c.again(); got != want {
				t.Errorf("it is\n%s\nwant\n%s", got, want)
			}
			if problems, err := c.DB().Check(t.Context()); err != nil || len(problems) > 0 {
				t.Errorf("the file has %v, %v", problems, err)
			}
			// Nobody knows which numbers a store that is gone has given out since.
			if id := c.post("ann", atX, "new").Item.ID; id <= last || over == "an empty folder" && id <= newest+10_000 {
				t.Errorf("the number %d can have been given before, after %d and %d", id, newest, last)
			}
			if _, err := c.Caller(t.Context(), c.on("one", "later")); over != "an empty folder" {
				refused(t, err, store.NotRegistered)
			}
			if n := c.Ran(); !n.Equal(c.now()) {
				t.Errorf("it ran last at %v", n)
			}
		})
	}
}

// "After a restore today's people and keys stay": each machine has the key of today and its agents, one that came since too. On
// another server the first key of the same name has them.
func TestBackup_keys(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ann := c.id["ann"]
	name, file := c.backup(backup.ByHand)
	if bytes.Contains(file, []byte("key of")) {
		t.Error("a key is in the backup")
	}
	renamed, err := c.Machine(t.Context(), "key of one", "the first", keys())
	ok(t, err)
	_, err = c.Machine(t.Context(), "key of later", "later", keys())
	ok(t, err)
	c.restore(name)
	is := func(key, called string, want int64) {
		t.Helper()
		if id, err := c.Machine(t.Context(), key, called, keys()); err != nil || id != want {
			t.Errorf("%s of %q is machine %d, %v, want %d", key, called, id, err, want)
		}
	}
	is("key of one", "the first", renamed)
	if n := get[int](c.home, "select count(*) from machines where key = 'key of later' and name = 'later'"); n != 1 {
		t.Errorf("the machine that came since is there %d times", n)
	}
	if a, err := c.Behind(t.Context(), nil, "key of one", store.Session{Tool: "claude", ID: "ann"}); err != nil || a.ID != ann {
		t.Errorf("ann is %d, %v, want %d", a.ID, err, ann)
	}
	c.stop()
	ok(t, errors.Join(os.RemoveAll(c.dir), os.MkdirAll(filepath.Join(c.dir, "backups"), 0o700), os.WriteFile(filepath.Join(c.dir, "backups", name), file, 0o600)))
	c.restore(name)
	if a, err := c.Behind(t.Context(), nil, "key of one", store.Session{Tool: "claude", ID: "ann"}); err != nil || a.ID != 0 {
		t.Errorf("on another server the old key is %d, %v", a.ID, err)
	}
	is("another key", "one", renamed)
	if second, err := c.Machine(t.Context(), "a third key", "one", keys("another key")); err != nil || second == renamed {
		t.Errorf("two keys are one machine: %d, %v", second, err)
	}
}

// "On another server the first key of the same name has them", also when its agent was there before the backup came.
func TestBackup_keyOfAnotherServer(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ann := c.id["ann"]
	name, file := c.backup(backup.ByHand)
	other := newHome(t)
	other.clock.forward(time.Hour)
	_, err := other.Register(t.Context(), store.Session{Machine: other.machine("One"), Tool: "claude", ID: "new here"}, store.Details{Name: "joe", Description: "works"})
	ok(t, err)
	_, err = other.Register(t.Context(), store.Session{Machine: other.machine("later"), Tool: "claude", ID: "later"}, store.Details{Name: "eve", Description: "works"})
	ok(t, err)
	backups := filepath.Join(other.dir, "backups")
	ok(t, errors.Join(os.MkdirAll(backups, 0o700), os.WriteFile(filepath.Join(backups, name), file, 0o600)))
	other.restore(name)
	if a, err := other.Behind(t.Context(), nil, "key of One", store.Session{Tool: "claude", ID: "ann"}); err != nil || a.ID != ann {
		t.Errorf("behind the key of the machine with that name is %d, %v, want ann, %d", a.ID, err, ann)
	}
	if n := get[int](other, "select count(*) from machines where name = 'later'"); n != 1 {
		t.Errorf("the machine that only the other server has is there %d times", n)
	}
}

// "A name that was moved since the backup stays where it is": the machine that had it before is not its agent again.
func TestBackup_movedName(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ann, eve := c.id["ann"], c.id["eve"]
	name, _ := c.backup(backup.ByHand)
	other := c.machine("a new laptop")
	_, err := c.MoveAgent(t.Context(), "ann", other)
	ok(t, err)
	c.restore(name)
	behind := func(key, session string) int64 {
		t.Helper()
		a, err := c.Behind(t.Context(), nil, key, store.Session{Tool: "claude", ID: session})
		ok(t, err)
		return a.ID
	}
	if got := behind("key of one", "ann"); got != 0 {
		t.Errorf("the machine of before is agent %d again", got)
	}
	if got := behind("key of one", "eve"); got != eve {
		t.Errorf("eve, who was not moved, is %d, want %d", got, eve)
	}
	a, err := c.Register(t.Context(), store.Session{Machine: c.machine("a new laptop"), Tool: "claude", ID: "another"}, store.Details{Name: "ann"})
	if err != nil || a.ID != ann {
		t.Errorf("ann on her new machine is %d, %v, want %d", a.ID, err, ann)
	}
}

// A key of then that is none any more keeps no machine for itself: the one of today with its label has the agents there.
func TestBack_keyMadeAnew(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ann := c.id["ann"]
	other := newHome(t)
	other.clock.forward(time.Hour)
	_, err := other.Register(t.Context(), store.Session{Machine: other.machine("one"), Tool: "claude", ID: "foreign"}, store.Details{Name: "joe", Description: "works"})
	ok(t, err)
	name, file := other.backup(backup.ByHand)
	backups := filepath.Join(c.dir, "backups")
	ok(t, errors.Join(os.MkdirAll(backups, 0o700), os.WriteFile(filepath.Join(backups, name), file, 0o600)))
	c.restore(name)
	_, err = c.Machine(t.Context(), "key made anew", "one", keys())
	ok(t, err)
	c.stop()
	ok(t, store.Back(t.Context(), store.Config{Dir: c.dir, Now: c.now, Version: "test"}))
	c.open()
	if a, err := c.Behind(t.Context(), nil, "key made anew", store.Session{Tool: "claude", ID: "ann"}); err != nil || a.ID != ann {
		t.Errorf("behind the key made anew is agent %d, %v, want ann, %d", a.ID, err, ann)
	}
}

// "`store back` takes a good earlier state": also when a key that it has came to the store of today since.
func TestBack_sameKey(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ann, conf := c.id["ann"], store.Config{Dir: c.dir, Now: c.now, Version: "test"}
	c.forward(time.Hour) // a machine of the empty store is another one than that of before
	c.stop()
	ok(t, store.Reset(t.Context(), conf))
	c.open()
	c.machine("two")
	c.agentOn("one", "ann")
	c.stop()
	ok(t, store.Back(t.Context(), conf))
	c.open()
	for _, key := range []string{"key of one", "key of two"} {
		if n := get[int](c.home, "select count(*) from machines where key = '"+key+"'"); n != 1 {
			t.Errorf("%d machines have the %s", n, key)
		}
	}
	if a, err := c.Behind(t.Context(), nil, "key of one", store.Session{Tool: "claude", ID: "ann"}); err != nil || a.ID != ann || a.Description != "works" {
		t.Errorf("behind the key of the first machine is %+v, %v, want agent %d", a, err, ann)
	}
}

// "Until somebody has confirmed the settings the app deletes nothing by age or number": after a restore everything stays, also a
// name and an item with a lifetime of its own, however long that takes. After the yes there is a day to put a time right.
func TestBackup_asksForTheSettings(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	old := c.post("ann", atX, "a message").Item.ID
	short, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "for five minutes", Keep: 5 * time.Minute})
	ok(t, err)
	name, _ := c.backup(backup.ByHand)
	c.putBack(name)
	c.open()
	pass := func(d time.Duration) {
		t.Helper()
		c.forward(d)
		_, err := c.EndNames(t.Context())
		ok(t, err)
		_, err = c.Sweep(t.Context())
		ok(t, err)
	}
	there := func(want int) {
		t.Helper()
		got := get[int](c.home, fmt.Sprintf("select count(*) from items where id in (%d, %d)", old, short.Item.ID)) + get[int](c.home, "select count(*) from agents where name = 'ann' and ended_at is null")
		if got != 3*want {
			t.Errorf("of the messages and the name there are %d, want %d", got, 3*want)
		}
	}
	for range 40 {
		pass(10 * day)
	}
	there(1)
	goesBy, err := c.Keeping(t.Context())
	ok(t, err)
	if goesBy != (rule.Keeping{}) {
		t.Errorf("nobody has seen the settings, and it goes by %+v", goesBy)
	}
	c.yes()
	for range 23 {
		pass(time.Hour)
	}
	there(1)
	pass(2 * time.Hour)
	there(0)
}

// What is talk goes with all names, and nothing else.
func TestEmpty(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	talk := c.post("ann", atX, "a sentinel message").Item.ID
	answer := c.reply("eve", talk, "an answer").Item.ID
	place := c.post("ann", atX, "a sentinel message with work in it").Item.ID
	work := c.work(c.reply("ann", place, "the text of the work").Item.ID, "eve")
	said := c.reply("joe", work, "talk about the work").Item.ID
	doc := c.document("eve", atX, "version one").ID
	c.forward(time.Minute)
	c.save("eve", doc, "version two")
	c.watch()
	toUser := c.ask("ann", atX, store.Ask{Who: []string{"user"}}).ID
	word := c.reply("user", toUser, "the words of the user").Item.ID
	chat := c.reply("joe", toUser, "somebody else").Item.ID
	vote := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID
	needed := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID
	waits := c.task("ann", atX, needed)
	mine := c.task("user", atX)
	c.hand("user", mine, "user")
	private := c.post("ann", toEve, "to eve alone").Item.ID
	ok(t, c.Follow(t.Context(), rule.User, store.Spot{Path: "/workspace/x"}))
	stale := c.ask("ann", atX, store.Ask{Who: []string{"user"}}).ID
	c.reply("user", stale, "the last word of the user")
	c.reply("ann", stale, "and one of ann behind it")
	if !slices.Contains(c.waits("user"), stale) {
		t.Fatalf("%v wait for the user, want %d too", c.waits("user"), stale)
	}
	c.put("insert into news(agent, item, why, wakes, came_at) values(1, ?, 'unkept', 1, 1)", waits)
	page, wake := c.give("eve", plenty).Given, c.woken("eve")

	e, err := c.Empty(t.Context())
	ok(t, err)
	if e.Names < 8 || e.Work != 3 || e.Documents != 1 || e.Questions != 2 || e.Messages != 8 {
		t.Errorf("Empty() = %+v", e)
	}
	for _, id := range []int64{talk, answer, said, chat, vote, private} {
		_, err := c.Look(t.Context(), c.by("user"), id, store.Part{})
		refused(t, err, store.NoItem)
	}
	for id, want := range map[int64]struct{ text, owner string }{
		work: {"the text of the work", ""}, doc: {"version two", ""}, word: {"the words of the user", ""}, mine: {"", "user"}, waits: {"", ""}, toUser: {"why?", ""}, place: {"", ""}, needed: {"why?", ""},
	} {
		if i := c.show("user", id).Item; i.Text != want.text || i.Owner != want.owner || (i.Title == "") != (id == place || id == word) {
			t.Errorf("%d is %q %q of %q, want %q of %q", id, i.Title, i.Text, i.Owner, want.text, want.owner)
		}
	}
	if v := c.versions("user", doc); len(v) != 1 || v[0].Size != len("version one") {
		t.Errorf("the document has the versions %+v", v)
	}
	if i := c.show("user", toUser).Item; i.Question == nil || i.Question.Asked[0].At.IsZero() {
		t.Errorf("the question to the user is %+v", i.Question)
	}
	c.sound(t, "it was emptied")
	if n := get[int](c.home, "select count(*) from moves where item = ? and what = 'free'", work); n != 1 {
		t.Errorf("the work was given up %d times", n)
	}
	for name, left := range map[string]string{"names": "select count(*) from names where agent > 1", "news": "select count(*) from news where agent > 1", "places": "select count(*) from places where agent > 1"} {
		if n := get[int](c.home, left); n != 0 {
			t.Errorf("%d %s are left", n, name)
		}
	}
	if news, follows := get[int](c.home, "select count(*) from news where agent = 1 and item = ? and printed_at is null", waits), get[int](c.home, "select count(*) from places where agent = 1"); news != 1 || follows != 1 {
		t.Errorf("of the user %d news and %d follows are left, want both", news, follows)
	}
	if slices.Contains(c.waits("user"), stale) {
		t.Error("what the user has answered waits for them again")
	}
	if n := get[int](c.home, "select count(*) from items where id = ? and closes_at is not null", stale); n != 1 {
		t.Error("and never closes")
	}
	_, err = c.Caller(t.Context(), c.session("eve"))
	says(t, err, store.NotRegistered, store.Facts{Name: "eve", Ended: c.now()})
	eve, err := c.Register(t.Context(), c.session("eve"), store.Details{Name: "eve", Description: "new"})
	ok(t, err)
	if eve.ID == c.id["eve"] {
		t.Error("eve is who it was before")
	}
	says(t, c.Printed(t.Context(), c.session("eve"), page), store.Restored, store.Facts{})
	says(t, c.noReaction(t.Context(), c.session("eve"), wake), store.Restored, store.Facts{})
	_, err = c.Take(t.Context(), store.Hand{By: rule.Who{Agent: eve.ID}, Item: work})
	ok(t, err)
	if problems, err := c.DB().Check(t.Context()); err != nil || len(problems) > 0 {
		t.Errorf("the file has %v, %v", problems, err)
	}
	c.forward(18 * time.Hour)
	if _, err = c.Night(t.Context()); err != nil || c.inFile("sentinel message") {
		t.Errorf("the words are still in the file, %v", err)
	}
}

// Whatever everybody has done: work, documents, questions to the user and what is left stay as they were, and nothing else has
// words.
func TestEmpty_random(t *testing.T) {
	t.Parallel()
	for seed := range uint64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			p := newEverybody(t, rand.New(rand.NewPCG(seed, 5)))
			for range 70 {
				p.step()
				p.sweeps(false)
			}
			before := p.rows()
			ofUser := map[int64]bool{}
			for id, i := range before {
				ofUser[id] = p.question(before, i) != 0
			}
			_, err := p.Empty(t.Context())
			ok(t, err)
			is := p.rows()
			for id, i := range before {
				got, there := is[id]
				switch {
				case i.left || i.document || i.line() || ofUser[id]:
					want := i
					if _, there := is[i.answers]; !there {
						want.answers = 0
					}
					if want.owner > 1 && (i.unfinished() || i.document) {
						want.owner = 0
					}
					want.by, got.by = 0, 0
					if got != want {
						t.Errorf("%d is\n\t%+v, want\n\t%+v", id, got, want)
					}
				case there && !i.asks && got.title+got.text != "":
					t.Errorf("%d still says %q %q", id, got.title, got.text)
				}
			}
			p.sound(t, "it was emptied")
			if problems, err := p.DB().Check(t.Context()); err != nil || len(problems) > 0 {
				t.Errorf("the file has %v, %v", problems, err)
			}
		})
	}
}

// With a time zone that this version does not take no older version goes by a wrong day. What was taken back goes all the same.
func TestNight_noZone(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]string{"nobody can read it": "no json", "nobody knows it": `{"time_zone":"Mars/Base"}`} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			c.edit("ann", store.Edit{Item: c.document("ann", atX, "text").ID, Text: new("another text")})
			c.forward(40 * day)
			c.drop("ann", c.post("ann", atX, "taken back").Item.ID)
			c.put("insert into settings_sections(name, body, at, who, tag, was, mark) values('general', ?, 1, 'user', 'x', '', '')", stored)
			c.forward(day)
			if did, err := c.Night(t.Context()); err != nil || !did {
				t.Errorf("Night() = %t, %v, want the file written anew", did, err)
			}
			if n := get[int](c.home, "select count(*) from versions"); n != 1 {
				t.Errorf("there are %d older versions, want 1", n)
			}
			c.put("delete from settings_sections")
			_, err := c.Night(t.Context())
			ok(t, err)
			if n := get[int](c.home, "select count(*) from versions"); n != 0 {
				t.Errorf("once the zone is known there are %d older versions, want none", n)
			}
		})
	}
}

// A command makes no store.
func TestOpen_old(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := store.Open(t.Context(), store.Config{Dir: dir, Version: "test", Old: true}); !errors.Is(err, sqlitestore.ErrMissing) || !store.Lost(err) {
		t.Errorf("Open() = %v, want ErrMissing", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sqlite-live", "grelot.db")); err == nil {
		t.Error("it has made one")
	}
}

// A disk that does not give the file back has lost the store, as one that gives back something else.
func TestOpen_unreadableDisk(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.agent("ann", "/workspace/x")
	h.stop()
	file := filepath.Join(h.dir, "sqlite-live", "grelot.db")
	ok(t, errors.Join(os.Remove(file), os.Symlink("/proc/self/mem", file))) // its start cannot be read: EIO
	if _, err := store.Open(t.Context(), store.Config{Dir: h.dir, Version: "test"}); !store.Lost(err) {
		t.Errorf("Open() = %v, want what is lost", err)
	}
}

// Nobody knows how many numbers a lost store has given out since its backup: the older that is, the further on they go.
func TestBackup_numbersAfterALoss(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.agent("ann", "/workspace/x")
	name, file := h.backup(backup.ByHand)
	h.stop()
	h.clock.forward(3 * day)
	ok(t, errors.Join(os.RemoveAll(h.dir), os.MkdirAll(filepath.Join(h.dir, "backups"), 0o700), os.WriteFile(filepath.Join(h.dir, "backups", name), file, 0o600)))
	h.restore(name)
	h.agent("eve")
	p, err := h.Post(t.Context(), store.New{By: rule.Who{Agent: 2}, Where: atX, Title: "t"})
	if err != nil || p.Item.ID <= 40_000 {
		t.Errorf("three days after a backup without an item the first number is %d, %v, want one behind 40000", p.Item.ID, err)
	}
}
