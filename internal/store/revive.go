//go:build !windows

package store

import (
	"context"
	"fmt"
	"time"

	"github.com/cplieger/bolttable"
	"github.com/cplieger/grelot/internal/wire"
)

// Revival is a revive request from Session, "<provider>:<id>". An empty
// Name revives the session's own dormant identity; a Name revives that
// dormant identity, moving it to Session as a take-over moves a live one.
type Revival struct {
	Where   *Where
	Session string
	Name    string
	Host    string
	OS      string
	Arch    string
	Proc    string
	TTL     time.Duration
	// Key is the machine key the revive came with.
	Key int64
}

// Revived is what a revive answers.
type Revived struct {
	Identity Identity
	// Unread counts the deliveries past the identity's read cursor.
	Unread int
	// Moved reports a revive by name that moved the identity to this
	// session.
	Moved bool
}

// Revive makes a dormant identity live again under a new lease, keeping
// its id, follows, cursors and mail, and resetting its nudge state.
// Refusals: KindInvalid for a bad ttl, label or where; KindConflict for a
// session with a live identity, an empty environment on a revive by name,
// another provider, or a checkout another live identity gives another
// remote (Why other_repository); KindNotFound for no dormant identity to
// revive, in this environment or at all.
func (s *Store) Revive(ctx context.Context, k Keyed, r *Revival) (Revived, bool, error) {
	provider, err := checkSession(r.Session)
	if err == nil && r.Name != "" {
		err = checkName("name", r.Name)
	}
	if err == nil {
		err = checkLabels(r.Host, r.OS, r.Arch, r.Proc)
	}
	if err == nil && r.Where == nil {
		err = checkWhere(nil, nil)
	}
	if err != nil {
		return Revived{}, false, err
	}
	return keyed(ctx, s, k, func(w *wtx) (Revived, error) { return w.revive(r, provider) })
}

func (w *wtx) revive(r *Revival, provider string) (Revived, error) {
	ls, err := identityPolicy.grant(w.now, r.TTL, time.Time{})
	if err != nil {
		return Revived{}, err
	}
	own, ownFound, err := w.ownFor(r.Session, r.Key)
	if err != nil {
		return Revived{}, err
	}
	if ownFound && own.State == stateLive {
		return Revived{}, refuse(KindConflict,
			fmt.Sprintf("this session already has the live identity @%s; revive from a session with none", own.Name))
	}
	row, moved, err := w.reviveTarget(r, provider, &own, ownFound)
	if err != nil {
		return Revived{}, err
	}
	if werr := checkWhere(r.Where, row.Paths); werr != nil {
		return Revived{}, werr
	}
	if kerr := w.rebind(&row, r.Key); kerr != nil {
		return Revived{}, kerr
	}
	if moved && ownFound {
		if derr := w.detach(&own); derr != nil {
			return Revived{}, derr
		}
	}
	row.Session, row.Host, row.OS, row.Arch, row.Proc = r.Session, r.Host, r.OS, r.Arch, r.Proc
	row.Where = Where{
		Machine: r.Where.Machine, Environment: r.Where.Environment,
		Checkouts: mergeCheckouts(row.Where.Checkouts, r.Where.Checkouts, row.Paths),
	}
	if cerr := w.repoConflict(&row); cerr != nil {
		return Revived{}, cerr
	}
	row.TTL, row.Lease = r.TTL, ls
	row.State, row.DormantSince = stateLive, time.Time{}
	w.touch(&row)
	row.Nudged, row.Nudges, row.NudgedAt = 0, 0, time.Time{}
	if perr := w.putIdentity(row.ID, &row); perr != nil {
		return Revived{}, perr
	}
	// The left card told the others it had gone.
	w.queueCards(kindJoin, &row, row.Paths)
	unread, err := w.s.unread(w.r, &row, w.now)
	if err != nil {
		return Revived{}, err
	}
	w.logInfo("identity revived", "name", row.Name, "id", row.ID, "provider", provider, "moved", moved)
	return Revived{Identity: w.s.view(&row), Unread: unread, Moved: moved}, nil
}

// reviveTarget finds the dormant row r revives, checking a revive by name
// in the order of a take-over, and reports whether it moves sessions.
func (w *wtx) reviveTarget(r *Revival, provider string, own *identityRow, ownFound bool) (identityRow, bool, error) {
	if r.Name == "" || ownFound && own.Name == r.Name {
		if !ownFound {
			return identityRow{}, false, notFound(wire.ReasonAgent,
				"this session has no dormant identity: run grelot revive <name> --ttl=<d> to revive one by name from its own environment")
		}
		return *own, false, nil
	}
	if r.Where.Environment == "" {
		e := noEnvironment()
		return identityRow{}, false, w.s.refuseMove(verbRevive, r.Name, e.Why, e)
	}
	row, found, err := w.identityBy(w.s.t.byName, r.Name)
	if err != nil {
		return identityRow{}, false, err
	}
	if !found || row.State != stateDormant {
		return identityRow{}, false, notFound(wire.ReasonAgent, "no dormant identity "+r.Name)
	}
	if err := w.s.bound(row.Key, r.Key); err != nil {
		return identityRow{}, false, err
	}
	if err := w.s.moveRefusal(verbRevive, &row, *r.Where, provider); err != nil {
		return identityRow{}, false, err
	}
	return row, true, nil
}

// TakeOverHint finds the identity a new session may be the continuation
// of: one registered by another session of key, or of a key that no longer
// authenticates, under proc, live or dormant, that shares the caller's
// environment and has the session's provider, ranked by hintBeats. It
// never moves one. Refusals: KindInvalid for a bad session, machine or
// environment.
func (s *Store) TakeOverHint(ctx context.Context, session string, key int64, proc string, caller Where) (Identity, bool, error) {
	provider, err := checkSession(session)
	if err == nil {
		err = checkHeaderPlace(caller)
	}
	if err != nil || proc == "" {
		return Identity{}, false, err
	}
	var best *identityRow
	err = s.read(ctx, func(r *bolttable.ReadTx) error {
		now := s.now()
		return scanExact(r, s.t.byProc, proc, func(id uint64) (bool, error) {
			v, rerr := s.hintRow(r, id, now)
			if rerr != nil || !hintCandidate(v, session, provider, caller) || !hintBeats(v, best) {
				return rerr == nil, rerr
			}
			ok, kerr := s.keyMayTake(v.Key, key)
			if ok {
				best = v
			}
			return kerr == nil, kerr
		})
	})
	if err != nil || best == nil {
		return Identity{}, false, err
	}
	return s.view(best), true, nil
}

// hintRow is identity id as settled reads it at now, nil when it is gone.
func (s *Store) hintRow(r *bolttable.ReadTx, id uint64, now time.Time) (*identityRow, error) {
	row, found, err := s.t.identities.table.Get(r, id)
	if err != nil || !found {
		return nil, err
	}
	return settled(&row, now, s.dormantTTL), nil
}

// hintCandidate reports whether v, as settled reads it, may be a take-over
// hint for a session of provider in caller's environment.
func hintCandidate(v *identityRow, session, provider string, caller Where) bool {
	return v != nil && v.Session != session && v.Provider == provider && shareEnvironment(caller, v.Where)
}

// hintBeats reports whether v is a better take-over hint than best: live
// before dormant, then the newest registration.
func hintBeats(v, best *identityRow) bool {
	if best == nil || v.State != best.State {
		return best == nil || v.State == stateLive
	}
	return v.ID > best.ID
}
