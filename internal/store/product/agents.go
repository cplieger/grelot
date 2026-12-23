package product

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

const (
	// defaultLease is the lease a registration or a revive with no TTL
	// gives; the CLI renews to the agent's --ttl straight after.
	defaultLease = time.Hour
	// endedLease bounds the lease of an identity whose session ended: a
	// closed session's identity goes dormant within the hour.
	endedLease = time.Hour
	// wakePullOnly is every identity's wake state on this build: no change
	// feed and no push door wakes an agent, so it reads its inbox itself.
	wakePullOnly = "pull only"
)

// Agents is the file's identity and delegate store for the server.
type Agents struct{ f *File }

// Agents answers the file's identity and delegate store.
func (f *File) Agents() *Agents { return &Agents{f: f} }

// Delegate mints g's link, replacing g.Parent's unspent link of the same
// label; store.ErrLeasesPending on a build that serves no delegate links,
// store.ErrNotFound for a parent that is a delegate itself, and a
// *store.NameHeldError when the link's handle is held in any state at
// the mint. The link stops being spendable after g.TTL or at its parent's
// lease end, whichever is first.
func (s *Agents) Delegate(ctx context.Context, g *store.Grant) (store.Link, error) {
	if !servesDelegateLinks {
		return store.Link{}, store.ErrLeasesPending
	}
	var out store.Link
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		parent, found, err := identityAt(tx.Read(), int64(g.Parent))
		switch {
		case err != nil:
			return err
		case !found || !parent.live(now) || parent.Parent != 0:
			return store.ErrNotFound
		}
		h := handleOf(parent.Name, string(g.Label))
		if _, err := claimable(tx.Read(), ids.Name(h), 0, now); err != nil {
			return err
		}
		if _, err := dropLink(tx, parent.id, string(g.Label)); err != nil {
			return err
		}
		l := linkRow{Expires: now.Add(g.TTL), Label: string(g.Label), Parent: parent.id}
		if !parent.LeaseEnd.IsZero() && parent.LeaseEnd.Before(l.Expires) {
			l.Expires = parent.LeaseEnd
		}
		if err := links.Insert(tx, g.Link[:], &l); err != nil {
			return err
		}
		out = store.Link{Expires: l.Expires, Handle: h}
		return markIdentity(tx, parent.id)
	})
	return out, err
}

func handleOf(parent ids.Name, label string) ids.Handle {
	return ids.Handle(string(parent) + "/" + label)
}

// dropLink deletes parent's unspent link of label, reporting whether one
// stood.
func dropLink(tx *bolttable.Tx, parent int64, label string) (bool, error) {
	var key []byte
	err := links.Scan(tx.Read(), bolttable.Range{}, func(k []byte, v *linkRow) (bool, error) {
		if v.Parent == parent && v.Label == label {
			key = k
			return false, nil
		}
		return true, nil
	})
	if err != nil || key == nil {
		return false, err
	}
	return links.Delete(tx, key)
}

// Register registers r in one write: it answers the session's live
// identity unchanged, takes over a live identity of r.Name bound to
// r.KeyID, or writes a new identity, after emptying the pair from any
// identity that held it.
func (s *Agents) Register(ctx context.Context, r *store.Registration) (store.Registered, error) {
	if r.Link != nil && !servesDelegateLinks {
		return store.Registered{}, store.ErrLeasesPending
	}
	var out store.Registered
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		row, existing, err := registerIn(tx, r)
		if err != nil {
			return err
		}
		out = store.Registered{Identity: identityOf(&row, s.f.live.Epoch()), Existing: existing}
		out.Identity.Names, err = namedOf(tx.Read(), out.Identity.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

func registerIn(tx *bolttable.Tx, r *store.Registration) (row keyed, existing bool, err error) {
	now := nowOf(tx)
	own, owned, err := boundTo(tx.Read(), r.KeyID, r.Session)
	switch {
	case err != nil:
		return keyed{}, false, err
	case owned && own.live(now) && r.Link == nil:
		return own, true, nil
	case owned && own.live(now):
		// A subagent shares its parent's session: its delegate binds no
		// session and acts through grelot as <handle>. A link of another
		// identity than the session's is not spent here.
		if p, perr := linkParent(tx.Read(), r.Link); perr != nil || p != own.id {
			return keyed{}, false, cmp.Or(perr, store.ErrNotFound)
		}
		shared := *r
		shared.Session = ""
		r = &shared
	case owned:
		err = unbind(tx, &own)
		if err != nil {
			return keyed{}, false, err
		}
	}
	if row, err = registered(tx, r, now); err != nil {
		return keyed{}, false, err
	}
	err = setWorkPaths(tx, row.id, row.Paths)
	if err != nil {
		return keyed{}, false, err
	}
	err = putIdentity(tx, &row)
	return row, false, err
}

// putIdentity writes row and names it in tx's change.
func putIdentity(tx *bolttable.Tx, row *keyed) error {
	if err := identities.Put(tx, row.id, &row.identityRow); err != nil {
		return err
	}
	return markIdentity(tx, row.id)
}

// registered is the row r writes: a delegate's from its link, the live
// identity a take-over moves, or a new one, its name claimed.
func registered(tx *bolttable.Tx, r *store.Registration, now time.Time) (keyed, error) {
	if r.Link != nil {
		return delegateOf(tx, r, now)
	}
	held, found, err := nameHolder(tx.Read(), r.Name)
	if err != nil {
		return keyed{}, err
	}
	if found && r.TakeOver && held.live(now) && held.KeyID == r.KeyID && held.Parent == 0 && held.id != int64(userID) {
		held.Session, held.Paths, held.Description, held.Where = r.Session, slices.Clone(r.Paths), r.Description, whereOf(r.Where)
		held.Provider = providerOf(r.Session)
		held.Generation++
		return held, nil
	}
	row, err := newIdentity(tx, now)
	if err != nil {
		return keyed{}, err
	}
	row.Name, row.KeyID, row.Session, row.Paths, row.Description, row.Where = r.Name, r.KeyID, r.Session, slices.Clone(r.Paths), r.Description, whereOf(r.Where)
	row.Provider = providerOf(r.Session)
	err = claimName(tx, r.Name, &row, now)
	return row, err
}

// delegateOf spends r.Link for a new delegate of the link's parent,
// named <parent>/<label>, whose lease is the link's deadline. A link
// that is unknown, past its deadline, or presented by another key than
// its parent's bound key is store.ErrNotFound.
func delegateOf(tx *bolttable.Tx, r *store.Registration, now time.Time) (keyed, error) {
	l, found, err := links.Get(tx.Read(), r.Link[:])
	if err != nil {
		return keyed{}, err
	}
	if !found || !l.Expires.After(now) {
		return keyed{}, store.ErrNotFound
	}
	parent, found, err := identityAt(tx.Read(), l.Parent)
	switch {
	case err != nil:
		return keyed{}, err
	case !found || !parent.live(now) || parent.KeyID != r.KeyID:
		return keyed{}, store.ErrNotFound
	}
	if _, err = links.Delete(tx, r.Link[:]); err != nil {
		return keyed{}, err
	}
	row, err := newIdentity(tx, now)
	if err != nil {
		return keyed{}, err
	}
	row.Name, row.Label, row.Parent = ids.Name(handleOf(parent.Name, l.Label)), l.Label, parent.id
	row.KeyID, row.Session, row.Paths, row.Description = r.KeyID, r.Session, slices.Clone(parent.Paths), r.Description
	row.Provider = providerOf(r.Session)
	row.LeaseEnd = l.Expires
	err = claimName(tx, row.Name, &row, now)
	return row, err
}

// linkParent is the id of the identity whose unspent link hash is, or
// store.ErrNotFound for none.
func linkParent(r *bolttable.ReadTx, hash *store.LinkHash) (int64, error) {
	l, found, err := links.Get(r, hash[:])
	if err == nil && !found {
		err = store.ErrNotFound
	}
	return l.Parent, err
}

// newIdentity allocates a live identity's row with the default lease.
func newIdentity(tx *bolttable.Tx, now time.Time) (keyed, error) {
	id, err := nextID(tx, identities, "identity")
	if err != nil {
		return keyed{}, err
	}
	return keyed{id: id, Created: now, LeaseEnd: now.Add(defaultLease), Generation: 1, Binding: 1}, nil
}

// unbind empties row's session, so the pair it held binds another, and
// retires the delegates that shared that session. A delegate, which is
// never revived, is retired itself: a delegate with no session is always
// one that shares its parent's.
func unbind(tx *bolttable.Tx, row *keyed) error {
	now := nowOf(tx)
	if row.Parent != 0 {
		return retire(tx, row, now, store.FreedSessionEnded)
	}
	ds, err := liveDelegates(tx.Read(), row.id, now)
	if err != nil {
		return err
	}
	for i := range ds {
		if ds[i].Session == "" {
			if rerr := retire(tx, &ds[i], now, store.FreedSessionEnded); rerr != nil {
				return rerr
			}
		}
	}
	row.Session = ""
	return identities.Put(tx, row.id, &row.identityRow)
}

// Identities answers a page of the live and dormant agents, by id.
func (s *Agents) Identities(ctx context.Context, w store.Window) (store.Page[store.Identity], error) {
	var out store.Page[store.Identity]
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		epoch := s.f.live.Epoch()
		var rows []store.Identity
		err := identities.Scan(r, bolttable.Range{}, func(id int64, v *identityRow) (bool, error) {
			if id != int64(userID) {
				rows = append(rows, identityOf(&keyed{identityRow: *v, id: id}, epoch))
			}
			return true, nil
		})
		if err != nil {
			return err
		}
		out, err = paged(s.f, r, w, now, rows, func(i *store.Identity) []byte { return ordkey.AppendInt64(nil, int64(i.ID)) })
		return err
	})
	return out, err
}

// Transfer moves t.ID from t.OldKey to t.NewKey (moveKey) when t.Name is
// its current name and tag and its generation and its key still match;
// every transfer advances the binding revision. A delegate's key moves
// only with its parent's: its own transfer is store.ErrDelegateTransfer.
func (s *Agents) Transfer(ctx context.Context, tag string, t *store.Transfer) (store.Identity, error) {
	var out store.Identity
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		r := tx.Read()
		row, found, err := nameHolder(r, t.Name)
		switch {
		case err != nil:
			return err
		case !found:
			return &store.UnknownNameError{Name: t.Name}
		case row.id != int64(t.ID):
			return store.ErrNameMismatch
		case row.id == int64(userID):
			return &store.UnknownNameError{Name: t.Name}
		case row.Parent != 0:
			return store.ErrDelegateTransfer
		}
		epoch := s.f.live.Epoch()
		if tagOf(epoch, row.Binding) != tag || row.Generation != int64(t.Generation) || row.KeyID != t.OldKey {
			return store.ErrStale
		}
		if merr := moveKey(tx, &row, t.NewKey); merr != nil {
			return merr
		}
		out = identityOf(&row, epoch)
		out.Names, err = namedOf(tx.Read(), out.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

func moveKey(tx *bolttable.Tx, row *keyed, newKey string) error {
	other, held, err := boundTo(tx.Read(), newKey, row.Session)
	if err != nil {
		return err
	}
	if held && other.id != row.id {
		if uerr := unbind(tx, &other); uerr != nil {
			return uerr
		}
	}
	oldKey := row.KeyID
	row.KeyID = newKey
	row.Binding++
	if perr := putIdentity(tx, row); perr != nil {
		return perr
	}
	return moveDelegates(tx, row, oldKey)
}

// moveDelegates moves parent's live delegates that share its session to
// its new key and ends those with their own session on oldKey as a revoke
// would.
func moveDelegates(tx *bolttable.Tx, parent *keyed, oldKey string) error {
	now := nowOf(tx)
	ds, err := liveDelegates(tx.Read(), parent.id, now)
	if err != nil {
		return err
	}
	for i := range ds {
		d := &ds[i]
		switch {
		case d.Session == "":
			d.KeyID = parent.KeyID
			d.Binding++
			err = putIdentity(tx, d)
		case d.KeyID == oldKey && oldKey != parent.KeyID:
			err = retire(tx, d, now, store.FreedParentTransferred)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Revive makes the dormant identity bound to (r.KeyID, r.Session), or with
// r.Name the dormant identity of that name bound to r.KeyID in r.Where's
// environment and of r.Session's provider, live for r.TTL, or the
// default lease, on r.Session. A move
// from another session advances its generation. A delegate is never
// revived. The session's live identity answers unchanged.
func (s *Agents) Revive(ctx context.Context, r *store.Revival) (store.Revived, error) {
	var out store.Revived
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		row, moved, err := reviveIn(tx, r)
		if err != nil {
			return err
		}
		out = store.Revived{Identity: identityOf(&row, s.f.live.Epoch()), Moved: moved}
		if out.Unread, err = countUnread(tx.Read(), row.id); err != nil {
			return err
		}
		out.Identity.Names, err = namedOf(tx.Read(), out.Identity.Identities(), nowOf(tx))
		return err
	})
	return out, err
}

func reviveIn(tx *bolttable.Tx, r *store.Revival) (row keyed, moved bool, err error) {
	now := nowOf(tx)
	own, owned, err := boundTo(tx.Read(), r.KeyID, r.Session)
	switch {
	case err != nil:
		return keyed{}, false, err
	case owned && own.live(now) && (r.Name == "" || r.Name == own.Name):
		return own, false, nil
	}
	if row, err = revived(tx.Read(), r, &own, owned, now); err != nil {
		return keyed{}, false, err
	}
	if moved = row.Session != r.Session; moved {
		if owned {
			err = unbind(tx, &own)
			if err != nil {
				return keyed{}, false, err
			}
		}
		row.Session, row.Provider = r.Session, providerOf(r.Session)
		row.Generation++
	}
	row.Ended = false
	if rerr := renew(tx, &row, now.Add(cmp.Or(r.TTL, defaultLease))); rerr != nil {
		return keyed{}, false, rerr
	}
	if r.Where != nil {
		row.Where = whereOf(r.Where)
	}
	err = putIdentity(tx, &row)
	return row, moved, err
}

// revived is the dormant row r revives.
func revived(rt *bolttable.ReadTx, r *store.Revival, own *keyed, owned bool, now time.Time) (keyed, error) {
	row, found := *own, owned
	if r.Name != "" && (!owned || own.Name != r.Name) {
		var err error
		if row, found, err = nameHolder(rt, r.Name); err != nil {
			return keyed{}, err
		}
		if found && (row.KeyID != r.KeyID || !sameEnvironment(row.Where, r.Where) || row.Provider != providerOf(r.Session)) {
			found = false
		}
	}
	switch {
	case !found || row.Parent != 0:
		return keyed{}, store.ErrNotFound
	case row.live(now):
		return keyed{}, &store.NameHeldError{Name: row.Name, Reason: reasonLive}
	}
	return row, nil
}

// providerOf is the provider a session names, the part before its first
// colon (client.Session writes <provider>:<id>), "" for none.
func providerOf(session string) string {
	p, _, found := strings.Cut(session, ":")
	if !found {
		return ""
	}
	return p
}

// sameEnvironment reports whether a revive by name from sent may move the
// identity recorded at w: both name the same environment.
func sameEnvironment(w *whereRow, sent *store.Where) bool {
	return w != nil && sent != nil && w.Environment != "" && w.Environment == sent.Environment
}

// Me answers who acts for q, in one read: q.ID's row, or else the
// identity bound to (q.KeyID, q.Session), with its state; state none when
// there is no such row.
func (s *Agents) Me(ctx context.Context, q store.MeQuery) (store.Me, error) {
	var out store.Me
	now := s.f.now()
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		var (
			row   keyed
			found bool
			err   error
		)
		if q.ID != 0 {
			row, found, err = identityAt(r, int64(q.ID))
		} else {
			row, found, err = boundTo(r, q.KeyID, q.Session)
		}
		switch {
		case err != nil:
			return err
		case !found:
			out = store.Me{State: store.StateNone}
			return nil
		}
		out, err = meOf(r, &row, s.f.live.Epoch(), now)
		return err
	})
	return out, err
}

// meOf is row's GET /api/me row at now: a dormant identity's row and
// lease end, or a live one's with its delegates and spendable links.
func meOf(r *bolttable.ReadTx, row *keyed, epoch [16]byte, now time.Time) (store.Me, error) {
	id := identityOf(row, epoch)
	out := store.Me{Identity: &id, LeaseEnd: row.LeaseEnd, State: store.StateDormant}
	var err error
	if out.LastRead, err = lastRead(r, row.id); err != nil || !row.live(now) {
		return out, err
	}
	out.State, out.Wake, out.Current = store.StateLive, wakePullOnly, ids.Task(row.CurrentTask)
	if out.Unread, err = countUnread(r, row.id); err != nil {
		return store.Me{}, err
	}
	if out.Reservations, err = heldBy(r, row.id, now); err != nil {
		return store.Me{}, err
	}
	ds, err := liveDelegates(r, row.id, now)
	if err != nil {
		return store.Me{}, err
	}
	for i := range ds {
		out.Delegates = append(out.Delegates, identityOf(&ds[i], epoch))
	}
	out.Links, err = spendableLinks(r, row, now)
	return out, err
}

// Set applies p to the live identity id in one write: a renewal first
// deletes its old-name entries, then a rename keeps the name it leaves as
// one. A delegate's lease never runs past its parent's.
func (s *Agents) Set(ctx context.Context, id ids.Identity, p *store.IdentityPatch) (store.Identity, error) {
	var out store.Identity
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		row, found, err := identityAt(tx.Read(), int64(id))
		switch {
		case err != nil:
			return err
		case !found || !row.live(now):
			return store.ErrNotFound
		}
		if perr := patch(tx, &row, p, now); perr != nil {
			return perr
		}
		if werr := putIdentity(tx, &row); werr != nil {
			return werr
		}
		out = identityOf(&row, s.f.live.Epoch())
		out.Names, err = namedOf(tx.Read(), out.Identities(), now)
		return err
	})
	return out, err
}

func patch(tx *bolttable.Tx, row *keyed, p *store.IdentityPatch, now time.Time) error {
	if !p.Lease.IsZero() {
		if err := renew(tx, row, p.Lease); err != nil {
			return err
		}
	}
	if p.Name != nil && *p.Name != row.Name {
		if row.Parent != 0 || strings.Contains(string(*p.Name), "/") {
			return store.ErrHandleRename
		}
		if err := rename(tx, row, *p.Name, now); err != nil {
			return err
		}
	}
	if p.Description != nil {
		row.Description = *p.Description
	}
	if p.Paths != nil {
		row.Paths = slices.Clone(*p.Paths)
		if err := setWorkPaths(tx, row.id, row.Paths); err != nil {
			return err
		}
	}
	if p.Where != nil {
		row.Where = whereOf(p.Where)
	}
	return nil
}

func renew(tx *bolttable.Tx, row *keyed, until time.Time) error {
	if row.Parent != 0 {
		parent, found, err := identityAt(tx.Read(), row.Parent)
		if err != nil {
			return err
		}
		if found && parent.LeaseEnd.Before(until) {
			until = parent.LeaseEnd
		}
	}
	row.LeaseEnd = until
	return dropOldNames(tx, &row.identityRow)
}

func rename(tx *bolttable.Tx, row *keyed, to ids.Name, now time.Time) error {
	if err := claimName(tx, to, row, now); err != nil {
		return err
	}
	if err := names.Put(tx, string(row.Name), &nameRow{Holder: holderOld, ID: row.id}); err != nil {
		return err
	}
	row.Old = append(row.Old, row.Name)
	row.Name = to
	return nil
}

// Retire retires the live identity id and ends its live delegates, in one
// write, or writes nothing and answers store.ErrHoldsWork while it or one
// of those delegates holds a reservation or owns an open task.
func (s *Agents) Retire(ctx context.Context, id ids.Identity) error {
	return s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		rt := tx.Read()
		row, found, err := identityAt(rt, int64(id))
		switch {
		case err != nil:
			return err
		case !found || !row.live(now):
			return store.ErrNotFound
		}
		ds, err := liveDelegates(rt, row.id, now)
		if err != nil {
			return err
		}
		for _, who := range append([]int64{row.id}, delegateIDs(ds)...) {
			if err := refuseHoldsWork(rt, who, now); err != nil {
				return err
			}
		}
		if err := endDelegates(tx, row.id, now, store.FreedReleased); err != nil {
			return err
		}
		return retire(tx, &row, now, store.FreedReleased)
	})
}

// refuseHoldsWork answers store.ErrHoldsWork while who holds a
// reservation or owns an open task.
func refuseHoldsWork(r *bolttable.ReadTx, who int64, now time.Time) error {
	hs, err := heldBy(r, who, now)
	if err != nil {
		return err
	}
	owned, err := ownedOpen(r, who)
	if err != nil {
		return err
	}
	if len(hs) > 0 || len(owned) > 0 {
		return store.ErrHoldsWork
	}
	return nil
}

// liveDelegates is parent's live delegates.
func liveDelegates(r *bolttable.ReadTx, parent int64, now time.Time) ([]keyed, error) {
	var ds []keyed
	err := identities.Scan(r, bolttable.Range{}, func(id int64, v *identityRow) (bool, error) {
		if v.Parent == parent && v.live(now) {
			ds = append(ds, keyed{identityRow: *v, id: id})
		}
		return true, nil
	})
	return ds, err
}

func delegateIDs(ds []keyed) []int64 {
	out := make([]int64, len(ds))
	for i := range ds {
		out[i] = ds[i].id
	}
	return out
}

// endDelegates retires parent's live delegates, freeing their holds for
// reason, and deletes its unspent links.
func endDelegates(tx *bolttable.Tx, parent int64, now time.Time, reason store.FreedReason) error {
	ds, err := liveDelegates(tx.Read(), parent, now)
	if err != nil {
		return err
	}
	for i := range ds {
		err = retire(tx, &ds[i], now, reason)
		if err != nil {
			return err
		}
	}
	var spent [][]byte
	err = links.Scan(tx.Read(), bolttable.Range{}, func(k []byte, v *linkRow) (bool, error) {
		if v.Parent == parent {
			spent = append(spent, k)
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range spent {
		if _, err = links.Delete(tx, k); err != nil {
			return err
		}
	}
	return nil
}

// retire replaces row with its tombstone: the row and its session pair
// go, its name is held as retired, its old-name entries, subscriptions and
// follow hints are deleted, each open task it owned is freed for reason
// with its unowned post, and each reservation it held is freed for
// reason, one past its deadline as expired at that deadline.
func retire(tx *bolttable.Tx, row *keyed, now time.Time, reason store.FreedReason) error {
	if err := freeTasks(tx, row.id, reason); err != nil {
		return err
	}
	if err := freeAll(tx, row.id, now, reason); err != nil {
		return err
	}
	if err := dropRows(tx, row.id); err != nil {
		return err
	}
	if _, err := acks.Delete(tx, row.id); err != nil {
		return err
	}
	if err := dropNotices(tx, &bolttable.Range{Prefix: ordkey.AppendInt64(nil, row.id)}); err != nil {
		return err
	}
	if err := dropOldNames(tx, &row.identityRow); err != nil {
		return err
	}
	if _, err := identities.Delete(tx, row.id); err != nil {
		return err
	}
	if err := retired.Insert(tx, row.id, &tombstoneRow{Retired: now, Name: row.Name, Cause: reason}); err != nil {
		return err
	}
	if err := names.Put(tx, string(row.Name), &nameRow{Holder: holderRetired, ID: row.id}); err != nil {
		return err
	}
	return markIdentity(tx, row.id)
}

// Revoke deletes parent's unspent link of label and retires every live
// delegate of label, in one write that also reads the ended delegates'
// names.
func (s *Agents) Revoke(ctx context.Context, parent ids.Identity, label ids.Name) (store.Revoked, error) {
	var out store.Revoked
	err := s.f.update(ctx, func(tx *bolttable.Tx) error {
		now := nowOf(tx)
		dropped, err := dropLink(tx, int64(parent), string(label))
		if err != nil {
			return err
		}
		out = store.Revoked{Link: dropped}
		var ds []keyed
		err = identities.Scan(tx.Read(), bolttable.Range{}, func(id int64, v *identityRow) (bool, error) {
			if v.Parent == int64(parent) && v.Label == string(label) && v.live(now) {
				ds = append(ds, keyed{identityRow: *v, id: id})
			}
			return true, nil
		})
		if err != nil {
			return err
		}
		for i := range ds {
			err = retire(tx, &ds[i], now, store.FreedDelegateRevoked)
			if err != nil {
				return err
			}
			out.Ended = append(out.Ended, ids.Identity(ds[i].id))
		}
		out.Names, err = namedOf(tx.Read(), out.Ended, now)
		return err
	})
	return out, err
}
