package product

import (
	"bytes"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/store"
)

// paged is w's page of rows, sorted by pos, read in r at now: its
// positions carry the file's FileID and the identity and generation w.As
// reads as, and a position that does not carry this file and w.As, live
// now with that generation, is store.ErrCursorMismatch.
func paged[T any](f *File, r *bolttable.ReadTx, w store.Window, now time.Time, rows []T, pos func(*T) []byte) (store.Page[T], error) {
	as, err := readAsOf(r, w, now)
	if err != nil {
		return store.Page[T]{}, err
	}
	if w.After != nil {
		if w.After, err = f.openPosition(w.After, as); err != nil {
			return store.Page[T]{}, err
		}
	}
	p := windowOf(rows, w, pos)
	if p.Next != nil {
		p.Next = f.position(p.Next, as)
	}
	if p.Prev != nil {
		p.Prev = f.position(p.Prev, as)
	}
	return p, nil
}

// readAs is the identity a page is read as and its generation; live is
// false for an identity no live row holds, whose positions never open.
// A key acting for no identity reads as 0, its cursor bound by httpwire
// to its credential alone.
type readAs struct {
	id         int64
	generation int64
	live       bool
}

func readAsOf(r *bolttable.ReadTx, w store.Window, now time.Time) (readAs, error) {
	as := readAs{id: int64(w.As)}
	if as.id == 0 {
		as.live = true
		return as, nil
	}
	row, found, err := identityAt(r, as.id)
	if err != nil || !found || !row.live(now) {
		return as, err
	}
	as.generation, as.live = row.Generation, true
	return as, nil
}

func (f *File) position(inner []byte, as readAs) []byte {
	b := ordkey.AppendString(nil, f.id)
	b = ordkey.AppendInt64(ordkey.AppendInt64(b, as.id), as.generation)
	return ordkey.AppendBytes(b, inner)
}

// openPosition is the list position pos carries for as, refused unless
// pos was answered by this file for as at its generation.
func (f *File) openPosition(pos []byte, as readAs) ([]byte, error) {
	rd := ordkey.NewReader(pos)
	file, err := rd.ReadString()
	if err != nil || file != f.id || !as.live {
		return nil, store.ErrCursorMismatch
	}
	id, err := rd.ReadInt64()
	if err != nil || id != as.id {
		return nil, store.ErrCursorMismatch
	}
	gen, err := rd.ReadInt64()
	if err != nil || gen != as.generation {
		return nil, store.ErrCursorMismatch
	}
	inner, err := rd.ReadBytes()
	if err != nil || rd.Done() != nil {
		return nil, store.ErrCursorMismatch
	}
	return inner, nil
}

// windowOf is w's page of rows, sorted by pos, each row's position: the
// rows after w.After, or before it when w.Back, up to w.Limit. A position
// no row holds any more still splits the list where it stood.
func windowOf[T any](rows []T, w store.Window, pos func(*T) []byte) store.Page[T] {
	lo, hi := 0, len(rows)
	if w.After != nil {
		at, found := slices.BinarySearchFunc(rows, w.After, func(r T, after []byte) int { return bytes.Compare(pos(&r), after) })
		switch {
		case w.Back:
			hi = at
		case found:
			lo = at + 1
		default:
			lo = at
		}
	}
	if w.Back {
		lo = max(lo, hi-w.Limit)
	} else {
		hi = min(hi, lo+w.Limit)
	}
	p := store.Page[T]{Rows: rows[lo:hi], Offset: int64(lo), Total: int64(len(rows))}
	if hi < len(rows) && hi > lo {
		p.Next = pos(&rows[hi-1])
	}
	if lo > 0 && hi > lo {
		p.Prev = pos(&rows[lo])
	}
	return p
}
