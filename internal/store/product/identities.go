package product

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// userID is @user's identity, the first row Create writes: a signed-in
// person's session acts as it.
const userID ids.Identity = 1

// userName is @user's name, held from the file's first transaction.
const userName ids.Name = "user"

// The name_held reasons, as the server's register answer lists them.
const (
	reasonLive    = "live"
	reasonDormant = "dormant"
	reasonOldName = "old_name"
	reasonRetired = "retired"
)

// Identities is the file's identity resolution for the server.
type Identities struct{ f *File }

// Identities answers the file's identity resolution.
func (f *File) Identities() *Identities { return &Identities{f: f} }

// Names answers each id's current name, read in one transaction: a live
// or dormant identity's, with a dormant one's lease end, or a
// tombstone's, unregistered. An id neither holds is absent.
func (s *Identities) Names(ctx context.Context, who []ids.Identity) (map[ids.Identity]store.Named, error) {
	var out map[ids.Identity]store.Named
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var err error
		out, err = namedOf(r, who, now)
		return err
	})
	return out, err
}

// namedOf is Names inside r at the instant now.
func namedOf(r *bolttable.ReadTx, who []ids.Identity, now time.Time) (map[ids.Identity]store.Named, error) {
	out := make(map[ids.Identity]store.Named, len(who))
	for _, id := range who {
		if _, done := out[id]; done {
			continue
		}
		row, found, err := identities.Get(r, int64(id))
		if err != nil {
			return nil, err
		}
		if found {
			n := store.Named{Name: row.Name, Registered: true}
			if !row.live(now) {
				n.DormantSince = row.LeaseEnd
			}
			out[id] = n
			continue
		}
		t, found, err := retired.Get(r, int64(id))
		if err != nil {
			return nil, err
		}
		if found {
			out[id] = store.Named{Name: t.Name, Retired: t.Cause}
		}
	}
	return out, nil
}

// Act answers the live identity q's call acts as: @user for a person's
// session; for a key, what actingAs resolves (KeyID, Session) and As to. A
// key's call naming neither As nor Self, while that identity holds a
// spendable link or a live delegate with no session of its own, is a
// *store.DelegatesError. A key's answer carries the revisions its
// transactions compare (store.Bound).
func (s *Identities) Act(ctx context.Context, q store.ActQuery) (store.Bound, error) {
	if !q.Key {
		return store.Bound{ID: userID}, nil
	}
	var out store.Bound
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		row, b, err := actingAs(r, q, now)
		if err != nil {
			return err
		}
		out = b
		if q.As == "" && !q.Self {
			return gate(r, &row, now)
		}
		return nil
	})
	return out, err
}

// actingAs is what the live identity q's key acts as in r at now, with the
// row bound to the pair (KeyID, Session): that row's own identity when As
// is empty or equals the row's name, else the live delegate of that row
// holding the name As and bound to the same key. The answer carries the
// revision of every row in the call's authority chain. A pair bound to no
// live row, or to @user, which is never a key's, and an As naming no such
// delegate are store.ErrNotFound.
func actingAs(r *bolttable.ReadTx, q store.ActQuery, now time.Time) (keyed, store.Bound, error) {
	row, found, err := boundTo(r, q.KeyID, q.Session)
	switch {
	case err != nil:
		return keyed{}, store.Bound{}, err
	case !found || !row.live(now) || row.id == int64(userID):
		return keyed{}, store.Bound{}, store.ErrNotFound
	case q.As == "" || ids.Name(q.As) == row.Name:
		return row, store.Bound{ID: ids.Identity(row.id), Through: ids.Identity(row.id), Acts: revisionOf(&row), Session: revisionOf(&row)}, nil
	}
	d, found, err := nameHolder(r, ids.Name(q.As))
	switch {
	case err != nil:
		return keyed{}, store.Bound{}, err
	case !found || d.Parent != row.id || d.KeyID != row.KeyID || !d.live(now):
		return keyed{}, store.Bound{}, store.ErrNotFound
	}
	return row, store.Bound{ID: ids.Identity(d.id), Through: ids.Identity(row.id), Acts: revisionOf(&d), Session: revisionOf(&row)}, nil
}

func revisionOf(row *keyed) store.Revision {
	return store.Revision{Generation: row.Generation, Binding: row.Binding}
}

// stillActing answers store.ErrNotFound when ctx's call was admitted under
// a binding its key and session no longer hold in r at now. A held call
// ends when any row in its authority chain has changed generation or
// binding revision since admission, or the chain no longer resolves to
// the identity it was admitted as (a retirement, a revoke, a lease end);
// after a revive on the same session it acts again while every revision
// it was admitted under still holds.
func stillActing(ctx context.Context, r *bolttable.ReadTx, now time.Time) error {
	a, ok := store.ActingOf(ctx)
	if !ok {
		return nil
	}
	_, b, err := actingAs(r, a.Query, now)
	if err == nil && b != a.Bound {
		return store.ErrNotFound
	}
	return err
}

// gate refuses a call acting as row when row holds a spendable link or a
// live delegate bound to no session of its own, which shares row's.
func gate(r *bolttable.ReadTx, row *keyed, now time.Time) error {
	ls, err := spendableLinks(r, row, now)
	if err != nil {
		return err
	}
	var handles []ids.Handle
	for i := range ls {
		handles = append(handles, ls[i].Handle)
	}
	ds, err := liveDelegates(r, row.id, now)
	if err != nil {
		return err
	}
	for i := range ds {
		if ds[i].Session == "" {
			handles = append(handles, ids.Handle(ds[i].Name))
		}
	}
	if len(handles) == 0 {
		return nil
	}
	slices.Sort(handles)
	return &store.DelegatesError{Handles: handles}
}

// keyed is an identity row under its id.
type keyed struct {
	identityRow
	id int64
}

// boundTo is the identity by_session binds to the pair (keyID, session).
func boundTo(r *bolttable.ReadTx, keyID, session string) (keyed, bool, error) {
	if session == "" {
		return keyed{}, false, nil
	}
	hit, found, err := bySession.Lookup(r, sessionKey(keyID, session))
	if err != nil || !found {
		return keyed{}, false, err
	}
	row, found, err := bySession.Row(r, hit)
	return keyed{identityRow: row, id: hit.RowKey}, found, err
}

// nameHolder is the identity whose current name is n.
func nameHolder(r *bolttable.ReadTx, n ids.Name) (keyed, bool, error) {
	e, found, err := names.Get(r, string(n))
	if err != nil || !found || e.Holder != holderCurrent {
		return keyed{}, false, err
	}
	return identityAt(r, e.ID)
}

func identityAt(r *bolttable.ReadTx, id int64) (keyed, bool, error) {
	row, found, err := identities.Get(r, id)
	return keyed{identityRow: row, id: id}, found, err
}

// resolveName is the identity n names at now: its live or dormant
// holder, or, with current false, the live identity whose old-name
// window it is, old set. found is false when n names nobody.
func resolveName(r *bolttable.ReadTx, n ids.Name, now time.Time, current bool) (id ids.Identity, old, found bool, err error) {
	e, found, err := names.Get(r, string(n))
	if err != nil || !found {
		return 0, false, false, err
	}
	switch e.Holder {
	case holderCurrent:
		return ids.Identity(e.ID), false, true, nil
	case holderOld:
		if current {
			return 0, false, false, nil
		}
		row, held, err := identityAt(r, e.ID)
		if err != nil || !held || !row.live(now) {
			return 0, false, false, err
		}
		return ids.Identity(e.ID), true, true, nil
	}
	return 0, false, false, nil
}

// live reports whether the identity's lease runs past now. Its old names
// point at it only while it is live, since a renewal deletes them.
func (v *identityRow) live(now time.Time) bool {
	return v.LeaseEnd.IsZero() || v.LeaseEnd.After(now)
}

// claimName makes n the current name of self in tx at now, ending self's
// own old-name window on n when it holds one; the caller writes self. A
// name another identity holds, or an old-name window in force, answers a
// *store.NameHeldError and writes nothing; an old-name entry whose window
// has ended is deleted.
func claimName(tx *bolttable.Tx, n ids.Name, self *keyed, now time.Time) error {
	stale, err := claimable(tx.Read(), n, self.id, now)
	switch {
	case err != nil:
		return err
	case stale == self.id:
		self.Old = slices.DeleteFunc(self.Old, func(o ids.Name) bool { return o == n })
	case stale != 0:
		holder, _, err := identityAt(tx.Read(), stale)
		if err != nil {
			return err
		}
		holder.Old = slices.DeleteFunc(holder.Old, func(o ids.Name) bool { return o == n })
		if err := identities.Put(tx, holder.id, &holder.identityRow); err != nil {
			return err
		}
	}
	return names.Put(tx, string(n), &nameRow{Holder: holderCurrent, ID: self.id})
}

// claimable answers whether self may claim n in r at now: a
// *store.NameHeldError when another identity holds it in any state, else
// nil with the id of the identity whose entry on n the claim replaces, 0
// for none. self 0 asks for an identity that holds no name yet.
func claimable(r *bolttable.ReadTx, n ids.Name, self int64, now time.Time) (int64, error) {
	if n == rule.Everyone {
		return 0, &store.NameHeldError{Name: n, Reason: reasonLive}
	}
	e, found, err := names.Get(r, string(n))
	switch {
	case err != nil || !found:
		return 0, err
	case e.ID == self:
		return self, nil
	case e.Holder == holderRetired:
		return 0, &store.NameHeldError{Name: n, Reason: reasonRetired}
	}
	holder, found, err := identityAt(r, e.ID)
	switch {
	case err != nil:
		return 0, err
	case !found:
		return 0, fmt.Errorf("product: the name %q points at identity %d, which has no row", n, e.ID)
	case e.Holder == holderCurrent && holder.live(now):
		return 0, &store.NameHeldError{Name: n, Reason: reasonLive}
	case e.Holder == holderCurrent:
		return 0, &store.NameHeldError{Name: n, Reason: reasonDormant}
	case holder.live(now):
		return 0, &store.NameHeldError{Name: n, Reason: reasonOldName}
	}
	return holder.id, nil
}

// spendableLinks is parent's unspent links a spend can still register in
// r at now, by handle: before their deadline, their handle claimable.
func spendableLinks(r *bolttable.ReadTx, parent *keyed, now time.Time) ([]store.Link, error) {
	var out []store.Link
	err := links.Scan(r, bolttable.Range{}, func(_ []byte, l *linkRow) (bool, error) {
		if l.Parent != parent.id || !l.Expires.After(now) {
			return true, nil
		}
		h := handleOf(parent.Name, l.Label)
		_, err := claimable(r, ids.Name(h), 0, now)
		if _, held := errors.AsType[*store.NameHeldError](err); held {
			return true, nil
		}
		if err == nil {
			out = append(out, store.Link{Expires: l.Expires, Handle: h})
		}
		return err == nil, err
	})
	slices.SortFunc(out, func(a, b store.Link) int { return cmp.Compare(a.Handle, b.Handle) })
	return out, err
}

// dropOldNames deletes every old-name entry of row, which a renewal and a
// retirement end.
func dropOldNames(tx *bolttable.Tx, row *identityRow) error {
	for _, n := range row.Old {
		if _, err := names.Delete(tx, string(n)); err != nil {
			return err
		}
	}
	row.Old = nil
	return nil
}

// markIdentity names id in tx's change, so a view rendering it re-reads.
func markIdentity(tx *bolttable.Tx, id int64) error {
	return tx.Mark("identity:" + strconv.FormatInt(id, 10))
}

// nowOf is the instant tx's operation reads, bound by update.
func nowOf(tx *bolttable.Tx) time.Time {
	op, _ := tx.Op()
	return op.Now
}

// identityOf is row as the store's answers carry it, its tag built from
// the binding revision and epoch, the open's.
func identityOf(row *keyed, epoch [16]byte) store.Identity {
	return store.Identity{
		Created: row.Created, Name: row.Name, Description: row.Description, KeyID: row.KeyID,
		Tag:   tagOf(epoch, row.Binding),
		Paths: slices.Clone(row.Paths), ID: ids.Identity(row.id), Generation: ids.Generation(row.Generation), Parent: ids.Identity(row.Parent),
	}
}

// tagOf is a version-checked row's tag: an earlier open's tag never
// matches, since every open draws a new epoch.
func tagOf(epoch [16]byte, rev uint64) string {
	return hex.EncodeToString(epoch[:8]) + "." + strconv.FormatUint(rev, 10)
}

func whereOf(w *store.Where) *whereRow {
	if w == nil {
		return nil
	}
	out := &whereRow{Machine: w.Machine, Environment: w.Environment}
	for _, c := range w.Checkouts {
		out.Checkouts = append(out.Checkouts, checkoutRow{Repo: c.Repo, ID: c.ID, Remote: c.Remote})
	}
	return out
}

// errUserRow is a file whose first identity is not @user, which only a
// file written outside this package can be.
var errUserRow = errors.New("the file's first identity is not @user")

// writeUser writes @user's row and name in Create's init.
func writeUser(tx *bolttable.Tx, now time.Time) error {
	id, err := identities.NextID(tx)
	if err != nil {
		return err
	}
	if id != uint64(userID) {
		return errUserRow
	}
	if err := identities.Insert(tx, int64(userID), &identityRow{Created: now, Name: userName, Generation: 1, Binding: 1}); err != nil {
		return err
	}
	return names.Insert(tx, string(userName), &nameRow{Holder: holderCurrent, ID: int64(userID)})
}
