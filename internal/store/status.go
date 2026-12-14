//go:build !windows

package store

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
)

// Status is what the status line of a response to c reports: c's live
// identity and its deliveries past read.
type Status struct {
	Identity Identity
	Unread   Counts
	// Parent is a delegate's parent id, 0 for any other identity; a
	// delegate is pull only.
	Parent uint64
	// Unacked is an inbox page that was served and not acked: a delivery
	// at or below served is still unread.
	Unacked bool
}

// Status reads c's status and writes nothing. The delegate gate does not
// apply, so a refused request still gets its status line. Refusals:
// KindGone with the register command (Why none) or the revive offer (Why
// dormant) as its Msg, which is that session's status line.
func (s *Store) Status(ctx context.Context, c Caller) (Status, error) {
	if c.As == "" {
		c.Self = true
	}
	var out Status
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		me, err := s.liveFor(r, c, now)
		if err != nil {
			return err
		}
		out.Identity, out.Parent = s.view(&me), me.Parent
		u, err := s.pastRead(r, &me, now)
		if err != nil {
			return err
		}
		out.Unread = u.Counts
		out.Unacked, err = s.unacked(r, &me, now)
		return err
	})
	return out, err
}

// unacked reports whether me has an unexpired delivery past read and at or
// below served.
func (s *Store) unacked(r *bolttable.ReadTx, me *identityRow, now time.Time) (bool, error) {
	if me.Served <= me.Read {
		return false, nil
	}
	found := false
	err := s.t.deliveries.table.Scan(r, pastRange(me.ID, me.Read, me.Served), func(_ []byte, d *deliveryRow) (bool, error) {
		found = !d.Lease.due(now)
		return !found, nil
	})
	return found, err
}

// Acting returns the live identity c acts as and writes nothing. Unlike
// Status it applies the delegate gate, so it refuses what a write as c
// would: KindConflict (Why delegate_gate), and KindGone with Why none or
// dormant.
func (s *Store) Acting(ctx context.Context, c Caller) (Identity, error) {
	var out Identity
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		me, err := s.liveFor(r, c, s.now())
		out = s.view(&me)
		return err
	})
	return out, err
}
