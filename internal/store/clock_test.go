//go:build linux

package store_test

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/store"
)

// deadlines are the columns that say when something is over, or from when on
// that is counted. facts say when something was. A new column with a time belongs
// into one of the two.
var (
	deadlines = []string{"items.ends_at", "items.said_at", "items.opened_at", "items.closes_at", "items.all_at", "items.enough_at", "items.free_at", "items.ready_at", "items.rests_at", "items.called_at", "agents.ends_at", "agents.turn_ends_at", "names.until_at", "versions.aside_at", "clock.thinned_at", "clock.wiped_at", "clock.wiped_last_at", "items.over_at", "clock.shortened_at"}
	facts     = []string{
		// A repeat comes within minutes, so what is over while the server is off is over.
		"storewire_answers.expires_at",
		"items.created_at", "items.begun_at", "items.changed_at", "items.saved_at", "versions.saved_at", "items.finished_at", "items.closed_at", "items.told_at", "items.user_at", "items.taken_back_at", "asked.answered_at",
		"needs.day_at", "needs.met_at", "needs.dropped_at", "moves.happened_at", "agents.created_at", "agents.described_at", "agents.reminded_at", "agents.work_asked_at",
		"agents.heard_at", "agents.asleep_at", "agents.missed_at", "agents.signalled_at", "agents.taken_at", "agents.ended_at", "news.printed_at", "news.came_at", "machines.created_at", "clock.ran_at",
		"settingsapi_confirmed.confirmed_at", "settingsapi_confirmed.seen_at", "settingsapi_shorter.saved_at",
		"needs_mutes.muted_at", "needs_mutes.until_at", "needs_mutes.gone_at", "needs_seen.seen_at",
	}
)

// timed are the columns with a time, in all tables.
func timed(h *home) []string {
	h.t.Helper()
	var all []string
	err := h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err },
			`select lower(sql) from sqlite_schema where type = 'table' and name not like 'sqlite%'`)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, text := range all {
		table, _, _ := strings.Cut(strings.TrimPrefix(text, "create table "), "(")
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz_", r) }) {
			if c := table + "." + word; strings.HasSuffix(word, "_at") && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

func TestBeat_everyDeadlineIsKnown(t *testing.T) {
	t.Parallel()
	got, want := timed(newHome(t)), slices.Concat(deadlines, facts)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("columns with a time:\n%q\nknown here:\n%q", got, want)
	}
}

// fill writes a message, finished work, a question and a gone name, with every
// deadline set, all from now.
func (h *home) fill() {
	h.t.Helper()
	at := h.now().UnixMilli()
	h.put(`insert into machines(id, name, created_at) values(1, 'one', ?)`, at)
	h.put(`insert into agents(id, name, description, machine, tool, session, heard_at, described_at, asleep_at, ends_at, turn_ends_at, created_at)
		values(2, 'bob', '', 1, 'claude', 's', ?1, ?1, ?1, ?1 + 2000, ?1 + 7, ?1)`, at)
	h.put(`insert into names(name, agent, until_at) values('bob', 2, null), ('rob', 2, ? + 1000)`, at)
	h.put(`update clock set thinned_at = ?1 + 12, wiped_at = ?1 + 14, wiped_last_at = ?1 + 15, shortened_at = ?1 + 17`, at)
	h.put(`insert into items(id, root, author, path, title, text, said_at, opened_at, ends_at, closes_at, all_at, enough_at, free_at, ready_at, called_at, rests_at, over_at, created_at)
		values(1, 1, 2, '/workspace/x', 't', '', ?1, ?1 + 1, ?1 + 3000, ?1 + 4000, ?1 + 10, ?1 + 11, ?1 + 5, ?1 + 8, ?1 + 6, ?1 + 9, ?1 + 16, ?1)`, at)
	h.put(`insert into versions(item, saved_at, saved_by, title_by, text_by, aside_at, revision, title, size, text) values(1, ?1, 2, 2, 2, ?1 + 13, 1, 't', 0, x'')`, at)
}

func (h *home) times() map[string]time.Duration {
	h.t.Helper()
	all := map[string]time.Duration{}
	start := newClock().now()
	for _, c := range deadlines {
		table, column, _ := strings.Cut(c, ".")
		at := when(h, "select max("+column+") from "+table)
		if at.IsZero() {
			h.t.Fatalf("%s holds nothing", c)
		}
		all[c] = at.Sub(start)
	}
	return all
}

// told holds the log to the moves of the deadlines: each is said once, with how far it was.
func (h *home) told(moves ...time.Duration) {
	h.t.Helper()
	var want []string
	for _, m := range moves {
		if m != 0 {
			want = append(want, fmt.Sprintf("seconds=%v", slog.Float64Value(m.Seconds())))
		}
	}
	var got []string
	for line := range strings.Lines(h.log.String()) {
		if _, far, moved := strings.Cut(strings.TrimSpace(line), "msg=clock.gap.moved "); moved {
			got = append(got, far)
		}
	}
	if !slices.Equal(got, want) {
		h.t.Errorf("the log says that the deadlines moved by %q, want %q", got, want)
	}
}

// "Time stands still while the server is off."
func TestBeat(t *testing.T) {
	t.Parallel()
	moved := func(before, after map[string]time.Duration, by time.Duration) bool {
		return maps.EqualFunc(before, after, func(b, a time.Duration) bool { return a-b == by })
	}
	for name, c := range map[string]struct{ off, moves time.Duration }{
		"a minute":                           {time.Minute, 0},
		"two minutes":                        {2 * time.Minute, 0},
		"more than two minutes":              {2*time.Minute + time.Second, 2*time.Minute + time.Second},
		"five days":                          {5 * day, 5 * day},
		"the clock was set back":             {-time.Hour, -time.Hour},
		"the clock was set back by a minute": {-time.Minute, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.fill()
			before := h.times()
			h.stop()
			h.clock.forward(c.off)
			h.open()
			if after := h.times(); !moved(before, after, c.moves) {
				t.Errorf("before: %v\nafter: %v\nwant each %v later", before, after, c.moves)
			}
			ok(t, h.Beat(t.Context()))
			if after := h.times(); !moved(before, after, c.moves) {
				t.Error("the next beat has moved them once more: the gap counts once")
			}
			h.told(c.moves)
		})
	}
	t.Run("a beat each minute moves nothing", func(t *testing.T) {
		h := newHome(t)
		h.fill()
		before := h.times()
		for range 30 {
			h.clock.forward(time.Minute)
			ok(t, h.Beat(t.Context()))
		}
		h.stop()
		h.open()
		if after := h.times(); !moved(before, after, 0) {
			t.Errorf("before: %v\nafter: %v", before, after)
		}
	})
	for name, c := range map[string]struct{ off, moves time.Duration }{
		"a machine that slept":       {3 * time.Hour, 3 * time.Hour},
		"one that was only slow":     {10 * time.Minute, 0},
		"a clock that was put back":  {-3 * time.Hour, -3 * time.Hour},
		"a clock that was corrected": {-10 * time.Minute, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.fill()
			before := h.times()
			h.clock.forward(c.off)
			ok(t, h.Beat(t.Context()))
			h.told(c.moves)
			if after := h.times(); !moved(before, after, c.moves) {
				t.Errorf("before: %v\nafter: %v\nwant each %v later", before, after, c.moves)
			}
		})
	}
	t.Run("a clock that was a year ahead for a while", func(t *testing.T) {
		h := newHome(t)
		h.fill()
		before := h.times()
		h.agent("eve")
		for _, jump := range []time.Duration{365 * day, -365 * day} {
			h.clock.forward(jump)
			ok(t, h.Beat(t.Context()))
			if jump > 0 {
				_, err := h.Caller(t.Context(), h.on("one", "eve"))
				ok(t, err)
			}
		}
		if after := h.times(); after["items.ends_at"] != before["items.ends_at"] || after["names.until_at"] != before["names.until_at"] {
			t.Errorf("before: %v\nafter: %v", before, after)
		}
		h.put("update clock set shortened_at = 0") // no day is promised
		h.clock.forward(time.Hour)
		if a, err := h.Caller(t.Context(), h.on("one", "eve")); err != nil || !a.Ends.Equal(h.now().Add(day)) || !a.Heard.Equal(h.now()) {
			t.Errorf("eve was heard at %v, and its name ends %v, %v, want a day from %v", a.Heard, a.Ends, err, h.now())
		}
	})
}

// "or on a restored backup": also when the backup is only minutes old.
func TestBeat_restoredBackup(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ later, moves time.Duration }{
		"a minute later":            {time.Minute, time.Minute},
		"a clock that was set back": {-time.Minute, -time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.fill()
			before := h.times()
			backup := filepath.Join(t.TempDir(), "backup.db")
			ok(t, h.DB().Backup(t.Context(), backup))
			h.clock.forward(c.later)
			h.stop()
			ok(t, store.Restore(t.Context(), store.Config{Dir: h.dir, Version: "test"}, backup))
			h.open()
			once := h.times()
			for column, was := range before {
				if got := once[column]; got != was+c.moves {
					t.Errorf("%s moved by %v, want %v", column, got-was, c.moves)
				}
			}
			ok(t, h.Beat(t.Context()))
			if !maps.Equal(h.times(), once) {
				t.Error("the next beat has moved them once more")
			}
		})
	}
}

// Whatever looks for what is over before the beat has seen the jump finds nothing.
func TestBeat_comesFirst(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	long := c.post("ann", atX, "").Item.ID
	soon, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 5 * time.Minute})
	ok(t, err)
	nothing := func(when string) {
		t.Helper()
		if gone, err := c.EndNames(t.Context()); err != nil || len(gone) != 0 {
			t.Errorf("%s: EndNames() = %v, %v, want nobody", when, gone, err)
		}
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("%s: %v ended", when, gone)
		}
	}
	c.clock.forward(30 * day)
	nothing("the clock jumped")
	ok(t, c.Beat(t.Context()))
	c.told(30 * day)
	nothing("the beat has moved the deadlines")
	c.clock.forward(10 * time.Minute) // as late as a beat of a running server can be
	if gone := c.sweep(); !slices.Equal(gone, []int64{soon.Item.ID}) {
		t.Errorf("%v ended, want %d", gone, soon.Item.ID)
	}
	c.lasts(long, 3*day-10*time.Minute)
}

// A clock goes a month ahead and is put right again. What is written before the next beat has the time of the new clock, and
// goes with the old one neither forward nor back.
func TestBeat_comesFirstInEachSave(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	all := map[int64]string{c.post("ann", atX, "").Item.ID: "before"}
	for _, jump := range []time.Duration{30 * day, -30 * day} {
		clock := map[bool]string{true: "a month ahead", false: "put right"}[jump > 0]
		c.clock.forward(jump)
		all[c.post("ann", atX, "").Item.ID] = clock
		name := c.agent("new-" + strings.Fields(clock)[0])
		q := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: day}).ID
		ok(t, c.Beat(t.Context()))
		if gone, err := c.EndNames(t.Context()); err != nil || len(gone) != 0 {
			t.Errorf("%s: EndNames() = %v, %v, want nobody", clock, gone, err)
		}
		ok(t, c.Due(t.Context()))
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("%s: %v ended", clock, gone)
		}
		for id, was := range all {
			if end := c.ends(id); !end.Equal(c.now().Add(3 * day)) {
				t.Errorf("%s: what was written %s ends in %v", clock, was, end.Sub(c.now()))
			}
		}
		if end := time.UnixMilli(get[int64](c.home, "select ends_at from agents where id = ?", name)); !end.Equal(c.now().Add(day)) {
			t.Errorf("%s: a new name ends in %v", clock, end.Sub(c.now()))
		}
		if end := c.show("ann", q).Item.Question.Closes; !end.Equal(c.now().Add(day)) {
			t.Errorf("%s: a new question closes in %v", clock, end.Sub(c.now()))
		}
	}
}

// It can also jump between the look for what is over and the end of one thing.
func TestBeat_comesFirstForEach(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.task("ann", atX)
	c.done("ann", root)
	q := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: day}).ID
	c.clock.forward(30 * day)
	if over, err := c.EndRoot(t.Context(), root); err != nil || over {
		t.Errorf("EndRoot() = %t, %v, want no end", over, err)
	}
	if g, err := c.EndName(t.Context(), c.id["ann"]); err != nil || g.Agent != 0 {
		t.Errorf("EndName() = %+v, %v, want nobody", g, err)
	}
	c.reply("eve", q, "so")
	if i := c.show("ann", q).Item.Question; !i.Closed.IsZero() || i.Asked[0].At.IsZero() {
		t.Errorf("the server stood still, and the question is %+v", i)
	}
}
