package product

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Every sequence of up to three identity changes over a parent P and its
// delegate D on keys A and B runs on a fresh file, after three calls were
// admitted: P's own session, D's, and P's session acting as D. Each call
// is then read as a held wait (Unread) and a held me.get (Me), and an
// independent model decides whether it still acts. A build that serves no
// leases runs P's operations and P's own call only.
func TestAHeldCallEndsWhenItsAuthorityChainChanges(t *testing.T) {
	ops := chainOps()
	for _, seq := range sequences(len(ops), 3) {
		names := make([]string, len(seq))
		for i, o := range seq {
			names[i] = ops[o].name
		}
		label := strings.Join(names, ", ")
		if label == "" {
			label = "no operation"
		}
		t.Run(label, func(t *testing.T) {
			c := newChainCase(t)
			calls := c.admit(t)
			for _, o := range seq {
				ops[o].run(c, t)
			}
			for i := range calls {
				calls[i].check(t, c)
			}
		})
	}
}

// A held call ends with a lease: D's calls end at D's lease end (its
// link's 30 minutes) while P's own call acts on, and P's at P's; a revive
// on P's own session keeps its generation, so P's call admitted before
// the lease ended acts again, while a delegate is never revived.
func TestAHeldCallEndsAtALeaseEnd(t *testing.T) {
	c := newChainCase(t)
	calls := c.admit(t)
	check := func() {
		t.Helper()
		for i := range calls {
			calls[i].check(t, c)
		}
	}
	c.tf.clock.advance(31 * time.Minute)
	c.d.ended = true
	check()
	c.tf.clock.advance(30 * time.Minute)
	c.p.ended = true
	check()
	if _, err := c.tf.Agents().Revive(t.Context(), &store.Revival{KeyID: chainKeyA, Session: chainSession}); err != nil {
		t.Fatalf("revive of P on its own session: %v", err)
	}
	c.p.ended = false
	check()
}

// A delegate's handle given to a new delegate ends a Grelot-As call
// admitted under the first one, though the new one is at the first one's
// revisions: D renamed and then revoked frees its first handle, and a new
// link of the same label registers it, so only the identity id differs.
func TestAHeldCallEndsWhenItsHandleIsReissued(t *testing.T) {
	if !servesLeases {
		t.Skip("this build serves no leases, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	c := newChainCase(t)
	calls := c.admit(t)
	c.rename(t, &c.d)
	c.revoke(t)
	if _, err := c.tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s2"), Parent: c.p.id}); err != nil {
		t.Fatal(err)
	}
	again, err := c.tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s2")), KeyID: chainKeyA, Session: "s-sub2"})
	if err != nil || again.Identity.Name != chainAs || again.Identity.ID == c.d.id {
		t.Fatalf("the second delegate registered %+v, %v; want a new identity holding %s", again, err, chainAs)
	}
	as := &calls[len(calls)-1]
	b, err := c.tf.Identities().Act(t.Context(), as.query)
	if err != nil || b.ID != again.Identity.ID || b.Acts != as.bound.Acts || b.Session != as.bound.Session {
		t.Fatalf("%s now acts as %+v, %v; want the second delegate at the first one's revisions %+v", as.name, b, err, as.bound)
	}
	for i := range calls {
		calls[i].check(t, c)
	}
}

func sequences(n, most int) [][]int {
	out := [][]int{{}}
	last := out
	for range most {
		var next [][]int
		for _, s := range last {
			for o := range n {
				next = append(next, append(append([]int(nil), s...), o))
			}
		}
		out = append(out, next...)
		last = next
	}
	return out
}

const (
	chainKeyA, chainKeyB = "k1", "k2"
	chainSession         = "s-ada"
	chainSessionB        = "s-ada2"
	chainSub             = "s-sub"
	chainAs              = "ada/review"
)

// chainRow models one identity row; moved means its generation or binding
// revision changed since the calls were admitted.
type chainRow struct {
	name, other  ids.Name
	key, session string
	id           ids.Identity
	moved, ended bool
}

func (r *chainRow) holds() bool { return !r.ended && !r.moved }

// claimed means another identity holds P's admitted pair (key A, s-ada).
type chainCase struct {
	tf      *testFile
	p, d    chainRow
	claims  int
	claimed bool
}

func newChainCase(t *testing.T) *chainCase {
	t.Helper()
	tf := newFile(t, nil)
	p := register(t, tf, chainKeyA, chainSession, "ada")
	c := &chainCase{tf: tf, p: chainRow{id: p.ID, name: "ada", other: "ada2", key: chainKeyA, session: chainSession}}
	if !servesLeases {
		c.d.ended = true
		return c
	}
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s1"), Parent: p.ID}); err != nil {
		t.Fatal(err)
	}
	d, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: chainKeyA, Session: chainSub})
	if err != nil || d.Identity.Name != chainAs {
		t.Fatalf("the delegate registered %+v, %v", d, err)
	}
	c.d = chainRow{id: d.Identity.ID, name: chainAs, other: "ada/other", key: chainKeyA, session: chainSub}
	return c
}

type chainOp struct {
	run      func(c *chainCase, t *testing.T)
	name     string
	delegate bool
}

// chainOps are the operations a sequence picks from. A transfer to the
// key a row is on (a re-key) advances its binding revision like any
// transfer; a take-over (P only: a delegate is never taken over) advances
// its generation; the claim registers another identity on P's admitted
// pair once P has left it. A build that serves no leases runs only the
// operations on P.
func chainOps() []chainOp {
	all := []chainOp{
		{name: "transfer P to A", run: func(c *chainCase, t *testing.T) { c.transfer(t, &c.p, chainKeyA) }},
		{name: "transfer P to B", run: func(c *chainCase, t *testing.T) { c.transfer(t, &c.p, chainKeyB) }},
		{name: "transfer D to A", run: func(c *chainCase, t *testing.T) { c.transfer(t, &c.d, chainKeyA) }, delegate: true},
		{name: "transfer D to B", run: func(c *chainCase, t *testing.T) { c.transfer(t, &c.d, chainKeyB) }, delegate: true},
		{name: "rename P", run: func(c *chainCase, t *testing.T) { c.rename(t, &c.p) }},
		{name: "rename D", run: func(c *chainCase, t *testing.T) { c.rename(t, &c.d) }, delegate: true},
		{name: "take over P", run: (*chainCase).takeOver},
		{name: "revoke D", run: (*chainCase).revoke, delegate: true},
		{name: "retire P", run: (*chainCase).retire},
		{name: "claim P's pair", run: (*chainCase).claim},
	}
	if servesLeases {
		return all
	}
	return slices.DeleteFunc(all, func(o chainOp) bool { return o.delegate })
}

func listed(t *testing.T, tf *testFile, id ids.Identity) store.Identity {
	t.Helper()
	page, err := tf.Agents().Identities(t.Context(), store.Window{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for i := range page.Rows {
		if page.Rows[i].ID == id {
			return page.Rows[i]
		}
	}
	t.Fatalf("identity %d is not listed", id)
	return store.Identity{}
}

func (c *chainCase) transfer(t *testing.T, x *chainRow, key string) {
	t.Helper()
	if x.ended {
		return
	}
	cur := listed(t, c.tf, x.id)
	if _, err := c.tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: cur.Name, ID: x.id, Generation: cur.Generation, OldKey: cur.KeyID, NewKey: key}); err != nil {
		t.Fatalf("transfer of %s to %s: %v", x.name, key, err)
	}
	if x == &c.p && key == chainKeyA && x.session == chainSession {
		// The transfer empties the pair from the claimer.
		c.claimed = false
	}
	x.key, x.moved = key, true
}

func (c *chainCase) rename(t *testing.T, x *chainRow) {
	t.Helper()
	if x.ended {
		return
	}
	to := x.other
	if _, err := c.tf.Agents().Set(t.Context(), x.id, &store.IdentityPatch{Name: &to}); err != nil {
		t.Fatalf("rename of %s to %s: %v", x.name, to, err)
	}
	x.name, x.other = to, x.name
}

// A take-over onto the pair the claimer holds answers the claimer
// unchanged.
func (c *chainCase) takeOver(t *testing.T) {
	t.Helper()
	if c.p.ended {
		return
	}
	to := chainSession
	if c.p.session == chainSession {
		to = chainSessionB
	}
	got, err := c.tf.Agents().Register(t.Context(), &store.Registration{Name: c.p.name, KeyID: c.p.key, Session: to, TakeOver: true, Where: &testWhere})
	held := c.claimed && c.p.key == chainKeyA && to == chainSession
	switch {
	case err != nil:
		t.Fatalf("take-over of %s onto %s: %v", c.p.name, to, err)
	case held != (got.Identity.ID != c.p.id):
		t.Fatalf("take-over of %s onto %s answered %d; the claimer holds that pair: %v", c.p.name, to, got.Identity.ID, held)
	case !held:
		c.p.session, c.p.moved = to, true
	}
}

func (c *chainCase) revoke(t *testing.T) {
	t.Helper()
	if c.d.ended {
		return
	}
	got, err := c.tf.Agents().Revoke(t.Context(), c.p.id, "review")
	if err != nil || len(got.Ended) != 1 || got.Ended[0] != c.d.id {
		t.Fatalf("revoke answered %+v, %v; want the delegate ended", got, err)
	}
	c.d.ended = true
}

func (c *chainCase) retire(t *testing.T) {
	t.Helper()
	if c.p.ended {
		return
	}
	if err := c.tf.Agents().Retire(t.Context(), c.p.id); err != nil {
		t.Fatalf("retire of %s: %v", c.p.name, err)
	}
	c.p.ended, c.d.ended = true, true
}

// claim registers a new identity from P's admitted pair, which answers P
// unchanged while P holds the pair. Another identity on that pair at the
// first revision P had shows a call compares the identity id too.
func (c *chainCase) claim(t *testing.T) {
	t.Helper()
	c.claims++
	got, err := c.tf.Agents().Register(t.Context(), &store.Registration{Name: ids.Name(fmt.Sprintf("zed%d", c.claims)), KeyID: chainKeyA, Session: chainSession, Where: &testWhere})
	held := !c.p.ended && c.p.key == chainKeyA && c.p.session == chainSession
	switch {
	case err != nil:
		t.Fatalf("a register from P's admitted pair: %v", err)
	case held && got.Identity.ID != c.p.id, !held && (got.Identity.ID == c.p.id || got.Identity.ID == c.d.id):
		t.Fatalf("a register from P's admitted pair answered %d; P holds that pair: %v", got.Identity.ID, held)
	case !held:
		c.claimed = true
	}
}

type chainCall struct {
	ctx      context.Context
	acts     func(c *chainCase) bool
	name     string
	query    store.ActQuery
	bound    store.Bound
	id       ids.Identity
	delegate bool
}

func (c *chainCase) admit(t *testing.T) []chainCall {
	t.Helper()
	calls := []chainCall{
		{
			name: "P's own session", query: store.ActQuery{Key: true, KeyID: chainKeyA, Session: chainSession}, id: c.p.id,
			acts: func(c *chainCase) bool { return c.p.holds() },
		},
		{
			name: "D's own session", query: store.ActQuery{Key: true, KeyID: chainKeyA, Session: chainSub}, id: c.d.id, delegate: true,
			acts: func(c *chainCase) bool { return c.d.holds() },
		},
		{
			name: "P's session as D", query: store.ActQuery{Key: true, KeyID: chainKeyA, Session: chainSession, As: chainAs}, id: c.d.id, delegate: true,
			acts: func(c *chainCase) bool { return c.p.holds() && c.d.holds() && c.d.name == chainAs },
		},
	}
	if !servesLeases {
		calls = slices.DeleteFunc(calls, func(call chainCall) bool { return call.delegate })
	}
	for i := range calls {
		b, err := c.tf.Identities().Act(t.Context(), calls[i].query)
		if err != nil || b.ID != calls[i].id {
			t.Fatalf("%s is admitted as %d, %v; want %d", calls[i].name, b.ID, err, calls[i].id)
		}
		calls[i].bound = b
		calls[i].ctx = store.WithActing(t.Context(), &store.Acting{Query: calls[i].query, Bound: b})
	}
	return calls
}

func (call *chainCall) check(t *testing.T, c *chainCase) {
	t.Helper()
	want := call.acts(c)
	_, uerr := c.tf.Messages().Unread(call.ctx, call.id)
	_, merr := c.tf.Agents().Me(call.ctx, store.MeQuery{ID: call.id})
	for _, r := range []struct {
		err  error
		what string
	}{{uerr, "held wait's read"}, {merr, "held me.get"}} {
		switch {
		case want && r.err != nil:
			t.Errorf("%s: the %s answered %v, want it to act (the model's chain holds)", call.name, r.what, r.err)
		case !want && !errors.Is(r.err, store.ErrNotFound):
			t.Errorf("%s: the %s answered %v, want ErrNotFound (the model's chain no longer holds)", call.name, r.what, r.err)
		}
	}
}
