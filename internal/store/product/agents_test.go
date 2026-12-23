package product

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

func TestRegisterAnswersTheLiveIdentityUnchanged(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Name: "other", KeyID: "k1", Session: "s1", Where: &testWhere})
	if err != nil || !got.Existing || got.Identity.ID != ada.ID || got.Identity.Name != "ada" {
		t.Errorf("a second register from the session answered %+v, %v; want ada unchanged", got, err)
	}
	if got := heldAs(t, tf, "other"); got != "" {
		t.Errorf("the unchanged answer claimed the name it was sent: %q", got)
	}
}

func TestRegisterOverADormantIdentityOfTheSession(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	tf.clock.advance(defaultLease)
	bea := register(t, tf, "k1", "s1", "bea")
	if id, err := act(t, tf, "k1", "s1"); err != nil || id != bea.ID {
		t.Errorf("the session acts as %d, %v; want the new %d", id, err, bea.ID)
	}
	_, err := tf.Agents().Revive(t.Context(), &store.Revival{Name: "ada", KeyID: "k1", Session: "s2", Where: &testWhere})
	if err != nil {
		t.Errorf("the dormant identity left unbound does not revive by name: %v", err)
	}
	if id, _ := act(t, tf, "k1", "s2"); id != ada.ID {
		t.Errorf("the revived identity acts as %d, want %d", id, ada.ID)
	}
}

func TestTakeOver(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	take := func(key, session string) (store.Registered, error) {
		return tf.Agents().Register(t.Context(), &store.Registration{Name: "ada", KeyID: key, Session: session, TakeOver: true, Where: &testWhere, Description: "moved"})
	}
	t.Run("another key cannot", func(t *testing.T) {
		_, err := take("k2", "s2")
		if held, ok := errors.AsType[*store.NameHeldError](err); !ok || held.Reason != reasonLive {
			t.Errorf("answered %v, want name_held live", err)
		}
	})
	t.Run("without take-over the name is held", func(t *testing.T) {
		_, err := tf.Agents().Register(t.Context(), &store.Registration{Name: "ada", KeyID: "k1", Session: "s2", Where: &testWhere})
		if held, ok := errors.AsType[*store.NameHeldError](err); !ok || held.Reason != reasonLive {
			t.Errorf("answered %v, want name_held live", err)
		}
	})
	t.Run("the bound key moves it to the new session", func(t *testing.T) {
		got, err := take("k1", "s2")
		if err != nil || got.Existing || got.Identity.ID != ada.ID || got.Identity.Generation != ada.Generation+1 || got.Identity.Description != "moved" {
			t.Fatalf("answered %+v, %v; want ada moved with its generation advanced", got, err)
		}
		if _, err := act(t, tf, "k1", "s1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the old session still acts: %v", err)
		}
		if id, err := act(t, tf, "k1", "s2"); err != nil || id != ada.ID {
			t.Errorf("the new session acts as %d, %v", id, err)
		}
	})
}

func TestReviveOwnDormantIdentity(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	tf.clock.advance(defaultLease)
	if _, err := act(t, tf, "k1", "s1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a dormant identity acts: %v", err)
	}
	me, err := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if err != nil || me.State != store.StateDormant || me.Identity == nil || me.Identity.ID != ada.ID {
		t.Fatalf("Me of the dormant identity = %+v, %v", me, err)
	}
	got, err := tf.Agents().Revive(t.Context(), &store.Revival{KeyID: "k1", Session: "s1", TTL: 2 * time.Hour})
	if err != nil || got.Moved || got.Identity.ID != ada.ID || got.Identity.Generation != ada.Generation {
		t.Fatalf("Revive = %+v, %v; want ada, not moved, same generation", got, err)
	}
	if id, err := act(t, tf, "k1", "s1"); err != nil || id != ada.ID {
		t.Errorf("the revived identity acts as %d, %v", id, err)
	}
	me, _ = tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if want := tf.now().Add(2 * time.Hour); me.State != store.StateLive || !me.LeaseEnd.Equal(want) {
		t.Errorf("after the revive Me = %s until %v, want live until %v", me.State, me.LeaseEnd, want)
	}
	t.Run("a revive of the live identity answers it unchanged", func(t *testing.T) {
		again, err := tf.Agents().Revive(t.Context(), &store.Revival{KeyID: "k1", Session: "s1"})
		if err != nil || again.Moved || again.Identity.ID != ada.ID {
			t.Errorf("answered %+v, %v", again, err)
		}
		me, _ := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
		if !me.LeaseEnd.Equal(tf.now().Add(2 * time.Hour)) {
			t.Errorf("the unchanged answer moved the lease to %v", me.LeaseEnd)
		}
	})
}

func TestReviveByName(t *testing.T) {
	setup := func(t *testing.T) (*testFile, store.Identity) {
		tf := newFile(t, nil)
		ada := register(t, tf, "k1", "s1", "ada")
		tf.clock.advance(defaultLease)
		return tf, ada
	}
	revive := func(tf *testFile, key, session string, where *store.Where) (store.Revived, error) {
		return tf.Agents().Revive(t.Context(), &store.Revival{Name: "ada", KeyID: key, Session: session, Where: where})
	}
	t.Run("moves it to the session", func(t *testing.T) {
		tf, ada := setup(t)
		got, err := revive(tf, "k1", "s2", &testWhere)
		if err != nil || !got.Moved || got.Identity.ID != ada.ID || got.Identity.Generation != ada.Generation+1 {
			t.Fatalf("answered %+v, %v; want ada moved with its generation advanced", got, err)
		}
		if id, err := act(t, tf, "k1", "s2"); err != nil || id != ada.ID {
			t.Errorf("the new session acts as %d, %v", id, err)
		}
		if _, err := act(t, tf, "k1", "s1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the old session still acts: %v", err)
		}
	})
	for _, c := range []struct {
		name, key string
		where     *store.Where
	}{
		{"another key finds none", "k2", &testWhere},
		{"another environment finds none", "k1", &store.Where{Environment: "env2"}},
		{"an unknown environment finds none", "k1", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf, _ := setup(t)
			if _, err := revive(tf, c.key, "s2", c.where); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("answered %v, want ErrNotFound", err)
			}
		})
	}
	t.Run("another provider finds none", func(t *testing.T) {
		tf, _ := setup(t)
		if _, err := revive(tf, "k1", "other:s2", &testWhere); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("answered %v, want ErrNotFound", err)
		}
	})
	t.Run("a live identity's name is held", func(t *testing.T) {
		tf := newFile(t, nil)
		register(t, tf, "k1", "s1", "ada")
		_, err := revive(tf, "k1", "s2", &testWhere)
		if held, ok := errors.AsType[*store.NameHeldError](err); !ok || held.Reason != reasonLive {
			t.Errorf("answered %v, want name_held live", err)
		}
	})
	t.Run("a session with no identity and no name finds none", func(t *testing.T) {
		tf, _ := setup(t)
		_, err := tf.Agents().Revive(t.Context(), &store.Revival{KeyID: "k1", Session: "s-none"})
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("answered %v, want ErrNotFound", err)
		}
	})
}

func TestRenewAndSet(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	paths := []ids.WorkPath{"/workspace/a", "/workspace/b"}
	desc := "reviewing"
	got, err := tf.Agents().Set(t.Context(), ada.ID, &store.IdentityPatch{Description: &desc, Paths: &paths, Lease: tf.now().Add(6 * time.Hour)})
	if err != nil || got.Description != desc || !slices.Equal(got.Paths, paths) {
		t.Fatalf("Set = %+v, %v", got, err)
	}
	tf.clock.advance(5 * time.Hour)
	if id, err := act(t, tf, "k1", "s1"); err != nil || id != ada.ID {
		t.Errorf("five hours into a six-hour renewal the identity acts as %d, %v", id, err)
	}
	tf.clock.advance(time.Hour)
	if _, err := tf.Agents().Set(t.Context(), ada.ID, &store.IdentityPatch{Description: &desc}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a set on a dormant identity answered %v, want ErrNotFound", err)
	}
}

func TestTransfer(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	tr := func(tag string, gen ids.Generation, id ids.Identity) (store.Identity, error) {
		return tf.Agents().Transfer(t.Context(), tag, &store.Transfer{Name: "ada", ID: id, Generation: gen, OldKey: "k1", NewKey: "k2"})
	}
	if _, err := tr(ada.Tag, ada.Generation, ada.ID+1); !errors.Is(err, store.ErrNameMismatch) {
		t.Errorf("a transfer naming another id answered %v, want ErrNameMismatch", err)
	}
	if _, err := tr(ada.Tag, ada.Generation+1, ada.ID); !errors.Is(err, store.ErrStale) {
		t.Errorf("a transfer of another generation answered %v, want ErrStale", err)
	}
	got, err := tr(ada.Tag, ada.Generation, ada.ID)
	if err != nil || got.KeyID != "k2" || got.Tag == ada.Tag {
		t.Fatalf("Transfer = %+v, %v; want key k2 under a new tag", got, err)
	}
	if id, err := act(t, tf, "k2", "s1"); err != nil || id != ada.ID {
		t.Errorf("the new key acts as %d, %v", id, err)
	}
	if _, err := act(t, tf, "k1", "s1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the old key still acts: %v", err)
	}
	if _, err := tf.Agents().Transfer(t.Context(), ada.Tag, &store.Transfer{Name: "ada", ID: ada.ID, Generation: ada.Generation, OldKey: "k2", NewKey: "k1"}); !errors.Is(err, store.ErrStale) {
		t.Errorf("a transfer with the spent tag answered %v, want ErrStale", err)
	}
}

func TestIdentitiesList(t *testing.T) {
	tf := newFile(t, nil)
	var want []ids.Identity
	for i, n := range []ids.Name{"ada", "bob", "cyd"} {
		want = append(want, register(t, tf, "k1", "s"+string(rune('1'+i)), n).ID)
	}
	first, err := tf.Agents().Identities(t.Context(), store.Window{Limit: 2, As: userID})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(first.Rows); !slices.Equal(got, want[:2]) || first.Total != 3 || first.Offset != 0 || first.Next == nil || first.Prev != nil {
		t.Fatalf("the first page holds %v (total %d, next %x, prev %x), want %v of 3 and no @user", got, first.Total, first.Next, first.Prev, want[:2])
	}
	second, err := tf.Agents().Identities(t.Context(), store.Window{After: first.Next, Limit: 2, As: userID})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(second.Rows); !slices.Equal(got, want[2:]) || second.Offset != 2 || second.Next != nil {
		t.Errorf("the second page holds %v (offset %d), want %v and no next", got, second.Offset, want[2:])
	}
	back, err := tf.Agents().Identities(t.Context(), store.Window{After: second.Prev, Back: true, Limit: 1, As: userID})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(back.Rows); !slices.Equal(got, want[1:2]) {
		t.Errorf("the page before %d holds %v, want %v", want[2], got, want[1:2])
	}
}

func idsOf(rows []store.Identity) []ids.Identity {
	out := make([]ids.Identity, len(rows))
	for i := range rows {
		out[i] = rows[i].ID
	}
	return out
}

func TestMeOfNoIdentity(t *testing.T) {
	tf := newFile(t, nil)
	me, err := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if err != nil || me.State != store.StateNone || me.Identity != nil {
		t.Errorf("Me = %+v, %v; want state none", me, err)
	}
	me, err = tf.Agents().Me(t.Context(), store.MeQuery{ID: userID})
	if err != nil || me.State != store.StateLive || me.Identity == nil || me.Identity.Name != userName || !me.LeaseEnd.IsZero() {
		t.Errorf("Me(@user) = %+v, %v; want @user live with no lease", me, err)
	}
}

func TestDelegateLinks(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	grant := &store.Grant{Label: "review", TTL: 10 * time.Minute, Link: store.HashLink("secret"), Parent: ada.ID}
	spend := func(key, session string) (store.Registered, error) {
		return tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("secret")), KeyID: key, Session: session, Description: "sub"})
	}
	if !servesDelegateLinks {
		if _, err := tf.Agents().Delegate(t.Context(), grant); !errors.Is(err, store.ErrDelegateLinksUnserved) {
			t.Errorf("a grant answered %v, want ErrDelegateLinksUnserved", err)
		}
		if _, err := spend("k1", "s-sub"); !errors.Is(err, store.ErrDelegateLinksUnserved) {
			t.Errorf("a link's spend answered %v, want ErrDelegateLinksUnserved", err)
		}
		register(t, tf, "k1", "s-plain", "plain")
		return
	}
	link, err := tf.Agents().Delegate(t.Context(), grant)
	if err != nil || link.Handle != "ada/review" || !link.Expires.Equal(tf.now().Add(10*time.Minute)) {
		t.Fatalf("Delegate = %+v, %v", link, err)
	}
	me, _ := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s-ada"})
	if len(me.Links) != 1 || me.Links[0].Handle != "ada/review" {
		t.Errorf("Me lists links %+v, want the unspent ada/review", me.Links)
	}
	if _, err := spend("k2", "s-sub"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a spend by another key answered %v, want ErrNotFound", err)
	}
	sub, err := spend("k1", "s-sub")
	if err != nil || sub.Identity.Name != "ada/review" || sub.Identity.Parent != ada.ID {
		t.Fatalf("the spend registered %+v, %v; want ada/review under ada", sub, err)
	}
	if got := sub.Identity.Names[ada.ID]; got.Name != "ada" || !got.Registered {
		t.Errorf("the spend answered its parent as %+v, want ada, read in the write", got)
	}
	if _, err := spend("k1", "s-sub2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a second spend answered %v, want ErrNotFound", err)
	}
	t.Run("the parent's session acts as it through As", func(t *testing.T) {
		b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", Key: true, As: "ada/review"})
		if err != nil || b.ID != sub.Identity.ID {
			t.Errorf("As ada/review acts as %d, %v; want %d", b.ID, err, sub.Identity.ID)
		}
		register(t, tf, "k1", "s-bob", "bob")
		if _, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-bob", Key: true, As: "ada/review"}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another identity's As answered %v, want ErrNotFound", err)
		}
	})
	me, _ = tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s-ada"})
	if len(me.Delegates) != 1 || me.Delegates[0].ID != sub.Identity.ID || len(me.Links) != 0 {
		t.Errorf("Me lists delegates %+v and links %+v, want the delegate and no link", me.Delegates, me.Links)
	}
	t.Run("a delegate's renewal stops at its parent's lease", func(t *testing.T) {
		renewFor(t, tf, sub.Identity.ID, 24*time.Hour)
		tf.clock.advance(defaultLease)
		if _, err := act(t, tf, "k1", "s-sub"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the delegate outlived its parent's lease: %v", err)
		}
	})
}

// A parent's transfer moves the delegate sharing its session to the new
// key under a new binding revision and ends the ones with their own
// session on the old key as parent_transferred, whether they held work or
// not; the spare link stays, spendable by the new key only. After it the
// gate names only handles the new key can use.
func TestATransferMovesOrEndsTheParentsDelegates(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	spend := func(label, secret, key, session string) store.Registered {
		t.Helper()
		got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(secret)), KeyID: key, Session: session})
		if err != nil {
			t.Fatalf("spending the %s link from (%s, %s): %v", label, key, session, err)
		}
		return got
	}
	for _, l := range []struct{ label, secret string }{{"review", "s1"}, {"audit", "s2"}, {"spare", "s3"}, {"idle", "s5"}} {
		if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: ids.Name(l.label), TTL: 30 * time.Minute, Link: store.HashLink(l.secret), Parent: ada.ID}); err != nil {
			t.Fatal(err)
		}
	}
	shared := spend("review", "s1", "k1", "s-ada").Identity
	own := spend("audit", "s2", "k1", "s-own").Identity
	idle := spend("idle", "s5", "k1", "s-idle").Identity
	as := store.ActQuery{KeyID: "k1", Session: "s-ada", As: string(shared.Name), Key: true}
	before, err := tf.Identities().Act(t.Context(), as)
	if err != nil || before.ID != shared.ID {
		t.Fatalf("the parent's Grelot-As answered %+v, %v; want the shared delegate", before, err)
	}
	if _, err := reserve(t, tf, own.ID, "/workspace/own"); err != nil {
		t.Fatal(err)
	}
	cur := listed(t, tf, ada.ID)
	if _, err := tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: "ada", ID: ada.ID, Generation: cur.Generation, OldKey: "k1", NewKey: "k2"}); err != nil {
		t.Fatal(err)
	}
	as.KeyID = "k2"
	after, err := tf.Identities().Act(t.Context(), as)
	if err != nil || after.ID != shared.ID || after.Acts.Binding != before.Acts.Binding+1 {
		t.Errorf("the new key's Grelot-As answered %+v, %v; want the shared delegate one binding revision on from %+v", after, err, before)
	}
	for _, q := range []struct{ key, session, as string }{{"k1", "s-own", ""}, {"k1", "s-ada", ""}, {"k1", "s-ada", string(shared.Name)}, {"k2", "s-ada", string(own.Name)}} {
		if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: q.key, Session: q.session, As: q.as, Key: true}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("(%s, %s) as %q answered %+v, %v; want ErrNotFound", q.key, q.session, q.as, b, err)
		}
	}
	named, err := tf.Identities().Names(t.Context(), []ids.Identity{own.ID, idle.ID, shared.ID})
	if err != nil || named[own.ID].Name != own.Name || named[own.ID].Registered || !named[shared.ID].Registered {
		t.Errorf("after the transfer the delegates read %+v, %v; want the own-session one's tombstone and the shared one registered", named, err)
	}
	if named[idle.ID] != (store.Named{Name: idle.Name, Retired: store.FreedParentTransferred}) {
		t.Errorf("the own-session delegate that held nothing reads %+v, want its tombstone as %s", named[idle.ID], store.FreedParentTransferred)
	}
	held, err := tf.Reservations().OnPath(t.Context(), "/workspace/own", store.Window{Limit: 10})
	if err != nil || len(held.Held.Rows) != 0 || len(held.Released) != 1 || held.Released[0].Reason != store.FreedParentTransferred {
		t.Errorf("the ended delegate's reservation reads %+v, %v; want it freed as %s", held, err, store.FreedParentTransferred)
	}
	_, err = tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k2", Session: "s-ada", Key: true})
	var gated *store.DelegatesError
	if !errors.As(err, &gated) || !slices.Equal(gated.Handles, []ids.Handle{ids.Handle(shared.Name), "ada/spare"}) {
		t.Errorf("the gate after the transfer answered %v; want the shared delegate and the spare link", err)
	}
	if _, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s3")), KeyID: "k1", Session: "s-late"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the old key spending the spare link answered %v, want ErrNotFound", err)
	}
	if got := spend("spare", "s3", "k2", "s-late").Identity; got.Name != "ada/spare" || got.KeyID != "k2" {
		t.Errorf("the new key spending the spare link registered %+v, want ada/spare on k2", got)
	}
	if cause := retiredCause(t, tf, own.ID); cause != store.FreedParentTransferred || named[own.ID].Retired != cause {
		t.Errorf("the ended delegate's tombstone names %q and reads %+v, want %s in both", cause, named[own.ID], store.FreedParentTransferred)
	}
}

// A delegate whose own pair another identity takes, by a transfer or a
// named revive, is retired as session_ended, so no delegate is left
// without a session it did not share with its parent.
func TestADisplacedDelegateEnds(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	for _, c := range []struct {
		take func(t *testing.T, tf *testFile) ids.Identity
		name string
	}{
		{name: "a transfer onto its pair", take: func(t *testing.T, tf *testFile) ids.Identity {
			yan := register(t, tf, "k9", "s-audit", "yan")
			if _, err := tf.Agents().Transfer(t.Context(), yan.Tag, &store.Transfer{Name: "yan", ID: yan.ID, Generation: yan.Generation, OldKey: "k9", NewKey: "k1"}); err != nil {
				t.Fatal(err)
			}
			return yan.ID
		}},
		{name: "a named revive onto its pair", take: func(t *testing.T, tf *testFile) ids.Identity {
			got, err := tf.Agents().Revive(t.Context(), &store.Revival{Name: "zed", KeyID: "k1", Session: "s-audit", Where: &testWhere})
			if err != nil {
				t.Fatal(err)
			}
			return got.Identity.ID
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newFile(t, nil)
			register(t, tf, "k1", "s-zed", "zed")
			tf.clock.advance(defaultLease)
			ada := register(t, tf, "k1", "s-ada", "ada")
			sub := spawnDelegate(t, tf, &ada, "audit")
			taker := c.take(t, tf)
			if id, err := act(t, tf, "k1", "s-audit"); err != nil || id != taker {
				t.Errorf("the taken pair acts as %d, %v; want the taker %d", id, err, taker)
			}
			if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", As: string(sub.Name), Key: true}); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the parent's Grelot-As of the displaced delegate answered %+v, %v; want ErrNotFound", b, err)
			}
			if cause := retiredCause(t, tf, sub.ID); cause != store.FreedSessionEnded {
				t.Errorf("the displaced delegate's tombstone names %q, want %s", cause, store.FreedSessionEnded)
			}
			if id, err := act(t, tf, "k1", "s-ada"); err != nil || id != ada.ID {
				t.Errorf("the parent acts as %d, %v after its delegate's end; want ada and no gate", id, err)
			}
		})
	}
}

// A transfer onto another live identity's pair retires the delegates that
// shared that identity's session, which no session reaches any more.
func TestATransferOntoAPairEndsItsSharedDelegates(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s1"), Parent: ada.ID}); err != nil {
		t.Fatal(err)
	}
	shared, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-ada"})
	if err != nil {
		t.Fatal(err)
	}
	zed := register(t, tf, "k9", "s-ada", "zed")
	if _, err := tf.Agents().Transfer(t.Context(), zed.Tag, &store.Transfer{Name: "zed", ID: zed.ID, Generation: zed.Generation, OldKey: "k9", NewKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if id, err := act(t, tf, "k1", "s-ada"); err != nil || id != zed.ID {
		t.Errorf("the taken pair acts as %d, %v; want zed with no gate", id, err)
	}
	if cause := retiredCause(t, tf, shared.Identity.ID); cause != store.FreedSessionEnded {
		t.Errorf("the shared delegate's tombstone names %q, want %s", cause, store.FreedSessionEnded)
	}
}

// retiredCause is the cause the tombstone of id records.
func retiredCause(t *testing.T, tf *testFile, id ids.Identity) store.FreedReason {
	t.Helper()
	var cause store.FreedReason
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		row, found, err := retired.Get(r, int64(id))
		if err == nil && !found {
			err = fmt.Errorf("identity %d has no tombstone", id)
		}
		cause = row.Cause
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return cause
}

// A delegate acting from its own session, with or without its own handle
// as Grelot-As, and through its parent's Grelot-As resolves to two
// bindings.
func TestADelegatesTwoBindingsDiffer(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s1"), Parent: ada.ID}); err != nil {
		t.Fatal(err)
	}
	sub, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-sub"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-sub", Key: true})
	if err != nil {
		t.Fatal(err)
	}
	via, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", As: string(sub.Identity.Name), Key: true})
	if err != nil {
		t.Fatal(err)
	}
	named, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-sub", As: string(sub.Identity.Name), Key: true})
	if err != nil {
		t.Fatal(err)
	}
	if named != own {
		t.Errorf("the delegate naming its own handle from its own session bound %+v; want its unprefixed binding %+v", named, own)
	}
	if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-sub", As: "ada/nobody", Key: true}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the delegate naming a handle nobody holds bound %+v, %v; want store.ErrNotFound", b, err)
	}
	if own.ID != sub.Identity.ID || via.ID != sub.Identity.ID || own.Through != sub.Identity.ID || via.Through != ada.ID {
		t.Errorf("the delegate's own session bound %+v and its parent's Grelot-As %+v; want both acting as %d, through %d and %d", own, via, sub.Identity.ID, sub.Identity.ID, ada.ID)
	}
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "other", TTL: 30 * time.Minute, Link: store.HashLink("s2"), Parent: ada.ID}); err != nil {
		t.Fatal(err)
	}
	other, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s2")), KeyID: "k1", Session: "s-other"})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", As: "ada/other", Key: true}); err != nil || b.ID != other.Identity.ID {
		t.Errorf("the parent naming its second delegate bound %+v, %v; want %d", b, err, other.Identity.ID)
	}
	if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-sub", As: "ada/other", Key: true}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the delegate naming its live sibling on the same key bound %+v, %v; want store.ErrNotFound", b, err)
	}
}

// A parent's Grelot-As takes a delegate only on the parent's own key. No
// call leaves a live delegate on another key (a transfer moves or ends
// each live one), so the row is moved by hand.
func TestADelegateOnAnotherKeyIsNotActedAs(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s1"), Parent: ada.ID}); err != nil {
		t.Fatal(err)
	}
	sub, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-sub"})
	if err != nil {
		t.Fatal(err)
	}
	q := store.ActQuery{KeyID: "k1", Session: "s-ada", As: "ada/review", Key: true}
	if b, err := tf.Identities().Act(t.Context(), q); err != nil || b.ID != sub.Identity.ID {
		t.Fatalf("on the parent's key the parent's Grelot-As bound %+v, %v; want %d", b, err, sub.Identity.ID)
	}
	err = tf.live.Update(t.Context(), func(tx *bolttable.Tx) error {
		if err := tx.SetOp(bolttable.Op{Now: tf.now()}); err != nil {
			return err
		}
		row, found, err := identities.Get(tx.Read(), int64(sub.Identity.ID))
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no row for the delegate %d", sub.Identity.ID)
		}
		row.KeyID = "k2"
		return identities.Put(tx, int64(sub.Identity.ID), &row)
	})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := tf.Identities().Act(t.Context(), q); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("with the delegate on another key the parent's Grelot-As bound %+v, %v; want store.ErrNotFound", b, err)
	}
}

// A delegate's name is its handle: a rename is refused, and a renewal
// keeps the handle.
func TestADelegateKeepsItsHandle(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: "review", TTL: 30 * time.Minute, Link: store.HashLink("s1"), Parent: ada.ID}); err != nil {
		t.Fatal(err)
	}
	sub, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-sub"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tf.Agents().Set(t.Context(), sub.Identity.ID, &store.IdentityPatch{Name: new(ids.Name("bob"))}); !errors.Is(err, store.ErrHandleRename) {
		t.Errorf("a delegate's rename answered %v, want ErrHandleRename", err)
	}
	got, err := tf.Agents().Set(t.Context(), sub.Identity.ID, &store.IdentityPatch{Name: new(sub.Identity.Name), Lease: tf.now().Add(10 * time.Minute)})
	if err != nil || got.Name != "ada/review" {
		t.Errorf("a renewal naming the handle answered %+v, %v; want ada/review", got, err)
	}
	if named, _ := tf.Identities().Names(t.Context(), []ids.Identity{sub.Identity.ID}); named[sub.Identity.ID].Name != "ada/review" {
		t.Errorf("the delegate reads as %+v, want ada/review", named[sub.Identity.ID])
	}
}

// A handle is a delegate's own name, so no rename gives one to another
// identity.
func TestNoRenameTakesAHandle(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := tf.Agents().Set(t.Context(), ada.ID, &store.IdentityPatch{Name: new(ids.Name("ada/review"))}); !errors.Is(err, store.ErrHandleRename) {
		t.Errorf("a rename onto a handle answered %v, want ErrHandleRename", err)
	}
	if named, _ := tf.Identities().Names(t.Context(), []ids.Identity{ada.ID}); named[ada.ID].Name != "ada" {
		t.Errorf("the identity reads as %+v, want ada", named[ada.ID])
	}
}

func TestRevokeAndRetireEndDelegates(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	mint := func(label ids.Name, secret string) {
		t.Helper()
		if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: label, TTL: time.Minute * 30, Link: store.HashLink(secret), Parent: ada.ID}); err != nil {
			t.Fatal(err)
		}
	}
	mint("review", "s1")
	sub, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-sub"})
	if err != nil {
		t.Fatal(err)
	}
	mint("spare", "s2")
	got, err := tf.Agents().Revoke(t.Context(), ada.ID, "review")
	if err != nil || got.Link || !slices.Equal(got.Ended, []ids.Identity{sub.Identity.ID}) {
		t.Errorf("revoking review = %+v, %v; want the delegate ended and no link", got, err)
	}
	if got.Names[sub.Identity.ID] != (store.Named{Name: "ada/review", Retired: store.FreedDelegateRevoked}) {
		t.Errorf("the revoke answered the delegate as %+v, want its tombstone, read in the write", got.Names[sub.Identity.ID])
	}
	got, err = tf.Agents().Revoke(t.Context(), ada.ID, "spare")
	if err != nil || !got.Link || len(got.Ended) != 0 {
		t.Errorf("revoking spare = %+v, %v; want its link and no delegate", got, err)
	}
	got, err = tf.Agents().Revoke(t.Context(), ada.ID, "none")
	if err != nil || got.Link || len(got.Ended) != 0 {
		t.Errorf("revoking none = %+v, %v; want nothing", got, err)
	}
	named, _ := tf.Identities().Names(t.Context(), []ids.Identity{sub.Identity.ID})
	if named[sub.Identity.ID] != (store.Named{Name: "ada/review", Retired: store.FreedDelegateRevoked}) {
		t.Errorf("the revoked delegate reads %+v, want its tombstone", named[sub.Identity.ID])
	}
	mint("again", "s3")
	again, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s3")), KeyID: "k1", Session: "s-again"})
	if err != nil {
		t.Fatal(err)
	}
	mint("unspent", "s4")
	if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	named, _ = tf.Identities().Names(t.Context(), []ids.Identity{again.Identity.ID})
	if named[again.Identity.ID].Registered {
		t.Error("the parent's bye left its delegate live")
	}
	if _, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s4")), KeyID: "k1", Session: "s-late"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a link spent after its parent's bye answered %v, want ErrNotFound", err)
	}
}

func TestDelegateGate(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	act := func(as string, self bool) (ids.Identity, error) {
		b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", Key: true, As: as, Self: self})
		return b.ID, err
	}
	wantGate := func(t *testing.T, handles ...ids.Handle) {
		t.Helper()
		_, err := act("", false)
		e, ok := errors.AsType[*store.DelegatesError](err)
		if !ok || !slices.Equal(e.Handles, handles) {
			t.Errorf("a call naming neither As nor Self answered %v, want the gate naming %v", err, handles)
		}
	}
	if id, err := act("", false); err != nil || id != ada.ID {
		t.Fatalf("with no delegate Act = %d, %v; want ada", id, err)
	}
	if !servesDelegateLinks {
		return
	}
	grant := func(label ids.Name, secret string) {
		t.Helper()
		if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: label, TTL: 30 * time.Minute, Link: store.HashLink(secret), Parent: ada.ID}); err != nil {
			t.Fatal(err)
		}
	}
	spend := func(secret, session string) store.Identity {
		t.Helper()
		got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(secret)), KeyID: "k1", Session: session})
		if err != nil || got.Existing {
			t.Fatalf("spending %s from %s = %+v, %v", secret, session, got, err)
		}
		return got.Identity
	}
	grant("review", "s1")
	wantGate(t, "ada/review")
	if id, err := act("", true); err != nil || id != ada.ID {
		t.Errorf("Self acts as %d, %v; want ada", id, err)
	}
	shared := spend("s1", "s-ada")
	if shared.Parent != ada.ID || shared.Name != "ada/review" {
		t.Fatalf("a link spent from the parent's session registered %+v, want ada/review", shared)
	}
	if id, err := act("ada/review", false); err != nil || id != shared.ID {
		t.Errorf("As ada/review acts as %d, %v; want the delegate %d", id, err, shared.ID)
	}
	if id, err := act("", true); err != nil || id != ada.ID {
		t.Errorf("after the spend, Self acts as %d, %v; want ada, the session still bound to it", id, err)
	}
	wantGate(t, "ada/review")
	grant("zeta", "s2")
	wantGate(t, "ada/review", "ada/zeta")
	spend("s2", "s-build")
	wantGate(t, "ada/review")
	if _, err := tf.Agents().Revoke(t.Context(), ada.ID, "review"); err != nil {
		t.Fatal(err)
	}
	if id, err := act("", false); err != nil || id != ada.ID {
		t.Errorf("with only a delegate on its own session Act = %d, %v; want ada", id, err)
	}
	grant("late", "s3")
	tf.clock.advance(31 * time.Minute)
	if _, err := tf.Agents().Set(t.Context(), ada.ID, &store.IdentityPatch{Lease: tf.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if id, err := act("", false); err != nil || id != ada.ID {
		t.Errorf("past its link's deadline Act = %d, %v; want ada", id, err)
	}
}
