package product

import (
	"errors"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// lists is every list the store pages, each answering its page's next
// position.
var lists = []struct {
	name string
	list func(t *testing.T, tf *testFile, holder ids.Identity, w store.Window) ([]byte, error)
}{
	{"history", func(t *testing.T, tf *testFile, _ ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Messages().History(t.Context(), &store.HistoryQuery{Reader: w.As, Window: w})
		return p.Page.Next, err
	}},
	{"conversations", func(t *testing.T, tf *testFile, _ ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Messages().Conversations(t.Context(), w.As, w)
		return p.Next, err
	}},
	{"inbox", func(t *testing.T, tf *testFile, _ ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Messages().Inbox(t.Context(), w.As, w)
		return p.Page.Next, err
	}},
	{"identities", func(t *testing.T, tf *testFile, _ ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Agents().Identities(t.Context(), w)
		return p.Next, err
	}},
	{"reservations", func(t *testing.T, tf *testFile, holder ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Reservations().Reservations(t.Context(), holder, w)
		return p.Next, err
	}},
	{"reservations on a path", func(t *testing.T, tf *testFile, _ ids.Identity, w store.Window) ([]byte, error) {
		p, err := tf.Reservations().OnPath(t.Context(), "/workspace/r", w)
		return p.Held.Next, err
	}},
}

// cursorFile is a file where xx, on key k1 and session s1, reads two or
// more rows of every list.
func cursorFile(t *testing.T) (*testFile, ids.Identity) {
	t.Helper()
	tf := newFile(t, nil)
	x := register(t, tf, "k1", "s1", "xx")
	z := agent(t, tf, "zz", "/workspace/z")
	post(t, tf, root(z.ID, at("/workspace/p"), rule.WakeNames, "xx"))
	post(t, tf, root(z.ID, at("/workspace/q"), rule.WakeNames, "xx"))
	post(t, tf, root(x.ID, at("/workspace/p"), rule.WakeNone))
	mustReserve(t, tf, x.ID, "/workspace/r/a")
	mustReserve(t, tf, x.ID, "/workspace/r/b")
	return tf, x.ID
}

func TestACursorOpensOnlyForItsReader(t *testing.T) {
	for _, l := range lists {
		t.Run(l.name, func(t *testing.T) {
			next := func(t *testing.T, tf *testFile, x ids.Identity) []byte {
				t.Helper()
				pos, err := l.list(t, tf, x, store.Window{As: x, Limit: 1})
				if err != nil || pos == nil {
					t.Fatalf("the first page answered next %x, %v; want a next", pos, err)
				}
				return pos
			}
			read := func(t *testing.T, tf *testFile, x, as ids.Identity, pos []byte) error {
				t.Helper()
				_, err := l.list(t, tf, x, store.Window{After: pos, As: as, Limit: 1})
				return err
			}
			t.Run("the same identity", func(t *testing.T) {
				tf, x := cursorFile(t)
				if err := read(t, tf, x, x, next(t, tf, x)); err != nil {
					t.Errorf("its own cursor answered %v", err)
				}
			})
			t.Run("another session on the same key", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				y := register(t, tf, "k1", "s2", "yy")
				if err := read(t, tf, x, y.ID, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("another session's read answered %v, want ErrCursorMismatch", err)
				}
			})
			t.Run("another key", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				w := register(t, tf, "k2", "s9", "ww")
				if err := read(t, tf, x, w.ID, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("another key's read answered %v, want ErrCursorMismatch", err)
				}
			})
			t.Run("a retire and a register on the same session", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				releaseAll(t, tf, x)
				if err := tf.Agents().Retire(t.Context(), x); err != nil {
					t.Fatal(err)
				}
				again := register(t, tf, "k1", "s1", "xx2")
				if err := read(t, tf, x, again.ID, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("the new identity's read answered %v, want ErrCursorMismatch", err)
				}
				if err := read(t, tf, x, x, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("the retired identity's read answered %v, want ErrCursorMismatch", err)
				}
			})
			t.Run("the identity moved after the guard step", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				if moved := takeOver(t, tf, "k1", "s2", "xx"); moved.ID != x {
					t.Fatalf("the take-over answered %d, want %d", moved.ID, x)
				}
				if err := read(t, tf, x, x, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("a read as the moved identity answered %v, want ErrCursorMismatch", err)
				}
			})
			t.Run("a dormant identity", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				tf.clock.advance(2 * time.Hour)
				if err := read(t, tf, x, x, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("a read as the dormant identity answered %v, want ErrCursorMismatch", err)
				}
			})
			t.Run("the same identity revived", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				tf.clock.advance(2 * time.Hour)
				if _, err := tf.Agents().Revive(t.Context(), &store.Revival{KeyID: "k1", Session: "s1"}); err != nil {
					t.Fatal(err)
				}
				if err := read(t, tf, x, x, pos); err != nil {
					t.Errorf("the revived identity's cursor answered %v", err)
				}
			})
			t.Run("another file", func(t *testing.T) {
				tf, x := cursorFile(t)
				pos := next(t, tf, x)
				other, y := cursorFile(t)
				if y != x {
					t.Fatalf("the files' identities differ: %d and %d", x, y)
				}
				if err := read(t, other, x, x, pos); !errors.Is(err, store.ErrCursorMismatch) {
					t.Errorf("another file's read answered %v, want ErrCursorMismatch", err)
				}
			})
		})
	}
}

// releaseAll releases every reservation who holds.
func releaseAll(t *testing.T, tf *testFile, who ids.Identity) {
	t.Helper()
	p, err := tf.Reservations().Reservations(t.Context(), who, store.Window{As: who, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Rows {
		if err := tf.Reservations().Release(t.Context(), r.ID, who); err != nil {
			t.Fatal(err)
		}
	}
}

// takeOver moves name's live identity bound to key to session.
func takeOver(t *testing.T, tf *testFile, key, session string, name ids.Name) store.Identity {
	t.Helper()
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Name: name, KeyID: key, Session: session, TakeOver: true, Where: &testWhere})
	if err != nil {
		t.Fatalf("take over %s: %v", name, err)
	}
	return got.Identity
}
