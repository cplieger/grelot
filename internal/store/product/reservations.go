package product

import (
	"bytes"
	"cmp"
	"context"
	"path"
	"slices"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Reservations is the file's reservation store for the server.
type Reservations struct{ f *File }

// Reservations answers the file's reservation store.
func (f *File) Reservations() *Reservations { return &Reservations{f: f} }

// hold is a reservation row under its id.
type hold struct {
	reservationRow
	id int64
}

func (h *hold) reservation() store.Reservation {
	return store.Reservation{Expires: h.Expires, Path: h.Path, Reason: h.Reason, ID: ids.Reservation(h.id), Holder: ids.Identity(h.Holder), Task: ids.Task(h.Task)}
}

// held reports whether h is held at now: its deadline is ahead and its
// holder live. Nothing frees a reservation at either end until bolttable
// v2/expiry, so every read and contention check reads both.
func held(r *bolttable.ReadTx, h *reservationRow, now time.Time) (bool, error) {
	if !h.Expires.After(now) {
		return false, nil
	}
	row, found, err := identities.Get(r, h.Holder)
	return found && row.live(now), err
}

// Reserve holds r.Path for r.Holder until r.Expires, deleting every
// released row overlapping it, in one write. A path another identity holds,
// at, above or under r.Path, is refused with a
// *store.ReservationHeldError naming that holder, the holder's own
// delegate parent apart; a holder that is not live is store.ErrNotFound.
func (s *Reservations) Reserve(ctx context.Context, r *store.Reservation) (store.Reserved, error) {
	var out store.Reserved
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		h, err := reserveIn(tx, r)
		if err != nil {
			return err
		}
		out, err = reservedOf(tx.Read(), &h, nowOf(tx))
		return err
	})
	return out, err
}

func reserveIn(tx *bolttable.Tx, r *store.Reservation) (hold, error) {
	now := nowOf(tx)
	rt := tx.Read()
	me, found, err := identityAt(rt, int64(r.Holder))
	switch {
	case err != nil:
		return hold{}, err
	case !found || !me.live(now):
		return hold{}, store.ErrNotFound
	}
	if r.Task != 0 {
		if _, err = taskAt(rt, int64(r.Task)); err != nil {
			return hold{}, err
		}
	}
	err = refuseHeld(rt, r.Path, &me, now)
	if err != nil {
		return hold{}, err
	}
	err = dropReleased(tx, r.Path)
	if err != nil {
		return hold{}, err
	}
	id, err := nextID(tx, reservations, "reservation")
	if err != nil {
		return hold{}, err
	}
	h := hold{id: id, Expires: r.Expires, Path: r.Path, Reason: r.Reason, Holder: me.id, Task: int64(r.Task)}
	err = reservations.Insert(tx, id, &h.reservationRow)
	if err != nil {
		return hold{}, err
	}
	err = subscriptions.Put(tx, holdKey(me.id, r.Path), &subscriptionRow{Level: rule.LevelMentions})
	if err != nil {
		return hold{}, err
	}
	return h, markIdentity(tx, me.id)
}

// refuseHeld answers the first reservation another identity than me, or
// me's delegate parent, holds overlapping p, as a
// *store.ReservationHeldError.
func refuseHeld(r *bolttable.ReadTx, p ids.WorkPath, me *keyed, now time.Time) error {
	hs, err := overlapping(r, p, now)
	if err != nil {
		return err
	}
	for i := range hs {
		h := &hs[i]
		if me.ownsHold(h.Holder) {
			continue
		}
		holder, _, err := identityAt(r, h.Holder)
		if err != nil {
			return err
		}
		return &store.ReservationHeldError{Path: h.Path, Holder: holder.Name, Expires: h.Expires, Reason: h.Reason, ID: ids.Reservation(h.id), Task: ids.Task(h.Task)}
	}
	return nil
}

func holdKey(who int64, p ids.WorkPath) subKey {
	return subKey{Target: rule.Target{Kind: rule.TargetPath, Key: string(p)}, Who: who, Reason: rule.ReasonHold}
}

// reservedOf is h's write answer with its holder's current name.
func reservedOf(r *bolttable.ReadTx, h *hold, now time.Time) (store.Reserved, error) {
	names, err := namedOf(r, []ids.Identity{ids.Identity(h.Holder)}, now)
	return store.Reserved{Reservation: h.reservation(), Names: names}, err
}

// ownHold is by's held reservation id, else store.ErrNotFound.
func ownHold(r *bolttable.ReadTx, id ids.Reservation, by ids.Identity, now time.Time) (hold, error) {
	row, found, err := reservations.Get(r, int64(id))
	if err != nil {
		return hold{}, err
	}
	if !found || row.Holder != int64(by) {
		return hold{}, store.ErrNotFound
	}
	ok, err := held(r, &row, now)
	if err != nil {
		return hold{}, err
	}
	if !ok {
		return hold{}, store.ErrNotFound
	}
	return hold{id: int64(id), reservationRow: row}, nil
}

// Renew moves by's held reservation id to expire at until.
func (s *Reservations) Renew(ctx context.Context, id ids.Reservation, by ids.Identity, until time.Time) (store.Reserved, error) {
	var out store.Reserved
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		h, err := ownHold(tx.Read(), id, by, now)
		if err != nil {
			return err
		}
		h.Expires = until
		err = reservations.Put(tx, h.id, &h.reservationRow)
		if err != nil {
			return err
		}
		if out, err = reservedOf(tx.Read(), &h, now); err != nil {
			return err
		}
		return markIdentity(tx, h.Holder)
	})
	return out, err
}

// Release frees by's held reservation id: its row becomes a released row
// under the same id naming by, and by's hold subscription on the path goes
// unless another of its reservations holds that path.
func (s *Reservations) Release(ctx context.Context, id ids.Reservation, by ids.Identity) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		h, err := ownHold(tx.Read(), id, by, now)
		if err != nil {
			return err
		}
		return free(tx, &h, store.FreedReleased, now)
	})
}

// free replaces h with its released row, freed at now for reason.
func free(tx *bolttable.Tx, h *hold, reason store.FreedReason, now time.Time) error {
	if _, err := reservations.Delete(tx, h.id); err != nil {
		return err
	}
	rel := releasedRow{FreedSince: now, Path: h.Path, Reason: reason, LastHolder: h.Holder, Task: h.Task}
	if err := released.Insert(tx, h.id, &rel); err != nil {
		return err
	}
	still := false
	err := holdsByHolder.Scan(tx.Read(), bolttable.Exact(ordkey.AppendInt64(nil, h.Holder)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := holdsByHolder.Row(tx.Read(), hit)
		still = found && row.Path == h.Path
		return !still, err
	})
	if err != nil {
		return err
	}
	if !still {
		if _, err := subscriptions.Delete(tx, holdKey(h.Holder, h.Path)); err != nil {
			return err
		}
	}
	return markIdentity(tx, h.Holder)
}

// freeAll frees every reservation row of who: a held one for reason at
// now, one past its deadline as expired at that deadline.
func freeAll(tx *bolttable.Tx, who int64, now time.Time, reason store.FreedReason) error {
	var hs []hold
	err := holdsByHolder.Scan(tx.Read(), bolttable.Exact(ordkey.AppendInt64(nil, who)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := holdsByHolder.Row(tx.Read(), hit)
		if found {
			hs = append(hs, hold{id: hit.RowKey, reservationRow: row})
		}
		return err == nil, err
	})
	if err != nil {
		return err
	}
	for i := range hs {
		h := &hs[i]
		at, why := now, reason
		if !h.Expires.After(now) {
			at, why = h.Expires, store.FreedExpired
		}
		if err := free(tx, h, why, at); err != nil {
			return err
		}
	}
	return nil
}

// dropReleased deletes every released row whose path overlaps p, so a
// path reads its holder or its previous holder, never both.
func dropReleased(tx *bolttable.Tx, p ids.WorkPath) error {
	var gone []int64
	err := overlapScan(tx.Read(), releasedByPath, p, func(id int64) error {
		gone = append(gone, id)
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range gone {
		if _, err := released.Delete(tx, id); err != nil {
			return err
		}
	}
	return nil
}

// Reservations answers a page of holder's held reservations, by id.
func (s *Reservations) Reservations(ctx context.Context, holder ids.Identity, w store.Window) (store.Page[store.Reservation], error) {
	var out store.Page[store.Reservation]
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		rows, err := heldBy(r, int64(holder), now)
		if err != nil {
			return err
		}
		out, err = paged(s.f, r, w, now, rows, reservationPos)
		return err
	})
	return out, err
}

func reservationPos(r *store.Reservation) []byte { return ordkey.AppendInt64(nil, int64(r.ID)) }

// heldBy is holder's held reservations, by id.
func heldBy(r *bolttable.ReadTx, holder int64, now time.Time) ([]store.Reservation, error) {
	var out []store.Reservation
	err := holdsByHolder.Scan(r, bolttable.Exact(ordkey.AppendInt64(nil, holder)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		row, found, err := holdsByHolder.Row(r, hit)
		if err != nil || !found {
			return err == nil, err
		}
		ok, err := held(r, &row, now)
		if ok {
			out = append(out, (&hold{id: hit.RowKey, reservationRow: row}).reservation())
		}
		return err == nil, err
	})
	return out, err
}

// OnPath answers the held reservations overlapping p, a page of them by
// id, and every released row overlapping p that no held reservation
// overlaps, in one read.
func (s *Reservations) OnPath(ctx context.Context, p ids.WorkPath, w store.Window) (store.PathReservations, error) {
	var out store.PathReservations
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		hs, err := overlapping(r, p, now)
		if err != nil {
			return err
		}
		rows := make([]store.Reservation, len(hs))
		for i := range hs {
			rows[i] = hs[i].reservation()
		}
		if out.Held, err = paged(s.f, r, w, now, rows, reservationPos); err != nil {
			return err
		}
		return overlapScan(r, releasedByPath, p, func(id int64) error {
			rel, found, err := released.Get(r, id)
			if err != nil || !found {
				return err
			}
			// The release record stays, for when the overlapping hold
			// ends, but reads only while no hold overlaps it.
			still, err := overlapping(r, rel.Path, now)
			if err != nil || len(still) != 0 {
				return err
			}
			out.Released = append(out.Released, store.Released{
				FreedSince: rel.FreedSince, Path: rel.Path, Reason: rel.Reason, ID: ids.Reservation(id),
				LastHolder: ids.Identity(rel.LastHolder), Task: ids.Task(rel.Task),
			})
			return nil
		})
	})
	slices.SortFunc(out.Released, func(a, b store.Released) int { return cmp.Compare(a.ID, b.ID) })
	return out, err
}

// Holders answers the held reservations on each of paths or above it,
// by id, that neither by nor by's delegate parent holds.
func (s *Reservations) Holders(ctx context.Context, paths []ids.WorkPath, by ids.Identity) ([]store.Reservation, error) {
	var out []store.Reservation
	now := s.f.now()
	var on []ids.WorkPath
	for _, p := range paths {
		on = append(on, ancestors(p)...)
	}
	slices.Sort(on)
	on = slices.Compact(on)
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		me, _, err := identityAt(r, int64(by))
		if err != nil {
			return err
		}
		for _, a := range on {
			hs, herr := heldOn(r, a, now)
			if herr != nil {
				return herr
			}
			for i := range hs {
				if !me.ownsHold(hs[i].Holder) {
					out = append(out, hs[i].reservation())
				}
			}
		}
		return nil
	})
	slices.SortFunc(out, func(a, b store.Reservation) int { return cmp.Compare(a.ID, b.ID) })
	return out, err
}

// ownsHold reports whether a reservation of holder is k's own for
// contention: k's or, for a delegate, its parent's.
func (k *keyed) ownsHold(holder int64) bool {
	return holder == k.id || (k.Parent != 0 && holder == k.Parent)
}

// heldOn is every reservation held at now on exactly p.
func heldOn(r *bolttable.ReadTx, p ids.WorkPath, now time.Time) ([]hold, error) {
	var out []hold
	err := holdsByPath.Scan(r, bolttable.Exact([]byte(p)), func(hit bolttable.IndexHit[int64]) (bool, error) {
		h, ok, err := heldAt(r, hit, now)
		if ok {
			out = append(out, h)
		}
		return err == nil, err
	})
	return out, err
}

// heldAt is the reservation hit indexes, ok when it is held at now.
func heldAt(r *bolttable.ReadTx, hit bolttable.IndexHit[int64], now time.Time) (hold, bool, error) {
	row, found, err := holdsByPath.Row(r, hit)
	if err != nil || !found {
		return hold{}, false, err
	}
	ok, err := held(r, &row, now)
	return hold{id: hit.RowKey, reservationRow: row}, ok, err
}

// overlapping is every reservation held at now whose path is p, above it
// or under it, by id.
func overlapping(r *bolttable.ReadTx, p ids.WorkPath, now time.Time) ([]hold, error) {
	var out []hold
	err := overlapScan(r, holdsByPath, p, func(id int64) error {
		row, found, err := reservations.Get(r, id)
		if err != nil || !found {
			return err
		}
		ok, err := held(r, &row, now)
		if ok {
			out = append(out, hold{id: id, reservationRow: row})
		}
		return err
	})
	slices.SortFunc(out, func(a, b hold) int { return cmp.Compare(a.id, b.id) })
	return out, err
}

// overlapScan calls fn once with the row key of every entry of ix, a path
// index, at p, above it or under it, each confirmed by its row: the exact
// scans of p and its ancestors and the prefix scan under p are disjoint,
// so the root's own entry, which its prefix scan holds, has no exact scan.
func overlapScan[V any](r *bolttable.ReadTx, ix *bolttable.Index[int64, V], p ids.WorkPath, fn func(int64) error) error {
	visit := func(hit bolttable.IndexHit[int64]) (bool, error) {
		_, found, err := ix.Row(r, hit)
		if err == nil && found {
			err = fn(hit.RowKey)
		}
		return err == nil, err
	}
	below := []byte(p)
	if !bytes.HasSuffix(below, []byte("/")) {
		below = append(below, '/')
	}
	for _, a := range ancestors(p) {
		if bytes.HasPrefix([]byte(a), below) {
			continue
		}
		if err := ix.Scan(r, bolttable.Exact([]byte(a)), visit); err != nil {
			return err
		}
	}
	return ix.Scan(r, bolttable.Range{Prefix: below}, visit)
}

// ancestors is p and every path above it, up to the root "/".
func ancestors(p ids.WorkPath) []ids.WorkPath {
	out := []ids.WorkPath{p}
	for at := string(p); at != "/" && at != "." && at != ""; {
		at = path.Dir(at)
		out = append(out, ids.WorkPath(at))
	}
	return out
}
