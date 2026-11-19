//go:build !windows

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable"
	"github.com/cplieger/grelot/internal/wire"
)

// Agent reads the live or dormant agent called name as c's identity sees
// it: the item Who lists for that name with All set, its live delegates
// nested, or a live delegate's handle as Who nests it, with its own
// reservations. Refusals: Who's caller refusals and ErrCursorMismatch
// aside, as Who's; KindNotFound for a name no agent holds, @user's
// included.
func (s *Store) Agent(ctx context.Context, c Caller, name string) (Peer, error) {
	if _, err := s.Seen(ctx, c); err != nil && !isKind(err, KindGone) {
		return Peer{}, err
	}
	var out Peer
	err := s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		me, err := s.pagedCaller(r, c, now, nil)
		if err != nil {
			return err
		}
		row, found, err := s.lookupIdentity(r, s.t.byName, name)
		switch {
		case err != nil:
			return err
		case !found || isUser(&row):
			return notFound(wire.ReasonAgent, fmt.Sprintf("no agent called @%s: it never registered or has expired", name))
		}
		held, queued, err := s.reservationsByHolder(r, now)
		if err != nil {
			return err
		}
		caller := party{where: me.Where, id: me.ID}
		if out, err = s.agentPeer(r, caller, &row, now); err != nil {
			return err
		}
		out.Reservations, out.Queued = held[row.ID], queued[row.ID]
		return nil
	})
	return out, err
}

// agentPeer is row as Who shows it to caller: a parent with its delegates
// nested, a delegate judged by its parent's where, as parentPeer nests it.
func (s *Store) agentPeer(r *bolttable.ReadTx, caller party, row *identityRow, now time.Time) (Peer, error) {
	if row.Parent == 0 {
		delegates, err := s.delegateRows(r, row.ID, now)
		return s.parentPeer(caller, row, delegates), err
	}
	parent, _, err := s.t.identities.table.Get(r, row.Parent)
	if err != nil {
		return Peer{}, err
	}
	row.Where = parent.Where
	return s.peer(caller, row), nil
}

// delegateRows reads parent's unexpired delegates, as Who gathers them.
func (s *Store) delegateRows(r *bolttable.ReadTx, parent uint64, now time.Time) ([]identityRow, error) {
	var out []identityRow
	err := s.t.byParent.Scan(r, bolttable.Exact(be64(parent)), func(_ []byte, id uint64, _ []byte) (bool, error) {
		row, found, err := s.t.identities.table.Get(r, id)
		if err != nil {
			return false, err
		}
		if v := settled(&row, now, s.dormantTTL); found && v != nil {
			out = append(out, *v)
		}
		return true, nil
	})
	slices.SortFunc(out, func(a, b identityRow) int { return strings.Compare(a.Name, b.Name) })
	return out, err
}
