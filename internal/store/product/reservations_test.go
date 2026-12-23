package product

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func reserve(t *testing.T, tf *testFile, who ids.Identity, p ids.WorkPath) (store.Reserved, error) {
	t.Helper()
	return tf.Reservations().Reserve(t.Context(), &store.Reservation{Expires: tf.now().Add(30 * time.Minute), Path: p, Reason: "editing", Holder: who})
}

func mustReserve(t *testing.T, tf *testFile, who ids.Identity, p ids.WorkPath) store.Reservation {
	t.Helper()
	got, err := reserve(t, tf, who, p)
	if err != nil {
		t.Fatalf("Reserve %s: %v", p, err)
	}
	return got.Reservation
}

func onPath(t *testing.T, tf *testFile, p ids.WorkPath) store.PathReservations {
	t.Helper()
	got, err := tf.Reservations().OnPath(t.Context(), p, store.Window{Limit: 50})
	if err != nil {
		t.Fatalf("OnPath %s: %v", p, err)
	}
	return got
}

func heldIDs(rs []store.Reservation) []ids.Reservation {
	out := make([]ids.Reservation, len(rs))
	for i := range rs {
		out[i] = rs[i].ID
	}
	return out
}

// subscriptionsOfWho answers who's subscription rows as their keys'
// levels.
func subscriptionsOfWho(t *testing.T, tf *testFile, who ids.Identity) map[subKey]rule.Level {
	t.Helper()
	out := map[subKey]rule.Level{}
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		return subscriptions.Scan(r, bolttable.Range{}, func(k subKey, v *subscriptionRow) (bool, error) {
			if k.Who == int64(who) {
				out[k] = v.Level
			}
			return true, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReserveRefusesAHeldPath(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	bea := register(t, tf, "k2", "s2", "bea")
	held := mustReserve(t, tf, ada.ID, "/workspace/grelot/internal")
	for _, p := range []ids.WorkPath{"/workspace/grelot/internal", "/workspace/grelot/internal/store/store.go", "/workspace/grelot", "/"} {
		t.Run(string(p), func(t *testing.T) {
			_, err := reserve(t, tf, bea.ID, p)
			e, ok := errors.AsType[*store.ReservationHeldError](err)
			if !ok {
				t.Fatalf("answered %v, want a ReservationHeldError", err)
			}
			if e.Holder != "ada" || e.ID != held.ID || e.Path != held.Path || e.Reason != "editing" || !e.Expires.Equal(held.Expires) {
				t.Errorf("the refusal names %+v, want ada's reservation %+v", e, held)
			}
		})
	}
	t.Run("nothing written", func(t *testing.T) {
		got, err := tf.Reservations().Reservations(t.Context(), bea.ID, store.Window{Limit: 10})
		if err != nil || len(got.Rows) != 0 {
			t.Errorf("the refused reservations wrote %+v, %v", got.Rows, err)
		}
		if subs := subscriptionsOfWho(t, tf, bea.ID); slices.ContainsFunc(keysOf(subs), func(k subKey) bool { return k.Reason == rule.ReasonHold }) {
			t.Errorf("a refused reservation wrote a hold row: %v", subs)
		}
	})
	t.Run("a sibling path is free", func(t *testing.T) {
		if _, err := reserve(t, tf, bea.ID, "/workspace/grelot/internalx"); err != nil {
			t.Errorf("a path sharing a prefix but not a folder was refused: %v", err)
		}
	})
	t.Run("the holder's own never refuse", func(t *testing.T) {
		if _, err := reserve(t, tf, ada.ID, "/workspace/grelot/internal/store"); err != nil {
			t.Errorf("ada's own overlapping reservation was refused: %v", err)
		}
	})
}

func keysOf(m map[subKey]rule.Level) []subKey {
	out := make([]subKey, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestAReservationHoldsUntilItsDeadlineAndItsHoldersLease(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		tf := newFile(t, nil)
		ada := register(t, tf, "k1", "s1", "ada")
		bea := register(t, tf, "k2", "s2", "bea")
		renewFor(t, tf, ada.ID, 2*time.Hour)
		renewFor(t, tf, bea.ID, 2*time.Hour)
		mustReserve(t, tf, ada.ID, "/workspace/grelot")
		tf.clock.advance(30 * time.Minute)
		if got := onPath(t, tf, "/workspace/grelot"); len(got.Held.Rows) != 0 {
			t.Errorf("a reservation past its deadline still reads held: %+v", got.Held.Rows)
		}
		if _, err := reserve(t, tf, bea.ID, "/workspace/grelot"); err != nil {
			t.Errorf("a reservation past its deadline refused another: %v", err)
		}
	})
	t.Run("dormant holder", func(t *testing.T) {
		tf := newFile(t, nil)
		ada := register(t, tf, "k1", "s1", "ada")
		mustReserve(t, tf, ada.ID, "/workspace/grelot")
		tf.clock.advance(defaultLease - time.Minute)
		bea := register(t, tf, "k2", "s2", "bea")
		tf.clock.advance(time.Minute)
		if _, err := reserve(t, tf, bea.ID, "/workspace/grelot"); err != nil {
			t.Errorf("a dormant holder's reservation refused another: %v", err)
		}
		if _, err := tf.Reservations().Renew(t.Context(), 1, ada.ID, tf.now().Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a dormant holder renewed: %v", err)
		}
	})
}

func TestRenewAndRelease(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	bea := register(t, tf, "k2", "s2", "bea")
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot/a.go")
	t.Run("only the holder renews", func(t *testing.T) {
		if _, err := tf.Reservations().Renew(t.Context(), r.ID, bea.ID, tf.now().Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another identity's renew answered %v, want ErrNotFound", err)
		}
		got, err := tf.Reservations().Renew(t.Context(), r.ID, ada.ID, tf.now().Add(time.Hour))
		if err != nil || !got.Reservation.Expires.Equal(tf.now().Add(time.Hour)) || got.Names[ada.ID].Name != "ada" {
			t.Errorf("Renew = %+v, %v", got, err)
		}
	})
	t.Run("only the holder releases", func(t *testing.T) {
		if err := tf.Reservations().Release(t.Context(), r.ID, bea.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another identity's release answered %v, want ErrNotFound", err)
		}
		if err := tf.Reservations().Release(t.Context(), r.ID, ada.ID); err != nil {
			t.Fatalf("Release: %v", err)
		}
		if err := tf.Reservations().Release(t.Context(), r.ID, ada.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a second release answered %v, want ErrNotFound", err)
		}
		if _, err := tf.Reservations().Renew(t.Context(), r.ID, ada.ID, tf.now().Add(time.Hour)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a renew of a released reservation answered %v, want ErrNotFound", err)
		}
	})
}

func TestAFreedPathShowsItsPreviousHolder(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	bea := register(t, tf, "k2", "s2", "bea")
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot/internal")
	tf.clock.advance(time.Minute)
	if err := tf.Reservations().Release(t.Context(), r.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	want := store.Released{FreedSince: tf.now(), Path: r.Path, Reason: store.FreedReleased, ID: r.ID, LastHolder: ada.ID}
	for _, p := range []ids.WorkPath{"/workspace/grelot", "/workspace/grelot/internal", "/workspace/grelot/internal/x.go"} {
		got := onPath(t, tf, p)
		if len(got.Held.Rows) != 0 || len(got.Released) != 1 || got.Released[0] != want {
			t.Errorf("OnPath(%s) = %+v, want only the released row %+v", p, got, want)
		}
	}
	if got := onPath(t, tf, "/workspace/other"); len(got.Released) != 0 {
		t.Errorf("a path the released row does not overlap lists it: %+v", got.Released)
	}
	bea2 := mustReserve(t, tf, bea.ID, "/workspace/grelot/internal/store")
	got := onPath(t, tf, "/workspace/grelot/internal")
	if len(got.Released) != 0 || !slices.Equal(heldIDs(got.Held.Rows), []ids.Reservation{bea2.ID}) {
		t.Errorf("after a new overlapping reservation OnPath = %+v; want bea's alone, the released row deleted", got)
	}
}

// A released row stays out of a path's read while a hold overlapping it
// is held, and the root's read answers each row once.
func TestPathHidesOverlappingReleasesAndListsRootOnce(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	outer := mustReserve(t, tf, ada.ID, "/workspace/grelot")
	inner := mustReserve(t, tf, ada.ID, "/workspace/grelot/internal")
	if err := tf.Reservations().Release(t.Context(), inner.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []ids.WorkPath{"/workspace/grelot", "/workspace/grelot/internal", "/"} {
		if got := onPath(t, tf, p); len(got.Released) != 0 || !slices.Equal(heldIDs(got.Held.Rows), []ids.Reservation{outer.ID}) {
			t.Errorf("OnPath(%s) = %+v, want the outer hold alone", p, got)
		}
	}
	if err := tf.Reservations().Release(t.Context(), outer.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if got := onPath(t, tf, "/workspace/grelot/internal"); len(got.Held.Rows) != 0 || len(got.Released) != 2 {
		t.Errorf("with no hold left OnPath = %+v, want both released rows", got)
	}
	root := mustReserve(t, tf, ada.ID, "/")
	if got := onPath(t, tf, "/"); len(got.Released) != 0 || !slices.Equal(heldIDs(got.Held.Rows), []ids.Reservation{root.ID}) {
		t.Errorf("OnPath(/) = %+v, want the root's hold once", got)
	}
}

func TestByeAndReservations(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot/a.go")
	t.Run("refused while holding", func(t *testing.T) {
		if err := tf.Agents().Retire(t.Context(), ada.ID); !errors.Is(err, store.ErrHoldsWork) {
			t.Fatalf("Retire answered %v, want ErrHoldsWork", err)
		}
		me, err := tf.Agents().Me(t.Context(), store.MeQuery{KeyID: "k1", Session: "s1"})
		if err != nil || me.State != store.StateLive || !slices.Equal(heldIDs(me.Reservations), []ids.Reservation{r.ID}) {
			t.Errorf("after the refusal Me = %+v, %v; want ada live, holding reservation %d", me, err, r.ID)
		}
		if got := onPath(t, tf, r.Path); len(got.Held.Rows) != 1 || len(got.Released) != 0 {
			t.Errorf("the refusal freed the reservation: %+v", got)
		}
	})
	t.Run("retires after the release", func(t *testing.T) {
		if err := tf.Reservations().Release(t.Context(), r.ID, ada.ID); err != nil {
			t.Fatal(err)
		}
		if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
			t.Fatalf("Retire: %v", err)
		}
		got := onPath(t, tf, r.Path)
		if len(got.Released) != 1 || got.Released[0].LastHolder != ada.ID {
			t.Fatalf("OnPath = %+v, want the released row naming ada's id", got)
		}
		named, err := tf.Identities().Names(t.Context(), []ids.Identity{ada.ID})
		if err != nil || named[ada.ID] != (store.Named{Name: "ada", Retired: store.FreedReleased}) {
			t.Errorf("the released row's holder reads %+v, %v; want ada, retired", named, err)
		}
		if subs := subscriptionsOfWho(t, tf, ada.ID); len(subs) != 0 {
			t.Errorf("the retirement left subscription rows: %v", subs)
		}
	})
}

func TestARetirementFreesAReservationPastItsDeadline(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	renewFor(t, tf, ada.ID, 2*time.Hour)
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot/a.go")
	tf.clock.advance(time.Hour)
	if err := tf.Agents().Retire(t.Context(), ada.ID); err != nil {
		t.Fatalf("a reservation past its deadline held the retirement back: %v", err)
	}
	got := onPath(t, tf, r.Path)
	want := store.Released{FreedSince: r.Expires, Path: r.Path, Reason: store.FreedExpired, ID: r.ID, LastHolder: ada.ID}
	if len(got.Held.Rows) != 0 || len(got.Released) != 1 || got.Released[0] != want {
		t.Errorf("OnPath = %+v, want %+v", got, want)
	}
}

func TestReservationsShowTheCurrentName(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	bea := register(t, tf, "k2", "s2", "bea")
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot")
	if err := renameTo(t, tf, ada.ID, "ann"); err != nil {
		t.Fatal(err)
	}
	got, err := tf.Reservations().Renew(t.Context(), r.ID, ada.ID, tf.now().Add(time.Hour))
	if err != nil || got.Names[ada.ID].Name != "ann" {
		t.Errorf("Renew names %+v, %v; want ann", got.Names, err)
	}
	_, err = reserve(t, tf, bea.ID, "/workspace/grelot/x")
	if e, ok := errors.AsType[*store.ReservationHeldError](err); !ok || e.Holder != "ann" {
		t.Errorf("the refusal answered %v, want it naming ann", err)
	}
}

func TestHolders(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	bea := register(t, tf, "k2", "s2", "bea")
	cid := register(t, tf, "k3", "s3", "cid")
	top := mustReserve(t, tf, ada.ID, "/workspace/grelot/internal")
	file := mustReserve(t, tf, bea.ID, "/workspace/other/a.go")
	mustReserve(t, tf, cid.ID, "/workspace/grelot/cmd")
	got, err := tf.Reservations().Holders(t.Context(), []ids.WorkPath{"/workspace/grelot/internal/x.go", "/workspace/grelot/internal/y.go", "/workspace/other/a.go", "/workspace/grelot"}, cid.ID)
	if err != nil || !slices.Equal(heldIDs(got), []ids.Reservation{top.ID, file.ID}) {
		t.Errorf("Holders = %+v, %v; want ada's folder once and bea's file, never a path under one asked or the caller's own", got, err)
	}
	if got, _ := tf.Reservations().Holders(t.Context(), []ids.WorkPath{"/workspace/grelot/internal/x.go"}, ada.ID); len(got) != 0 {
		t.Errorf("the caller's own reservation is listed: %+v", got)
	}
}

func TestReservationsPage(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	var all []ids.Reservation
	for _, p := range []ids.WorkPath{"/workspace/a", "/workspace/b", "/workspace/c"} {
		all = append(all, mustReserve(t, tf, ada.ID, p).ID)
	}
	first, err := tf.Reservations().Reservations(t.Context(), ada.ID, store.Window{Limit: 2, As: ada.ID})
	if err != nil || !slices.Equal(heldIDs(first.Rows), all[:2]) || first.Next == nil || first.Total != 3 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	second, err := tf.Reservations().Reservations(t.Context(), ada.ID, store.Window{After: first.Next, Limit: 2, As: ada.ID})
	if err != nil || !slices.Equal(heldIDs(second.Rows), all[2:]) || second.Next != nil || second.Prev == nil {
		t.Errorf("second page = %+v, %v", second, err)
	}
}

func TestHoldSubscriptionsFollowReservations(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	key := holdKey(int64(ada.ID), "/workspace/grelot/a.go")
	one := mustReserve(t, tf, ada.ID, "/workspace/grelot/a.go")
	two := mustReserve(t, tf, ada.ID, "/workspace/grelot/a.go")
	if got, ok := subscriptionsOfWho(t, tf, ada.ID)[key]; !ok || got != rule.LevelMentions {
		t.Fatalf("a reservation wrote no hold row at mentions: %v", subscriptionsOfWho(t, tf, ada.ID))
	}
	if err := tf.Reservations().Release(t.Context(), one.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := subscriptionsOfWho(t, tf, ada.ID)[key]; !ok {
		t.Error("releasing one of two reservations on the path dropped the hold row")
	}
	if err := tf.Reservations().Release(t.Context(), two.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := subscriptionsOfWho(t, tf, ada.ID)[key]; ok {
		t.Error("the last release left the hold row")
	}
}

func TestDelegatesAndReservations(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s-ada", "ada")
	bea := register(t, tf, "k2", "s-bea", "bea")
	spawn := func(label ids.Name, secret string) ids.Identity {
		t.Helper()
		if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: label, TTL: 30 * time.Minute, Link: store.HashLink(secret), Parent: ada.ID}); err != nil {
			t.Fatal(err)
		}
		got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(secret)), KeyID: "k1", Session: "s-" + secret})
		if err != nil {
			t.Fatal(err)
		}
		return got.Identity.ID
	}
	sub := spawn("review", "one")
	mustReserve(t, tf, ada.ID, "/workspace/grelot")
	t.Run("a delegate reserves under its parent", func(t *testing.T) {
		if _, err := reserve(t, tf, sub, "/workspace/grelot/a.go"); err != nil {
			t.Errorf("the delegate's reservation under its parent's was refused: %v", err)
		}
		if got, _ := tf.Reservations().Holders(t.Context(), []ids.WorkPath{"/workspace/grelot/b.go"}, sub); len(got) != 0 {
			t.Errorf("Holders lists the delegate's parent: %+v", got)
		}
	})
	t.Run("bye refused while a delegate holds", func(t *testing.T) {
		if err := tf.Reservations().Release(t.Context(), 1, ada.ID); err != nil {
			t.Fatal(err)
		}
		if err := tf.Agents().Retire(t.Context(), ada.ID); !errors.Is(err, store.ErrHoldsWork) {
			t.Errorf("Retire answered %v, want ErrHoldsWork for the delegate's reservation", err)
		}
	})
	t.Run("revoke frees the delegate's holds", func(t *testing.T) {
		if _, err := tf.Agents().Revoke(t.Context(), ada.ID, "review"); err != nil {
			t.Fatal(err)
		}
		got := onPath(t, tf, "/workspace/grelot/a.go")
		mine := slices.IndexFunc(got.Released, func(r store.Released) bool { return r.LastHolder == sub })
		if len(got.Held.Rows) != 0 || mine < 0 || got.Released[mine].Reason != store.FreedDelegateRevoked || got.Released[mine].Path != "/workspace/grelot/a.go" {
			t.Errorf("after the revoke OnPath = %+v, want the delegate's released row on a.go, delegate_revoked", got)
		}
	})
	t.Run("the parent's session end frees them", func(t *testing.T) {
		other := spawn("build", "two")
		mustReserve(t, tf, other, "/workspace/grelot/cmd")
		if err := tf.Hooks().Lifecycle(t.Context(), ada.ID, store.EventSessionEnd, ""); err != nil {
			t.Fatal(err)
		}
		got := onPath(t, tf, "/workspace/grelot/cmd")
		if len(got.Released) != 1 || got.Released[0].Reason != store.FreedSessionEnded {
			t.Errorf("after the session end OnPath = %+v, want session_ended", got)
		}
		if _, err := reserve(t, tf, bea.ID, "/workspace/grelot/cmd"); err != nil {
			t.Errorf("the freed path was refused: %v", err)
		}
	})
}

func TestRestartKeepsReservations(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	r := mustReserve(t, tf, ada.ID, "/workspace/grelot")
	freed := mustReserve(t, tf, ada.ID, "/workspace/other")
	if err := tf.Reservations().Release(t.Context(), freed.ID, ada.ID); err != nil {
		t.Fatal(err)
	}
	tf.reopen(t)
	if got := onPath(t, tf, "/workspace/grelot"); !slices.Equal(heldIDs(got.Held.Rows), []ids.Reservation{r.ID}) {
		t.Errorf("after a restart the held reservation reads %+v", got)
	}
	if got := onPath(t, tf, "/workspace/other"); len(got.Released) != 1 {
		t.Errorf("after a restart the released row reads %+v", got)
	}
}

func TestReservationCodecsGolden(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bolttabletest.GoldenValues(t, holdCodec, "testdata/reservation.golden", map[string]reservationRow{
		"plain": {Expires: at, Path: "/workspace/grelot", Reason: "editing", Holder: 2},
		"task":  {Expires: at, Path: "/workspace/grelot/a.go", Reason: "fix", Holder: 2, Task: 31},
	})
	bolttabletest.GoldenValues(t, releasedCodec, "testdata/released.golden", map[string]releasedRow{
		"released": {FreedSince: at, Path: "/workspace/grelot", Reason: store.FreedReleased, LastHolder: 2},
		"task":     {FreedSince: at, Path: "/workspace/grelot/a.go", Reason: store.FreedExpired, LastHolder: 2, Task: 31},
	})
}
