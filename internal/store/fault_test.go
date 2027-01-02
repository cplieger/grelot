//go:build linux

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// dump is every row of every table.
func (h *home) dump() string {
	h.t.Helper()
	var out strings.Builder
	err := h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		tables, err := sqlitestore.All(ctx, tx, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err },
			"select name from sqlite_schema where type = 'table' and name not like 'sqlite%' order by name")
		for _, table := range tables {
			err = errors.Join(err, sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
				names, err := r.Columns()
				row := make([]any, len(names))
				for i := range row {
					row[i] = new(any)
				}
				err = errors.Join(err, r.Scan(row...))
				out.WriteString(table)
				for _, v := range row {
					fmt.Fprintf(&out, " %v", *v.(*any))
				}
				out.WriteByte('\n')
				return err
			}, "select * from "+table))
		}
		return err
	})
	ok(h.t, err)
	return out.String()
}

// Every call that saves gives the library's error as it is, and then nothing of it
// is stored.
func TestRefusedSaves(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "").Item.ID
	c.post("ann", atX, "nobody has to read this before it ends")
	c.forward(1)
	c.put("update agents set described_at = 1 where id = ?", c.id["works"])
	text, given := "new", c.give("eve", plenty).Given
	calls := map[string]func(context.Context) error{
		"Beat":    c.Beat,
		"Machine": func(ctx context.Context) error { _, err := c.Machine(ctx, "a new key", "new", keys()); return err },
		"Register": func(ctx context.Context) error {
			_, err := c.Register(ctx, store.Session{Machine: 1, Tool: "claude", ID: "new"}, store.Details{Name: "new", Description: "new"})
			return err
		},
		"Set": func(ctx context.Context) error {
			_, err := c.Set(ctx, c.id["ann"], store.Details{Name: "new"})
			return err
		},
		"Reachable":   func(ctx context.Context) error { _, err := c.Reachable(ctx, c.session("ann")); return err },
		"Unreachable": func(ctx context.Context) error { return c.Unreachable(ctx, c.session("ann"), false) },
		"NoReaction": func(ctx context.Context) error {
			return c.noReaction(ctx, c.session("eve"), store.Wake{Mark: given.Mark, Number: 1})
		},
		"Begin":  func(ctx context.Context) error { return c.Begin(ctx, c.session("eve")) },
		"Rearm":  func(ctx context.Context) error { return c.Rearm(ctx, c.session("eve"), c.now()) },
		"Follow": func(ctx context.Context) error { return c.Follow(ctx, c.id["ann"], store.Spot{Path: "/new"}) },
		"Unfollow": func(ctx context.Context) error {
			return c.Unfollow(ctx, c.id["follows"], store.Spot{Path: "/workspace/x"})
		},
		"Post": func(ctx context.Context) error {
			_, err := c.Post(ctx, store.New{By: c.by("ann"), Where: atX, Title: "t"})
			return err
		},
		"Reply": func(ctx context.Context) error {
			_, err := c.Reply(ctx, store.Reply{By: c.by("eve"), To: id, Text: "t"})
			return err
		},
		"Change": func(ctx context.Context) error {
			_, err := c.Change(ctx, store.Edit{By: c.by("ann"), Item: id, Text: &text})
			return err
		},
		"Empty":   func(ctx context.Context) error { _, err := c.Empty(ctx); return err },
		"Drop":    func(ctx context.Context) error { _, err := c.Drop(ctx, c.by("ann"), id, ""); return err },
		"Printed": func(ctx context.Context) error { return c.Printed(ctx, c.session("eve"), given) },
		"Wake":    func(ctx context.Context) error { _, err := c.Wake(ctx, c.session("follows"), false); return err },
	}
	before := c.dump()
	undo := storetest.RefuseSaves(t, c.DB(), sqlitestore.ErrFull)
	for name, call := range calls {
		if err := call(t.Context()); !errors.Is(err, sqlitestore.ErrFull) {
			t.Errorf("%s = %v, want ErrFull", name, err)
		}
		if after := c.dump(); after != before {
			t.Errorf("%s has stored something:\n%s\nbefore:\n%s", name, after, before)
		}
	}
	undo()
	if after := c.dump(); after != before {
		t.Error("something was stored although every save failed")
	}
	c.forward(400 * day)
	before = c.dump()
	undo = storetest.RefuseSaves(t, c.DB(), sqlitestore.ErrFull)
	for name, call := range map[string]func(context.Context) (int, error){
		"Sweep":    func(ctx context.Context) (int, error) { gone, err := c.Sweep(ctx); return len(gone), err },
		"EndNames": func(ctx context.Context) (int, error) { gone, err := c.EndNames(ctx); return len(gone), err },
	} {
		if n, err := call(t.Context()); n != 0 || !errors.Is(err, sqlitestore.ErrFull) {
			t.Errorf("%s = %d, %v, want none and the error", name, n, err)
		}
	}
	undo()
	if after := c.dump(); after != before {
		t.Error("something was stored although every save failed")
	}
}

// "Reading comes first": a store that is full or busy stops no read, and what the read
// would have left behind is only logged.
func TestRefusedSaves_read(t *testing.T) {
	t.Parallel()
	for name, full := range map[string]error{"full": sqlitestore.ErrFull, "busy": sqlitestore.ErrBusy} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			id := c.post("ann", toEve, "").Item.ID
			wake := c.woken("eve")
			ok(t, c.noReaction(t.Context(), c.session("eve"), wake))
			c.forward(day - time.Minute)
			before := c.dump()
			undo := storetest.RefuseSaves(t, c.DB(), full)
			defer undo()
			if a, err := c.Caller(t.Context(), store.Session{Machine: 1, Tool: "claude", ID: "eve"}); err != nil || a.ID != c.id["eve"] || a.Idle.IsZero() {
				t.Errorf("Caller() = %+v, %v", a, err)
			}
			if n, err := c.Machine(t.Context(), "key of one", "one", keys()); err != nil || n != 1 {
				t.Errorf("Machine() = %d, %v", n, err)
			}
			if in, err := c.Inbox(t.Context(), c.id["eve"], store.Most{Bytes: plenty}); err != nil || !slices.Equal(numbers(in), []int64{id}) || in.Given.Waking == 0 {
				t.Errorf("Inbox() = %+v, %v", in, err)
			}
			if _, err := c.Again(t.Context(), c.id["eve"]); err != nil {
				t.Errorf("Again() = %v", err)
			}
			if got, err := c.Show(t.Context(), c.by("eve"), id, store.Part{}); err != nil || got.Item.ID != id {
				t.Errorf("Show() = %+v, %v", got, err)
			}
			c.clock.forward(time.Minute)
			if st, err := c.Standing(t.Context(), c.id["eve"], true); err != nil || st.New.Waking != 1 || st.Old {
				t.Errorf("Standing() = %+v, %v", st, err)
			}
			if after := c.dump(); after != before {
				t.Errorf("something was stored:\n%s\nbefore:\n%s", after, before)
			}
			if n := strings.Count(c.log.String(), "store.trace.failed"); n != 5 {
				t.Errorf("the log says %d times that a trace was not saved, want 5:\n%s", n, c.log)
			}
			undo()
			if a, err := c.Caller(t.Context(), c.session("eve")); err != nil || !a.Idle.IsZero() && !a.Heard.Equal(c.now()) {
				t.Errorf("with room again Caller() = %+v, %v", a, err)
			}
		})
	}
}

func TestFailedReads(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
	broken := errors.New("the disk gives nothing back")
	calls := map[string]func(context.Context) error{
		"Who": func(ctx context.Context) error { _, err := c.Who(ctx, rule.User, store.Filter{}); return err },
		"List": func(ctx context.Context) error {
			_, err := c.List(ctx, c.id["ann"], store.Which{At: "/"}, store.Page{})
			return err
		},
		"Machine":  func(ctx context.Context) error { _, err := c.Machine(ctx, "key of one", "one", keys()); return err },
		"Caller":   func(ctx context.Context) error { _, err := c.Caller(ctx, c.session("ann")); return err },
		"Look":     func(ctx context.Context) error { _, err := c.Look(ctx, c.by("ann"), id, store.Part{}); return err },
		"Standing": func(ctx context.Context) error { _, err := c.Standing(ctx, c.id["ann"], true); return err },
		"Unread":   func(ctx context.Context) error { _, err := c.Unread(ctx, c.id["ann"]); return err },
		"Settled":  func(ctx context.Context) error { _, err := c.Settled(ctx, c.session("ann"), store.Wake{}); return err },
		"Sweep":    func(ctx context.Context) error { _, err := c.Sweep(ctx); return err },
		"EndNames": func(ctx context.Context) error { _, err := c.EndNames(ctx); return err },
	}
	storetest.FailReads(t, c.DB(), broken)
	for name, call := range calls {
		if err := call(t.Context()); !errors.Is(err, broken) {
			t.Errorf("%s = %v, want the error of the read", name, err)
		}
	}
}

// Nobody knows how the save of a post ended. The one who posted is told just that.
// After a start, "the command that shows what one has posted" says whether it is
// there: with all its news or not at all.
func TestPost_unknownEnd(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]bool{"it was stored": storetest.Stored, "it was lost": storetest.Lost} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			storetest.LoseTrack(t, c.DB(), stored)
			n := store.New{By: c.by("ann"), Where: toEve, Title: "once"}
			p, err := c.Post(t.Context(), n)
			if !errors.Is(err, sqlitestore.ErrUnknown) || p.Item.ID != 0 {
				t.Fatalf("Post() = %+v, %v, want ErrUnknown and nothing else", p, err)
			}
			select {
			case <-c.Stopped():
			default:
				t.Error("the store has not stopped")
			}
			if _, err := c.Unread(t.Context(), c.id["eve"]); !errors.Is(err, sqlitestore.ErrUnknown) {
				t.Errorf("a read afterwards = %v, want ErrUnknown", err)
			}
			c.stop()
			c.open()
			mine := func() int {
				l, err := c.List(t.Context(), c.id["ann"], store.Which{By: "ann"}, store.Page{})
				ok(t, err)
				return len(l.Items)
			}
			if (mine() == 1) != stored {
				t.Fatalf("ann has posted %d items, stored: %t", mine(), stored)
			}
			if n := c.unread("eve"); (n.Waking == 1) != stored {
				t.Errorf("eve has %+v unread, stored: %t", n, stored)
			}
			if !stored {
				_, err := c.Post(t.Context(), n)
				ok(t, err)
			}
			if in := c.inbox("eve", plenty); mine() != 1 || len(in.Entries) != 1 {
				t.Errorf("in the end %d items and %v in the inbox, want one", mine(), numbers(in))
			}
		})
	}
}
