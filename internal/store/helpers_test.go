//go:build linux

package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/store"
)

// The day begins by the clock of the machine where nobody has set another, and that is this one in the tests.
func init() { time.Local = time.UTC }

const day = 24 * time.Hour

// clock is the time of a test.
type clock struct {
	at time.Time
	mu sync.Mutex
}

func newClock() *clock { return &clock{at: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) forward(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
	return c.at
}

// home is a store in a folder of the test, with a clock the test sets.
type home struct {
	*store.Store
	*clock
	t   testing.TB
	log *bytes.Buffer
	dir string
}

// forward lets time pass while the server runs, which beats all the while.
func (h *home) forward(d time.Duration) time.Time {
	h.t.Helper()
	at := h.clock.forward(d)
	if h.Store != nil {
		h.put("update clock set ran_at = ?", at.UnixMilli())
	}
	return at
}

// empty is the file of a new store. It is made once: to make the tables takes longer than most tests.
var empty = sync.OnceValues(func() ([]byte, error) { return made(func(*home) {}) })

// made is the file of a store that something was done with.
func made(do func(*home)) ([]byte, error) {
	dir, err := os.MkdirTemp("", "store")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	h := &home{clock: newClock(), log: &bytes.Buffer{}, dir: dir}
	h.Store, err = store.Open(context.Background(), store.Config{Dir: dir, Version: "test", Now: h.now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return nil, err
	}
	do(h)
	if err := h.Close(context.Background()); err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(dir, "sqlite-live", "grelot.db"))
}

func newHome(t testing.TB) *home { t.Helper(); return homeFrom(t, empty) }

// homeFrom is a store that begins with a file made before.
func homeFrom(t testing.TB, file func() ([]byte, error)) *home {
	t.Helper()
	h := &home{clock: newClock(), t: t, log: &bytes.Buffer{}, dir: filepath.Join(t.TempDir(), "data")}
	data, err := file()
	if err == nil {
		err = os.MkdirAll(filepath.Join(h.dir, "sqlite-live"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(h.dir, "sqlite-live", "grelot.db"), data, 0o600)
	}
	ok(t, err)
	h.open()
	t.Cleanup(h.stop)
	return h
}

func (h *home) open() {
	h.t.Helper()
	s, err := store.Open(h.t.Context(), store.Config{Dir: h.dir, Version: "test", Now: h.now, Logger: slog.New(slog.NewTextHandler(h.log, nil))})
	if err != nil {
		h.t.Fatalf("open the store: %v", err)
	}
	s.SpareBy(h.now)
	h.Store = s
}

func (h *home) stop() {
	if h.Store == nil {
		return
	}
	if err := h.Close(context.WithoutCancel(h.t.Context())); err != nil {
		h.t.Errorf("close the store: %v", err)
	}
	h.Store = nil
}

// put runs a statement of the test's own.
func (h *home) put(query string, args ...any) {
	h.t.Helper()
	err := h.DB().Save(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	})
	if err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
}

// get reads one value.
func get[T any](h *home, query string, args ...any) T {
	h.t.Helper()
	var v T
	err := h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return tx.QueryRowContext(ctx, query, args...).Scan(&v)
	})
	if err != nil {
		h.t.Fatalf("%s: %v", query, err)
	}
	return v
}

// when reads a time, zero for none.
func when(h *home, query string, args ...any) time.Time {
	h.t.Helper()
	v := get[sql.Null[int64]](h, query, args...)
	if !v.Valid {
		return time.Time{}
	}
	return time.UnixMilli(v.V).UTC()
}
