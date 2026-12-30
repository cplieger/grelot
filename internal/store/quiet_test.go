//go:build linux

package store_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// What says nothing new writes nothing: a hook at each turn, a watcher at each wait and an agent at each call would else keep the
// disk busy for all.
func TestAgents_writtenOnlyWhenSomethingChanged(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.put("create table writes(n integer)")
	c.put("create trigger writes_agents after update on agents begin insert into writes values(1); end")
	on := c.session("eve")
	ctx := t.Context()
	calls := func() error { _, err := c.Caller(ctx, on); return err }
	for _, b := range []struct {
		name string
		do   func() error
		pass time.Duration
		want int
	}{
		{"a call a minute after the last one", calls, time.Minute, 1},
		{"calls within a minute", calls, 59 * time.Second, 0},
		{"no turn runs, once more", func() error { return c.Turn(ctx, on, false) }, 0, 0},
		{"a turn begins", func() error { return c.Turn(ctx, on, true) }, 0, 1},
		{"and ends", func() error { return c.Turn(ctx, on, false) }, 0, 1},
		{"its watcher waits", func() error { return c.watched(on) }, 0, 1},
		{"and waits again", func() error { return c.watched(on) }, 55 * time.Second, 0},
		{"a session begins that has nothing to end", func() error { return c.Begin(ctx, on) }, 0, 0},
	} {
		c.put("delete from writes")
		c.forward(b.pass)
		ok(t, b.do())
		if n := get[int](c.home, "select count(*) from writes"); n != b.want {
			t.Errorf("%s: %d writes, want %d", b.name, n, b.want)
		}
	}
}

// A read does not wait for a save that takes long.
func TestStore_readsBesideASave(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	saves, goOn, saved := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		saved <- c.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "update agents set description = 'changed' where id > 1")
			close(saves)
			<-goOn
			return err
		})
	}()
	<-saves
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	all, err := c.Who(ctx, rule.User, store.Filter{Name: "eve"})
	close(goOn)
	if err != nil || len(all) != 1 || all[0].Description != "works" {
		t.Errorf("Who() = %+v, %v, want eve as she was before the save", all, err)
	}
	ok(t, <-saved)
}

func TestStore_closed(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	s := c.Store
	c.stop()
	if _, err := s.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t"}); err == nil {
		t.Error("a store that is closed takes a post")
	}
	if _, err := s.Who(t.Context(), rule.User, store.Filter{}); err == nil {
		t.Error("a store that is closed says who is there")
	}
}

// A folder that is none is refused, and what lies there stays.
func TestOpen_noFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	ok(t, os.WriteFile(file, []byte("mine"), 0o600))
	for name, at := range map[string]string{"a file": file, "below a file": filepath.Join(file, "data")} {
		if s, err := store.Open(t.Context(), store.Config{Dir: at, Version: "test"}); err == nil {
			_ = s.Close(t.Context())
			t.Errorf("%s is taken for a folder", name)
		}
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "mine" {
		t.Errorf("the file holds %q, %v", b, err)
	}
}

// What an agent follows has no limit, and a path stays followed when all that lay there has ended.
func TestFollow_stays(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
	for i := range 300 {
		ok(t, c.Follow(t.Context(), c.id["follows"], store.Spot{Path: fmt.Sprintf("/workspace/many/%d", i)}))
	}
	c.lasts(id, 3*day)
	if n := len(c.who("follows").Follows); n != 301 {
		t.Errorf("follows %d paths, want 301", n)
	}
	if p := c.post("ann", atX, ""); !slices.ContainsFunc(p.Woken, func(t store.Told) bool { return t.Name == "follows" }) {
		t.Errorf("nothing lay there for a while, and now it wakes %+v", p.Woken)
	}
}

// What comes at a followed item while a name has ended waits for it, as it does at a path.
func TestFollow_anItemWhileAway(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
	ok(t, c.Follow(t.Context(), c.id["far"], store.Spot{Item: id}))
	c.end()
	said := c.reply("user", id, "said while it was away").Item.ID
	c.forward(day)
	_, err := c.Register(t.Context(), c.session("far"), store.Details{Name: "far"})
	ok(t, err)
	if in := c.inbox("far", plenty); !slices.ContainsFunc(in.Entries, func(n store.Entry) bool { return n.Item.ID == said }) {
		t.Errorf("it comes back to %+v, want %d", in.Entries, said)
	}
}

// Whoever is long gone still stands beside what it wrote.
func TestItem_authorIsGone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.document("eve", atX, "a plan").ID
	c.end()
	c.forward(30 * day)
	if i := c.show("user", id).Item; i.Author != "eve" || i.Owner != "" {
		t.Errorf("it is by %q and belongs to %q, want eve and nobody", i.Author, i.Owner)
	}
}

// A session whose own name has ended can come back as another agent of its machine. Its own name goes on waiting.
func TestRegister_anotherOldName(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.end()
	a, err := c.Register(t.Context(), c.session("eve"), store.Details{Name: "joe"})
	if err != nil || a.ID != c.id["joe"] {
		t.Fatalf("Register() = %+v, %v, want joe", a, err)
	}
	b, err := c.Register(t.Context(), c.on("one", "another"), store.Details{Name: "eve"})
	if err != nil || b.ID != c.id["eve"] {
		t.Errorf("Register() = %+v, %v, want eve", b, err)
	}
}
