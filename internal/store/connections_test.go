//go:build linux

package store_test

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/grelot/internal/store"
)

// theKey is one that nobody has, and theAddress where it goes.
const (
	theKey     = "sentinel-key-of-a-tool"
	theAddress = "http://sentinel-tool:9847"
)

func connecting(name string, machine int64, seal *sealed.Sealer) *store.Connecting {
	return &store.Connecting{
		Name: name, Template: "marotte", Tool: "kiro-cli", Machine: machine, Server: "sentinel-tool:9847", Active: true, Shown: map[string]string{"source": "x"},
		Secrets: map[string]masked.Secret{"address": masked.NewSecret(theAddress), "key": masked.NewSecret(theKey)}, Seal: seal,
	}
}

// "The key is sealed, never shown again, in no export and in no backup. After a restore the entry stands there without its key, and says so."
func TestConnection(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	seal, one, two := sealed.NewEphemeral(), c.machine("one"), c.machine("two")
	made, err := c.Connect(t.Context(), 0, 0, connecting("marotte", one, seal))
	ok(t, err)
	if made.Again() || made.Machine != "one" || made.Shown["source"] != "x" || !slices.Equal(made.Secrets, []string{"address", "key"}) || !made.Active {
		t.Errorf("it is saved as %+v", made)
	}
	opened := func(c *store.Connection) map[string]string {
		t.Helper()
		all, err := c.Open(seal)
		ok(t, err)
		plain := map[string]string{}
		for name, v := range all {
			plain[name] = v.Reveal()
		}
		return plain
	}
	if got := opened(&made); !maps.Equal(got, map[string]string{"address": theAddress, "key": theKey}) {
		t.Errorf("it opens as %v", got)
	}
	if _, err := made.Open(sealed.NewEphemeral()); !errors.Is(err, settings.ErrDoesNotOpen) {
		t.Errorf("with another key it opens: %v", err)
	}

	for field, n := range map[string]*store.Connecting{"name": connecting("marotte", two, seal), "key": connecting("another", one, seal)} {
		_, err := c.Connect(t.Context(), 0, 0, n)
		says(t, err, store.Invalid, store.Facts{Field: field, Problem: errcode.FieldDuplicate})
	}
	ok(t, c.RefuseKey(t.Context(), made.ID, "a mark", c.now(), 401))
	off, err := c.Connection(t.Context(), made.ID)
	ok(t, err)
	if off.Off.IsZero() || off.Status != 401 || off.RefusedKey() != "a mark" {
		t.Errorf("its key is refused, and it is %+v", off)
	}
	next := connecting("marotte", two, seal)
	next.Secrets["key"] = masked.NewSecret("sentinel-key-of-tomorrow")
	_, err = c.Connect(t.Context(), made.ID, made.Revision+1, next)
	refused(t, err, store.Newer)
	moved, err := c.Connect(t.Context(), made.ID, made.Revision, next)
	ok(t, err)
	if !moved.Off.IsZero() || moved.Machine != "two" || opened(&moved)["key"] != "sentinel-key-of-tomorrow" {
		t.Errorf("saved anew it is %+v", moved)
	}

	name, file := c.backup(backup.ByHand)
	for _, secret := range []string{theKey, theAddress, "sentinel-key-of-tomorrow"} {
		if bytes.Contains(file, []byte(secret)) {
			t.Errorf("the backup has %q", secret)
		}
	}
	c.stop()
	live, err := os.ReadFile(c.dir + "/sqlite-live/grelot.db")
	ok(t, err)
	if bytes.Contains(live, []byte(theKey)) {
		t.Error("the key lies open in the store")
	}
	c.restore(name)
	all, err := c.Connections(t.Context())
	ok(t, err)
	if len(all) != 1 || !all[0].Again() || all[0].Server != "sentinel-tool:9847" || len(opened(&all[0])) != 0 {
		t.Errorf("after a restore there are %+v", all)
	}
	ok(t, c.Disconnect(t.Context(), moved.ID))
	refused(t, c.Disconnect(t.Context(), moved.ID), store.NoConnection)
}

// A connection serves the agents that are there in its tool on its machine.
func TestServed(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	n := connecting("marotte", c.machine("one"), sealed.NewEphemeral())
	n.Tool = "claude"
	made, err := c.Connect(t.Context(), 0, 0, n)
	ok(t, err)
	served, err := c.Served(t.Context(), made.Tool, made.MachineID)
	ok(t, err)
	got := map[store.Session]int64{}
	for _, a := range served {
		got[a.On] = a.Agent
		if c.who(a.Name).ID != a.Agent {
			t.Errorf("%+v has another name", a)
		}
	}
	want := map[store.Session]int64{}
	for name, id := range c.id {
		if name != "user" && c.who(name).Machine == "one" {
			want[c.on("one", name)] = id
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("it serves %v, want %v", got, want)
	}
	for on := range got {
		if !made.Serves(on) {
			t.Errorf("it does not say that it serves %v", on)
		}
	}
	if made.Serves(c.on("two", "far")) || made.Serves(store.Session{Tool: "codex", Machine: c.machine("one")}) {
		t.Error("it serves another machine, or another tool")
	}
}
