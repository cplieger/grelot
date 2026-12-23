package product

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// mintLink makes parent's link of label, spendable for ttl, with secret as its
// link.
func mintLink(t *testing.T, tf *testFile, parent ids.Identity, label, secret string, ttl time.Duration) (store.Link, error) {
	t.Helper()
	return tf.Agents().Delegate(t.Context(), &store.Grant{Label: ids.Name(label), TTL: ttl, Link: store.HashLink(secret), Parent: parent})
}

// spendLink registers the delegate secret's link makes, from (key, session).
func spendLink(t *testing.T, tf *testFile, secret, key, session string) store.Identity {
	t.Helper()
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(secret)), KeyID: key, Session: session})
	if err != nil {
		t.Fatalf("spending %s from (%s, %s): %v", secret, key, session, err)
	}
	return got.Identity
}

// heldReason is the name_held reason err carries, "" for another answer.
func heldReason(err error) string {
	if e, ok := errors.AsType[*store.NameHeldError](err); ok {
		return e.Reason
	}
	return ""
}

// Every route that ends a delegate leaves its handle retired: the label's
// re-mint is refused while the delegate lives and after it ends, and the
// gate and me name only the spare link.
func TestNoLinkNamesAHeldHandle(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	for _, c := range []struct {
		before  func(t *testing.T, tf *testFile)
		end     func(t *testing.T, tf *testFile, ada, sub *store.Identity)
		name    string
		key     string
		cause   store.FreedReason
		shared  bool
		unbound bool
	}{
		{name: "its bye", key: "k1", cause: store.FreedReleased, end: func(t *testing.T, tf *testFile, _, sub *store.Identity) {
			if err := tf.Agents().Retire(t.Context(), sub.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "its subagent stop", key: "k1", cause: store.FreedSessionEnded, end: func(t *testing.T, tf *testFile, _, sub *store.Identity) {
			if err := tf.Hooks().Lifecycle(t.Context(), sub.ID, store.EventSubagentStop, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a register over its dormant pair", key: "k1", cause: store.FreedSessionEnded, end: func(t *testing.T, tf *testFile, _, _ *store.Identity) {
			tf.clock.advance(11 * time.Minute)
			register(t, tf, "k1", "s-audit", "yan")
		}},
		{name: "a transfer onto its pair", key: "k1", cause: store.FreedSessionEnded, end: func(t *testing.T, tf *testFile, _, _ *store.Identity) {
			yan := register(t, tf, "k9", "s-audit", "yan")
			if _, err := tf.Agents().Transfer(t.Context(), yan.Tag, &store.Transfer{Name: "yan", ID: yan.ID, Generation: yan.Generation, OldKey: "k9", NewKey: "k1"}); err != nil {
				t.Fatal(err)
			}
		}},
		{
			name: "a named revive onto its pair", key: "k1", cause: store.FreedSessionEnded,
			before: func(t *testing.T, tf *testFile) {
				register(t, tf, "k1", "s-zed", "zed")
				tf.clock.advance(defaultLease)
			},
			end: func(t *testing.T, tf *testFile, _, _ *store.Identity) {
				if _, err := tf.Agents().Revive(t.Context(), &store.Revival{Name: "zed", KeyID: "k1", Session: "s-audit", Where: &testWhere}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{name: "its parent's transfer", key: "k2", cause: store.FreedParentTransferred, end: func(t *testing.T, tf *testFile, ada, _ *store.Identity) {
			cur := listed(t, tf, ada.ID)
			if _, err := tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: "ada", ID: ada.ID, Generation: cur.Generation, OldKey: "k1", NewKey: "k2"}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a revoke", key: "k1", cause: store.FreedDelegateRevoked, end: func(t *testing.T, tf *testFile, ada, _ *store.Identity) {
			if _, err := tf.Agents().Revoke(t.Context(), ada.ID, "audit"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a transfer onto its parent's pair", shared: true, unbound: true, cause: store.FreedSessionEnded, end: func(t *testing.T, tf *testFile, _, _ *store.Identity) {
			zed := register(t, tf, "k9", "s-ada", "zed")
			if _, err := tf.Agents().Transfer(t.Context(), zed.Tag, &store.Transfer{Name: "zed", ID: zed.ID, Generation: zed.Generation, OldKey: "k9", NewKey: "k1"}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newFile(t, nil)
			if c.before != nil {
				c.before(t, tf)
			}
			ada := register(t, tf, "k1", "s-ada", "ada")
			if _, err := mintLink(t, tf, ada.ID, "audit", "s1", 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			session := "s-audit"
			if c.shared {
				session = "s-ada"
			}
			sub := spendLink(t, tf, "s1", "k1", session)
			if _, err := mintLink(t, tf, ada.ID, "spare", "s2", 50*time.Minute); err != nil {
				t.Fatal(err)
			}
			if _, err := mintLink(t, tf, ada.ID, "audit", "s3", 10*time.Minute); heldReason(err) != reasonLive {
				t.Errorf("a re-mint of a live delegate's label answered %v, want name_held live", err)
			}
			c.end(t, tf, &ada, &sub)
			if cause := retiredCause(t, tf, sub.ID); cause != c.cause {
				t.Errorf("the delegate's tombstone names %q, want %s", cause, c.cause)
			}
			if _, err := mintLink(t, tf, ada.ID, "audit", "s4", 10*time.Minute); heldReason(err) != reasonRetired {
				t.Errorf("a re-mint of an ended delegate's label answered %v, want name_held retired", err)
			}
			me, err := tf.Agents().Me(t.Context(), store.MeQuery{ID: ada.ID})
			if err != nil || len(me.Links) != 1 || me.Links[0].Handle != "ada/spare" {
				t.Errorf("me lists links %+v, %v; want only ada/spare", me.Links, err)
			}
			if c.unbound {
				return
			}
			_, err = tf.Identities().Act(t.Context(), store.ActQuery{KeyID: c.key, Session: "s-ada", Key: true})
			if e, ok := errors.AsType[*store.DelegatesError](err); !ok || !slices.Equal(e.Handles, []ids.Handle{"ada/spare"}) {
				t.Errorf("the parent's plain call answered %v, want the gate naming only ada/spare", err)
			}
		})
	}
}

// A parent renamed while its delegate lives mints the label again under
// its new name; its transfer to a new key ends that delegate and leaves
// the new link for the new key to spend.
func TestARenamedParentsLinkOutlivesItsOldDelegate(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := mintLink(t, tf, ada.ID, "audit", "s1", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	old := spendLink(t, tf, "s1", "k1", "s-audit")
	if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
		t.Fatal(err)
	}
	if l, err := mintLink(t, tf, ada.ID, "audit", "s2", 30*time.Minute); err != nil || l.Handle != "ann/audit" {
		t.Fatalf("the renamed parent's mint answered %+v, %v; want ann/audit", l, err)
	}
	cur := listed(t, tf, ada.ID)
	if _, err := tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: "ann", ID: ada.ID, Generation: cur.Generation, OldKey: "k1", NewKey: "k2"}); err != nil {
		t.Fatal(err)
	}
	if cause := retiredCause(t, tf, old.ID); cause != store.FreedParentTransferred {
		t.Errorf("the old delegate's tombstone names %q, want %s", cause, store.FreedParentTransferred)
	}
	if got := spendLink(t, tf, "s2", "k2", "s-new"); got.Name != "ann/audit" {
		t.Errorf("the new link registered %+v, want ann/audit", got)
	}
}

// A link whose handle is held by the time it is read, here after its
// parent renames onto a name whose handle another delegate keeps, ended,
// live or dormant, is neither listed nor spent, and the gate does not
// name it; the refused spend keeps the link, so a rename away frees it.
func TestALinkWhoseHandleIsHeldIsNeitherListedNorSpent(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	for _, c := range []struct {
		hold   func(t *testing.T, tf *testFile, sub ids.Identity)
		name   string
		reason string
	}{
		{name: "an ended delegate", reason: reasonRetired, hold: func(t *testing.T, tf *testFile, sub ids.Identity) {
			if err := tf.Agents().Retire(t.Context(), sub); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a live delegate", reason: reasonLive, hold: func(*testing.T, *testFile, ids.Identity) {}},
		{name: "a dormant delegate", reason: reasonDormant, hold: func(_ *testing.T, tf *testFile, _ ids.Identity) {
			tf.clock.advance(11 * time.Minute)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf := newFile(t, nil)
			bea := register(t, tf, "k1", "s-bea", "bea")
			if _, err := mintLink(t, tf, bea.ID, "x", "s1", 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			c.hold(t, tf, spendLink(t, tf, "s1", "k1", "s-x").ID)
			if err := renameTo(t, tf, bea.ID, "bee"); err != nil {
				t.Fatal(err)
			}
			renewFor(t, tf, bea.ID, time.Hour)
			ada := register(t, tf, "k1", "s-ada", "ada")
			if _, err := mintLink(t, tf, ada.ID, "x", "s2", 30*time.Minute); err != nil {
				t.Fatal(err)
			}
			if err := renameTo(t, tf, ada.ID, "bea"); err != nil {
				t.Fatal(err)
			}
			me, err := tf.Agents().Me(t.Context(), store.MeQuery{ID: ada.ID})
			if err != nil || len(me.Links) != 0 {
				t.Errorf("me lists links %+v, %v; want none: bea/x is held", me.Links, err)
			}
			if id, err := act(t, tf, "k1", "s-ada"); err != nil || id != ada.ID {
				t.Errorf("the parent's plain call acts as %d, %v; want it and no gate", id, err)
			}
			_, err = tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s2")), KeyID: "k1", Session: "s-late"})
			if heldReason(err) != c.reason {
				t.Errorf("spending the link answered %v, want name_held %s", err, c.reason)
			}
			if err := renameTo(t, tf, ada.ID, "cat"); err != nil {
				t.Fatal(err)
			}
			if got := spendLink(t, tf, "s2", "k1", "s-late"); got.Name != "cat/x" {
				t.Errorf("the link spent after the rename registered %+v, want cat/x", got)
			}
		})
	}
}

// A link is spent from its parent's session as a shared delegate, or from
// a session of its own; from a session another live identity holds it is
// refused and stays unspent.
func TestALinkIsSharedOnlyThroughItsParentsSession(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	bob := register(t, tf, "k1", "s-bob", "bob")
	if _, err := mintLink(t, tf, ada.ID, "review", "s1", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink("s1")), KeyID: "k1", Session: "s-bob"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("spending ada's link from bob's session answered %v, want ErrNotFound", err)
	}
	if id, err := act(t, tf, "k1", "s-bob"); err != nil || id != bob.ID {
		t.Errorf("bob's session acts as %d, %v after the refusal; want bob", id, err)
	}
	if got := spendLink(t, tf, "s1", "k1", "s-ada"); got.Parent != ada.ID {
		t.Errorf("the link spent from its parent's session registered %+v, want a delegate of ada", got)
	}
}

// A delegate's key moves only with its parent's: its own transfer is
// refused and moves nothing.
func TestADelegateIsNotTransferredAlone(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	if _, err := mintLink(t, tf, ada.ID, "review", "s1", 30*time.Minute); err != nil {
		t.Fatal(err)
	}
	sub := spendLink(t, tf, "s1", "k1", "s-ada")
	cur := listed(t, tf, sub.ID)
	if _, err := tf.Agents().Transfer(t.Context(), cur.Tag, &store.Transfer{Name: sub.Name, ID: sub.ID, Generation: cur.Generation, OldKey: "k1", NewKey: "k2"}); !errors.Is(err, store.ErrDelegateTransfer) {
		t.Errorf("a delegate's own transfer answered %v, want ErrDelegateTransfer", err)
	}
	if b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: "k1", Session: "s-ada", As: string(sub.Name), Key: true}); err != nil || b.ID != sub.ID {
		t.Errorf("the parent's Grelot-As answered %+v, %v after the refusal; want the delegate", b, err)
	}
}
