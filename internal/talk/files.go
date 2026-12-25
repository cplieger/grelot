//go:build linux

package talk

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

// File is a held file or folder. Holding warns others, it stops nobody.
type File struct {
	Path  string
	By    string
	Mine  bool
	Why   string
	Since time.Time
	Until time.Time
}

const (
	maxHeld  = 7 * 24 * time.Hour
	maxHolds = 64
)

// Hold holds path for the speaker. It is refused when somebody else who is
// awake holds it, a folder above it or something in it.
func (t *Talk) Hold(ctx context.Context, s Speaker, path, why string, d time.Duration) (File, error) {
	var f File
	if err := checkPath(path); err != nil {
		return f, err
	}
	if err := line("the reason", why, maxAbout); err != nil {
		return f, err
	}
	if d < minLease || d > maxHeld {
		return f, refuse(Invalid, "a file is held between %s and %s", minLease, maxHeld)
	}
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, me uint64, a *agent) error {
		now := time.Now()
		others, err := heldOver(tx.Read(), me, now, []string{path})
		if err != nil {
			return err
		}
		if len(others) > 0 {
			o := others[0]
			return refuse(FileHeld, "@%s holds %s until %s: write to them, or wait. Their reason, another agent's words: %q", o.By, o.Path, o.Until.UTC().Format("2006-01-02 15:04 UTC"), o.Why)
		}
		if n, err := holds(tx.Read(), me); err != nil || n >= maxHolds {
			return cmpErr(err, refuse(Full, "you hold %d files already: free some first, or hold their folder", n))
		}
		// Never longer than the name is awake: asleep it would count again after
		// somebody else took the file.
		h := held{By: me, Why: why, Since: now, Until: now.Add(d)}
		if a.Until.Before(h.Until) {
			h.Until = a.Until
		}
		f = File{Path: path, By: a.Name, Mine: true, Why: why, Since: now, Until: h.Until}
		return files.Put(tx, path, &h)
	})
	return f, err
}

// holds counts what agent id holds.
func holds(r *bolttable.ReadTx, id uint64) (n int, err error) {
	err = byBy.Scan(r, bolttable.Range{Prefix: ordkey.AppendUint64(nil, id)}, func(bolttable.IndexHit[string]) (bool, error) {
		n++
		return true, nil
	})
	return n, err
}

// heldOver lists what others who are awake hold over any of paths, at it,
// above it or in it. No paths asks for everything, one's own too.
func heldOver(r *bolttable.ReadTx, me uint64, now time.Time, paths []string) ([]File, error) {
	var list []File
	v := reader{r, me, map[uint64]agent{}}
	err := files.Scan(r, bolttable.Range{}, func(p string, h *held) (bool, error) {
		if len(paths) > 0 && (h.By == me || !slices.ContainsFunc(paths, func(q string) bool { return under(p, q) || under(q, p) })) {
			return true, nil
		}
		a, err := v.agent(h.By)
		if err == nil && a.awake(now) {
			list = append(list, File{Path: p, By: a.Name, Mine: h.By == me, Why: h.Why, Since: h.Since, Until: h.Until})
		}
		return err == nil, err
	})
	return list, err
}

// Held lists what others hold over paths, or everything held when there are
// none.
func (t *Talk) Held(ctx context.Context, s Speaker, paths []string) ([]File, error) {
	for _, p := range paths {
		if err := checkPath(p); err != nil {
			return nil, err
		}
	}
	var list []File
	err := t.reading(ctx, s, func(r *bolttable.ReadTx, me uint64) error {
		var err error
		list, err = heldOver(r, me, time.Now(), paths)
		return err
	})
	if list == nil {
		list = []File{}
	}
	return list, err
}

// HeldByAll lists everything that is held.
func (t *Talk) HeldByAll(ctx context.Context) (list []File, err error) {
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		list, err = heldOver(r, 0, time.Now(), nil)
		return err
	})
	return list, err
}

// Free ends the speaker's hold of path, or all of them when path is "".
func (t *Talk) Free(ctx context.Context, s Speaker, path string) ([]string, error) {
	freed := []string{}
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, me uint64, _ *agent) error {
		if err := byBy.Scan(tx.Read(), bolttable.Range{Prefix: ordkey.AppendUint64(nil, me)}, func(h bolttable.IndexHit[string]) (bool, error) {
			if path == "" || h.RowKey == path {
				freed = append(freed, h.RowKey)
			}
			return true, nil
		}); err != nil {
			return err
		}
		if len(freed) == 0 && path != "" {
			return refuse(NotFound, "you do not hold %s: grelot held lists what is held", path)
		}
		for _, p := range freed {
			if _, err := files.Delete(tx, p); err != nil {
				return err
			}
		}
		return nil
	})
	slices.SortFunc(freed, strings.Compare)
	return freed, err
}
