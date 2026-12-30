//go:build linux

package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/store"
)

func TestTables(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	storetest.Rules(t, store.Tables())
	storetest.Schema(t, h.DB(), "testdata/schema.sql")
}

// Each reference has an index that begins with it, or deleting the row it names
// reads the whole table. Rows of agents and machines are never deleted.
func TestTables_references(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", ":memory:") // the store lets nobody ask for its pragmas
	ok(t, err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	_, err = db.ExecContext(t.Context(), store.Tables().Steps[0].SQL)
	ok(t, err)
	var missing string
	var looked int
	ok(t, db.QueryRowContext(t.Context(), `select count(*), coalesce(group_concat(t.name || '.' || f."from") filter (where not exists(
			select 1 from pragma_index_list(t.name) i, pragma_index_info(i.name) c where c.seqno = 0 and c.name = f."from")), '')
		from pragma_table_list t, pragma_foreign_key_list(t.name) f where t.schema = 'main' and f."table" = 'items'`).Scan(&looked, &missing))
	if missing != "" || looked < 8 {
		t.Errorf("of %d references to items these have no index: %q", looked, missing)
	}
}

func TestOpen_firstStart(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, dir string) error {
		t.Helper()
		s, err := store.Open(t.Context(), store.Config{Dir: dir, Version: "test"})
		if err == nil {
			err = s.Close(context.WithoutCancel(t.Context()))
		}
		return err
	}
	touch := func(t *testing.T, path ...string) {
		t.Helper()
		p := filepath.Join(path...)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a new folder gets a store, and the next start opens it", func(t *testing.T) {
		dir := t.TempDir()
		for range 2 {
			if err := open(t, dir); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "sqlite-live", "grelot.db")); err != nil {
			t.Error(err)
		}
	})
	t.Run("a first start that was cut short", func(t *testing.T) {
		dir := t.TempDir()
		touch(t, dir, "sqlite-live", "lock")
		if err := open(t, dir); err != nil {
			t.Error(err)
		}
	})
	t.Run("a backup is there, so the file is lost", func(t *testing.T) {
		dir := t.TempDir()
		touch(t, dir, "backups", "one.db")
		if err := open(t, dir); !errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("Open() = %v, want ErrMissing", err)
		}
	})
	t.Run("the key of the server is there, so there was a store", func(t *testing.T) {
		dir := t.TempDir()
		touch(t, store.Config{Dir: dir}.KeyFile())
		if err := open(t, dir); !errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("Open() = %v, want ErrMissing", err)
		}
	})
	t.Run("the log is there, so the file is lost", func(t *testing.T) {
		dir := t.TempDir()
		touch(t, dir, "sqlite-live", "grelot.db-wal")
		if err := open(t, dir); !errors.Is(err, sqlitestore.ErrMissing) {
			t.Errorf("Open() = %v, want ErrMissing", err)
		}
	})
	t.Run("two at once", func(t *testing.T) {
		h := newHome(t)
		if err := open(t, h.dir); !errors.Is(err, sqlitestore.ErrLocked) {
			t.Errorf("Open() = %v, want ErrLocked", err)
		}
	})
	t.Run("a damaged file", func(t *testing.T) {
		h := newHome(t)
		h.stop()
		if err := os.WriteFile(filepath.Join(h.dir, "sqlite-live", "grelot.db"), []byte("no database"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := open(t, h.dir); !errors.Is(err, sqlitestore.ErrDamaged) {
			t.Errorf("Open() = %v, want ErrDamaged", err)
		}
	})
}
