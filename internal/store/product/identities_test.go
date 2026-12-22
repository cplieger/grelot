package product

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// testWhere is the environment every test session runs in.
var testWhere = store.Where{Machine: "m1", Environment: "env1"}

// register registers name for (key, session) and fails the test on a
// refusal.
func register(t *testing.T, tf *testFile, key, session string, name ids.Name) store.Identity {
	t.Helper()
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Name: name, KeyID: key, Session: session, Where: &testWhere, Paths: []ids.WorkPath{"/workspace/grelot"}})
	if err != nil {
		t.Fatalf("Register %s: %v", name, err)
	}
	return got.Identity
}

func act(t *testing.T, tf *testFile, key, session string) (ids.Identity, error) {
	t.Helper()
	b, err := tf.Identities().Act(t.Context(), store.ActQuery{KeyID: key, Session: session, Key: true})
	return b.ID, err
}

// heldAs answers the reason a register of name from another key is
// refused with, "" when it registers.
func heldAs(t *testing.T, tf *testFile, name ids.Name) string {
	t.Helper()
	_, err := tf.Agents().Register(t.Context(), &store.Registration{Name: name, KeyID: "k-other", Session: "s-" + string(name), Where: &testWhere})
	if held, ok := errors.AsType[*store.NameHeldError](err); ok {
		return held.Reason
	}
	if err != nil {
		t.Fatalf("Register %s: %v", name, err)
	}
	return ""
}

// resolve answers what n resolves to now, as a post's names resolve.
func resolve(t *testing.T, tf *testFile, n ids.Name, current bool) (id ids.Identity, old, found bool) {
	t.Helper()
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		id, old, found, err = resolveName(r, n, tf.now(), current)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id, old, found
}

func renameTo(t *testing.T, tf *testFile, id ids.Identity, to ids.Name) error {
	t.Helper()
	_, err := tf.Agents().Set(t.Context(), id, &store.IdentityPatch{Name: &to})
	return err
}

func renewFor(t *testing.T, tf *testFile, id ids.Identity, d time.Duration) store.Identity {
	t.Helper()
	got, err := tf.Agents().Set(t.Context(), id, &store.IdentityPatch{Lease: tf.now().Add(d)})
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	return got
}

func TestUserActsForAPersonsSession(t *testing.T) {
	tf := newFile(t, nil)
	b, err := tf.Identities().Act(t.Context(), store.ActQuery{Session: "anything"})
	if err != nil || b != (store.Bound{ID: userID}) {
		t.Fatalf("a person's session acts as %+v, %v; want @user with no binding", b, err)
	}
	named, err := tf.Identities().Names(t.Context(), []ids.Identity{userID})
	if err != nil || named[userID] != (store.Named{Name: userName, Registered: true}) {
		t.Errorf("Names(@user) = %+v, %v", named, err)
	}
	for _, n := range []ids.Name{"user", "all"} {
		t.Run("the name "+string(n)+" is reserved", func(t *testing.T) {
			if got := heldAs(t, tf, n); got != reasonLive {
				t.Errorf("a register of %s answered %q, want name_held live", n, got)
			}
		})
	}
}

// After bye from key K and session S, a register from S acts as the new
// identity, the tombstone holds no pair, and a pair no row holds acts as
// nobody and changes nothing.
func TestSessionPair(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	if id, err := act(t, tf, "k1", "s1"); err != nil || id != ada.ID {
		t.Fatalf("the pair acts as %d, %v; want %d", id, err, ada.ID)
	}
	if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	t.Run("the tombstone holds no pair", func(t *testing.T) {
		if _, err := act(t, tf, "k1", "s1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the retired pair answered %v, want ErrNotFound", err)
		}
		err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
			_, found, err := bySession.Lookup(r, sessionKey("k1", "s1"))
			if found {
				t.Error("by_session still holds the retired pair")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	bea := register(t, tf, "k1", "s1", "bea")
	t.Run("a register from the session acts as the new identity", func(t *testing.T) {
		id, err := act(t, tf, "k1", "s1")
		if err != nil || id != bea.ID || bea.ID == ada.ID {
			t.Errorf("the pair acts as %d, %v; want the new %d (ada was %d)", id, err, bea.ID, ada.ID)
		}
	})
	t.Run("a pair no row holds acts as nobody", func(t *testing.T) {
		before := identityCount(t, tf)
		if _, err := act(t, tf, "k1", "s-none"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("an unknown pair answered %v, want ErrNotFound", err)
		}
		if _, err := act(t, tf, "k2", "s1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another key on the session answered %v, want ErrNotFound", err)
		}
		if after := identityCount(t, tf); after != before {
			t.Errorf("identities went from %d to %d", before, after)
		}
	})
}

func identityCount(t *testing.T, tf *testFile) int {
	t.Helper()
	n := 0
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		return identities.Scan(r, bolttable.Range{}, func(int64, *identityRow) (bool, error) { n++; return true, nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A rename keeps the identity: its id, generation and lease, and every
// read renders the new name.
func TestRenameKeepsTheIdentity(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	me, err := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
	if err != nil || me.Identity == nil {
		t.Fatalf("Me: %+v, %v", me, err)
	}
	if got := me.Identity; got.ID != ada.ID || got.Name != "ann" || got.Generation != ada.Generation || !me.LeaseEnd.Equal(testStart.Add(defaultLease)) {
		t.Errorf("after the rename the identity reads %+v, lease %v", got, me.LeaseEnd)
	}
	named, err := tf.Identities().Names(t.Context(), []ids.Identity{ada.ID})
	if err != nil || named[ada.ID].Name != "ann" {
		t.Errorf("Names = %+v, %v; want ann", named, err)
	}
}

func TestOldNameWindow(t *testing.T) {
	setup := func(t *testing.T) (*testFile, store.Identity) {
		tf := newFile(t, nil)
		ada := register(t, tf, "k1", "s1", "ada")
		if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
			t.Fatalf("rename: %v", err)
		}
		return tf, ada
	}
	t.Run("the old name resolves to the renamed identity", func(t *testing.T) {
		tf, ada := setup(t)
		if id, old, found := resolve(t, tf, "ada", false); !found || !old || id != ada.ID {
			t.Errorf("ada resolves to %d old=%v found=%v, want %d in its window", id, old, found, ada.ID)
		}
		if _, _, found := resolve(t, tf, "ada", true); found {
			t.Error("ada resolved as a current name")
		}
		if got := heldAs(t, tf, "ada"); got != reasonOldName {
			t.Errorf("a register of ada answered %q, want old_name", got)
		}
	})
	t.Run("a renewal ends it", func(t *testing.T) {
		tf, ada := setup(t)
		renewFor(t, tf, ada.ID, 2*time.Hour)
		if _, _, found := resolve(t, tf, "ada", false); found {
			t.Error("ada still resolves after the renewal")
		}
		if got := heldAs(t, tf, "ada"); got != "" {
			t.Errorf("a register of ada after the renewal answered %q, want it registered", got)
		}
	})
	t.Run("the lease end ends it", func(t *testing.T) {
		tf, _ := setup(t)
		tf.clock.advance(defaultLease)
		if _, _, found := resolve(t, tf, "ada", false); found {
			t.Error("ada still resolves at the lease end")
		}
		if got := heldAs(t, tf, "ada"); got != "" {
			t.Errorf("a register of ada at the lease end answered %q, want it registered", got)
		}
	})
	for _, c := range []struct {
		name   string
		revive store.Revival
	}{
		{"a revive of the session's own ends it", store.Revival{KeyID: "k1", Session: "s1"}},
		{"a named revive ends it", store.Revival{Name: "ann", KeyID: "k1", Session: "s2", Where: &testWhere}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tf, ada := setup(t)
			tf.clock.advance(defaultLease)
			if got, err := tf.Agents().Revive(t.Context(), &c.revive); err != nil || got.Identity.ID != ada.ID {
				t.Fatalf("Revive = %+v, %v; want ann live again", got, err)
			}
			if _, _, found := resolve(t, tf, "ada", false); found {
				t.Error("ada resolves again after the revive")
			}
			if got := heldAs(t, tf, "ada"); got != "" {
				t.Errorf("a register of ada after the revive answered %q, want it registered", got)
			}
		})
	}
	t.Run("a register racing the renewal loses before it and wins after", func(t *testing.T) {
		tf, ada := setup(t)
		if got := heldAs(t, tf, "ada"); got != reasonOldName {
			t.Errorf("the register committed before the renewal answered %q, want old_name", got)
		}
		renewFor(t, tf, ada.ID, time.Hour)
		if got := heldAs(t, tf, "ada"); got != "" {
			t.Errorf("the register committed after the renewal answered %q, want it registered", got)
		}
	})
	t.Run("a second rename keeps both old names until one renewal", func(t *testing.T) {
		tf, ada := setup(t)
		if err := renameTo(t, tf, ada.ID, "amy"); err != nil {
			t.Fatal(err)
		}
		for _, n := range []ids.Name{"ada", "ann"} {
			if id, old, found := resolve(t, tf, n, false); !found || !old || id != ada.ID {
				t.Errorf("%s resolves to %d old=%v found=%v", n, id, old, found)
			}
		}
		renewFor(t, tf, ada.ID, time.Hour)
		for _, n := range []ids.Name{"ada", "ann"} {
			if _, _, found := resolve(t, tf, n, false); found {
				t.Errorf("%s still resolves after the renewal", n)
			}
		}
	})
	t.Run("renaming back to an old name takes it as current", func(t *testing.T) {
		tf, ada := setup(t)
		if err := renameTo(t, tf, ada.ID, "ada"); err != nil {
			t.Fatalf("rename back: %v", err)
		}
		if id, old, found := resolve(t, tf, "ada", true); !found || old || id != ada.ID {
			t.Errorf("ada resolves to %d old=%v found=%v, want the current name", id, old, found)
		}
		if id, old, found := resolve(t, tf, "ann", false); !found || !old || id != ada.ID {
			t.Errorf("ann resolves to %d old=%v found=%v, want its window", id, old, found)
		}
	})
}

func TestANameThatMatchesNothing(t *testing.T) {
	tf := newFile(t, nil)
	register(t, tf, "k1", "s1", "ada")
	if _, _, found := resolve(t, tf, "nobody", false); found {
		t.Error("nobody resolved")
	}
	_, err := tf.Agents().Transfer(t.Context(), "tag", &store.Transfer{Name: "nobody", ID: 2, Generation: 1, OldKey: "k1", NewKey: "k2"})
	if unknown, ok := errors.AsType[*store.UnknownNameError](err); !ok || unknown.Name != "nobody" {
		t.Errorf("a transfer of nobody answered %v, want an UnknownNameError", err)
	}
}

func TestNamesAreUnique(t *testing.T) {
	tf := newFile(t, nil)
	register(t, tf, "k1", "s-live", "live")
	dormant := register(t, tf, "k1", "s-dormant", "dormant")
	renewFor(t, tf, dormant.ID, 15*time.Minute)
	renamed := register(t, tf, "k1", "s-renamed", "was")
	gone := register(t, tf, "k1", "s-gone", "gone")
	if err := renameTo(t, tf, renamed.ID, "now"); err != nil {
		t.Fatal(err)
	}
	if err := tf.Agents().Retire(t.Context(), gone.ID); err != nil {
		t.Fatal(err)
	}
	tf.clock.advance(30 * time.Minute)
	for n, want := range map[ids.Name]string{"live": reasonLive, "dormant": reasonDormant, "was": reasonOldName, "gone": reasonRetired, "free": ""} {
		t.Run("a register of "+string(n), func(t *testing.T) {
			if got := heldAs(t, tf, n); got != want {
				t.Errorf("answered %q, want %q", got, want)
			}
		})
	}
	t.Run("a rename to a held name", func(t *testing.T) {
		err := renameTo(t, tf, renamed.ID, "live")
		if held, ok := errors.AsType[*store.NameHeldError](err); !ok || held.Reason != reasonLive {
			t.Errorf("answered %v, want name_held live", err)
		}
		named, _ := tf.Identities().Names(t.Context(), []ids.Identity{renamed.ID})
		if named[renamed.ID].Name != "now" {
			t.Errorf("the refused rename wrote %+v", named[renamed.ID])
		}
	})
}

func TestRetiredIdentityKeepsItsName(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
		t.Fatal(err)
	}
	if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	named, err := tf.Identities().Names(t.Context(), []ids.Identity{ada.ID})
	if err != nil || named[ada.ID] != (store.Named{Name: "ann", Retired: store.FreedReleased}) {
		t.Errorf("Names = %+v, %v; want ann, not registered", named, err)
	}
	if got := heldAs(t, tf, "ann"); got != reasonRetired {
		t.Errorf("a register of the final name answered %q, want retired", got)
	}
	if got := heldAs(t, tf, "ada"); got != "" {
		t.Errorf("a register of the old name answered %q: the retirement deletes its window", got)
	}
	if err := tf.Agents().Retire(t.Context(), ada.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a second retire answered %v, want ErrNotFound", err)
	}
}

// Only the values of identities and retired hold an identity's name, in
// an ids.Name field: every other row's value keys an identity by its id
// (names keeps the name in its key, and a project's name is a string).
func TestRowsHoldIDsNotNames(t *testing.T) {
	values := map[string]reflect.Type{
		"install.meta":           reflect.TypeFor[fileMeta](),
		"grelot.identities":      reflect.TypeFor[identityRow](),
		"grelot.retired":         reflect.TypeFor[tombstoneRow](),
		"grelot.names":           reflect.TypeFor[nameRow](),
		"grelot.links":           reflect.TypeFor[linkRow](),
		"grelot.reservations":    reflect.TypeFor[reservationRow](),
		"grelot.released":        reflect.TypeFor[releasedRow](),
		"grelot.subscriptions":   reflect.TypeFor[subscriptionRow](),
		"grelot.follow_hints":    reflect.TypeFor[hintRow](),
		"grelot.threads":         reflect.TypeFor[threadRow](),
		"grelot.posts":           reflect.TypeFor[postRow](),
		"grelot.announcements":   reflect.TypeFor[postRow](),
		"grelot.deliveries":      reflect.TypeFor[deliveryRow](),
		"grelot.receipt_watches": reflect.TypeFor[watchRow](),
		"grelot.removal_notices": reflect.TypeFor[noticeRow](),
		"grelot.acks":            reflect.TypeFor[ackRow](),
		"work.tasks":             reflect.TypeFor[taskRow](),
		"work.projects":          reflect.TypeFor[projectRow](),
	}
	mayName := map[string]bool{"grelot.identities": true, "grelot.retired": true}
	var held []string
	for _, ti := range schema.Tables() {
		held = append(held, ti.ID)
		v, ok := values[ti.ID]
		if !ok {
			t.Errorf("table %s has no value type in this test", ti.ID)
			continue
		}
		if mayName[ti.ID] {
			if f, ok := v.FieldByName("Name"); !ok || f.Type != reflect.TypeFor[ids.Name]() {
				t.Errorf("table %s has no Name field of type ids.Name", ti.ID)
			}
			continue
		}
		if holdsName(v, map[reflect.Type]bool{}) {
			t.Errorf("table %s holds an identity name", ti.ID)
		}
	}
	if len(held) != len(values) {
		t.Errorf("the schema holds %v, the test lists %d tables", held, len(values))
	}
}

func holdsName(t reflect.Type, seen map[reflect.Type]bool) bool {
	if t == reflect.TypeFor[ids.Name]() {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Array:
		return t.Len() > 0 && holdsName(t.Elem(), seen)
	case reflect.Pointer, reflect.Slice, reflect.Chan:
		return holdsName(t.Elem(), seen)
	case reflect.Map:
		return holdsName(t.Key(), seen) || holdsName(t.Elem(), seen)
	case reflect.Interface:
		return true
	case reflect.Struct:
		for f := range t.Fields() {
			if holdsName(f.Type, seen) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func TestRestartKeepsIdentities(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	tf.reopen(t)
	if id, err := act(t, tf, "k1", "s1"); err != nil || id != ada.ID {
		t.Errorf("after a restart the pair acts as %d, %v; want %d", id, err, ada.ID)
	}
	_, err := tf.Agents().Transfer(t.Context(), ada.Tag, &store.Transfer{Name: "ada", ID: ada.ID, Generation: ada.Generation, OldKey: "k1", NewKey: "k2"})
	if !errors.Is(err, store.ErrStale) {
		t.Errorf("a transfer with the tag of an earlier open answered %v, want ErrStale", err)
	}
}

// @user is a person's: no transfer moves it to a key.
func TestUserIsNeverTransferred(t *testing.T) {
	tf := newFile(t, nil)
	_, err := tf.Agents().Transfer(t.Context(), "", &store.Transfer{Name: userName, ID: userID, Generation: 1, NewKey: "k9"})
	if _, ok := errors.AsType[*store.UnknownNameError](err); !ok {
		t.Errorf("a transfer of @user answered %v, want an unknown name", err)
	}
}

func TestIdentityCodecsGolden(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bolttabletest.GoldenValues(t, identityCodec, "testdata/identity.golden", map[string]identityRow{
		"agent": {
			Created: at, LeaseEnd: at.Add(time.Hour), Name: "ada", Description: "reviewing", KeyID: "k1", Session: "s1",
			Where:      &whereRow{Machine: "m", Environment: "e", Checkouts: []checkoutRow{{Repo: "/workspace/grelot", ID: "c", Remote: "r"}}},
			Paths:      []ids.WorkPath{"/workspace/grelot"},
			Old:        []ids.Name{"amy"},
			Generation: 2, Binding: 3, CurrentTask: 31, Ended: true,
		},
		"delegate": {Created: at, LeaseEnd: at, Name: "ada/review", KeyID: "k1", Label: "review", Generation: 1, Binding: 1, Parent: 2},
		"user":     {Created: at, Name: "user", Generation: 1, Binding: 1},
		"provider": {Created: at, LeaseEnd: at, Name: "bob", KeyID: "k2", Session: "claude-code:s2", Provider: "claude-code", Generation: 1, Binding: 1},
	})
	bolttabletest.GoldenValues(t, tombstoneCodec, "testdata/tombstone.golden", map[string]tombstoneRow{"retired": {Retired: at, Name: "ada", Cause: store.FreedReleased}, "transferred": {Retired: at, Name: "ada/review", Cause: store.FreedParentTransferred}})
	bolttabletest.GoldenValues(t, nameCodec, "testdata/name.golden", map[string]nameRow{
		"current": {Holder: holderCurrent, ID: 2}, "old": {Holder: holderOld, ID: 2}, "retired": {Holder: holderRetired, ID: 3},
	})
	bolttabletest.GoldenValues(t, linkCodec, "testdata/link.golden", map[string]linkRow{"unspent": {Expires: at, Label: "review", Parent: 2}})
}

// acting is a context bound to what key and session act as in tf now, as
// the server binds an admitted key's call.
func acting(t *testing.T, tf *testFile, key, session string) context.Context {
	t.Helper()
	q := store.ActQuery{Key: true, KeyID: key, Session: session}
	b, err := tf.Identities().Act(t.Context(), q)
	if err != nil {
		t.Fatalf("Act %s %s: %v", key, session, err)
	}
	return store.WithActing(t.Context(), &store.Acting{Query: q, Bound: b})
}

// A call admitted as an identity acts only while the binding it was
// admitted under holds: after a take-over its next write answers
// ErrNotFound and writes nothing, as its reads do, the new binding acts,
// and a context with no binding is not checked.
func TestAnEndedBindingActsNoMore(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	m := tf.Messages()
	before := acting(t, tf, "k-aa", "s-aa")
	if _, err := m.Post(before, root(a.ID, at("/workspace/x"), rule.WakeNone)); err != nil {
		t.Fatalf("a bound call's post answered %v", err)
	}
	if _, err := tf.Agents().Register(t.Context(), &store.Registration{Name: "aa", KeyID: "k-aa", Session: "s-aa2", TakeOver: true, Where: &testWhere}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Post(before, root(a.ID, at("/workspace/x"), rule.WakeNone)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the taken-over session's post answered %v, want ErrNotFound", err)
	}
	if _, err := m.Unread(before, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the taken-over session's unread read answered %v, want ErrNotFound", err)
	}
	if _, err := tf.Agents().Me(before, store.MeQuery{ID: a.ID}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the taken-over session's me read answered %v, want ErrNotFound", err)
	}
	if got := len(history(t, tf, &store.HistoryQuery{Window: store.Window{Limit: 10}, Reader: a.ID}).Rows); got != 1 {
		t.Errorf("history holds %d posts, want the one posted before the take-over", got)
	}
	if _, err := m.Unread(acting(t, tf, "k-aa", "s-aa2"), a.ID); err != nil {
		t.Errorf("the new session's read answered %v", err)
	}
	if _, err := m.Unread(t.Context(), a.ID); err != nil {
		t.Errorf("an unbound read answered %v", err)
	}
}
