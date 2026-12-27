//go:build linux

package store

import (
	"errors"
	"testing"
	"time"
)

// expiring counts the identity_expiring events id was sent.
func expiring(t *testing.T, s *Store, id uint64) (n int) {
	t.Helper()
	for _, d := range deliveriesTo(t, s, id) {
		if d.Kind == kindIdentityExpiring {
			n++
		}
	}
	return n
}

// fullLease gives id the lease its first request would, so that a later one
// has no lease to write.
func fullLease(t *testing.T, s *Store, id uint64) {
	t.Helper()
	editIdentity(t, s, id, func(r *identityRow) {
		r.TTL, r.Lease = identityPolicy.max, lease{Expires: s.now().Add(identityPolicy.max)}
	})
}

// watchFor sends name's standing waits every four minutes for d, sweeping
// before and after each as the running sweeper would.
func watchFor(t *testing.T, s *Store, clk *clock, name string, d time.Duration) {
	t.Helper()
	for end := clk.now().Add(d); clk.now().Before(end); {
		clk.advance(4 * time.Minute)
		mustSweep(t, s)
		if _, err := s.Watcher(t.Context(), plain(name)); err != nil {
			t.Fatalf("Watcher at %v: %v", clk.now(), err)
		}
		mustSweep(t, s)
	}
}

func TestWatcher_keepsItsIdentityUnwarned(t *testing.T) {
	// A quiet agent whose watcher runs can still be woken, so it keeps its
	// name for as long as the watcher asks, however short its first lease.
	for _, ttl := range []time.Duration{15 * time.Minute, 24 * time.Hour} {
		t.Run(ttl.String(), func(t *testing.T) {
			s, clk := openClockStore(t)
			r := registration(sess("alpha"), "alpha", envA())
			r.TTL = ttl
			a := mustRegister(t, s, r)
			watchFor(t, s, clk, "alpha", 50*time.Hour)
			if n := expiring(t, s, a.ID); n != 0 {
				t.Errorf("%d expiry warnings to an agent whose watcher runs, want none", n)
			}
		})
	}
}

func TestWatcher_commitsAtMostOnceAnHour(t *testing.T) {
	s, clk := openClockStore(t)
	r := registration(sess("alpha"), "alpha", envA())
	r.TTL = 24 * time.Hour
	mustRegister(t, s, r)
	commits := func() uint64 {
		t.Helper()
		start := commitCount(t, s)
		if _, err := s.Watcher(t.Context(), plain("alpha")); err != nil {
			t.Fatal(err)
		}
		return commitCount(t, s) - start
	}
	clk.advance(time.Hour - time.Second)
	if n := commits(); n != 0 {
		t.Errorf("%d commits before an hour has passed, want none", n)
	}
	clk.advance(time.Second)
	if n := commits(); n != 1 {
		t.Errorf("%d commits after an hour, want 1", n)
	}
	if n := commits(); n != 0 {
		t.Errorf("%d commits right after the renewal, want none", n)
	}
}

func TestWatcher_onceItStopsTheAgentIsAskedAndEndsADayLater(t *testing.T) {
	s, clk := openClockStore(t)
	a := regAt(t, s, "alpha")
	watchFor(t, s, clk, "alpha", 12*time.Hour)
	end := getIdentity(t, s, a.ID).Lease.Expires
	if left := end.Sub(clk.now()); left > 24*time.Hour || left <= 23*time.Hour {
		t.Errorf("%s left when the watcher stops, want 23 to 24 h", left)
	}
	clk.set(end.Add(-30 * time.Minute))
	mustSweep(t, s)
	mustSweep(t, s)
	if n := expiring(t, s, a.ID); n != 1 {
		t.Errorf("%d warnings in the last half hour, want 1", n)
	}
	clk.set(end)
	mustSweep(t, s)
	if row := getIdentity(t, s, a.ID); row.State != stateDormant {
		t.Errorf("state %s at the lease's end, want dormant", row.State)
	}
}

func TestWatcher_startedAfterTheWarningStillKeepsIt(t *testing.T) {
	s, clk := openClockStore(t)
	a := regAt(t, s, "alpha")
	clk.set(a.Expires.Add(-10 * time.Minute))
	mustSweep(t, s)
	if n := expiring(t, s, a.ID); n != 1 {
		t.Fatalf("%d warnings to a silent agent in its last half hour, want 1", n)
	}
	watchFor(t, s, clk, "alpha", 30*time.Hour)
	if row := getIdentity(t, s, a.ID); row.State != stateLive {
		t.Errorf("state %s while the watcher runs, want live", row.State)
	}
}

func TestPending_heldOpenRecordsNothingOnceItsSessionEnded(t *testing.T) {
	s, _ := openClockStore(t)
	a := regAt(t, s, "alpha")
	held := Caller{Session: sess("alpha"), Held: true}
	if _, err := s.Pending(t.Context(), held, 0); err != nil {
		t.Fatalf("a held poll of a running session: %v", err)
	}
	if err := s.EndSession(t.Context(), sess("alpha")); err != nil {
		t.Fatal(err)
	}
	before := getIdentity(t, s, a.ID)
	_, pending := s.Pending(t.Context(), held, 0)
	_, inbox := s.Inbox(t.Context(), held, 0)
	_, _, woken := s.Woken(t.Context(), held, 0)
	for name, err := range map[string]error{"Pending": pending, "Inbox": inbox, "Woken": woken} {
		if !errors.Is(err, ErrSessionEnded) {
			t.Errorf("%s held past the session's end: %v, want ErrSessionEnded", name, err)
		}
	}
	if got := getIdentity(t, s, a.ID); !got.Ended || !got.Lease.Expires.Equal(before.Lease.Expires) {
		t.Errorf("ended %v expires %v after the held requests, want them unmoved, %v", got.Ended, got.Lease.Expires, before.Lease.Expires)
	}
}

func TestSet_aDeclaredTTLHoldsUntilTheNextRequest(t *testing.T) {
	s, clk := openClockStore(t)
	regAt(t, s, "alpha")
	clk.advance(10 * time.Minute)
	got, err := s.Set(t.Context(), Keyed{}, plain("alpha"), Change{TTL: time.Hour, Where: new(envA())})
	if err != nil {
		t.Fatal(err)
	}
	if want := clk.now().Add(time.Hour); !got.Expires.Equal(want) {
		t.Errorf("expires %v after a set with an hour, want %v", got.Expires, want)
	}
	clk.advance(time.Minute)
	if got, err = s.Seen(t.Context(), plain("alpha")); err != nil {
		t.Fatal(err)
	}
	if want := clk.now().Add(24 * time.Hour); !got.Expires.Equal(want) {
		t.Errorf("expires %v after the next request, want a day from it, %v", got.Expires, want)
	}
}

func TestInbox_answersWithTheRenewedLease(t *testing.T) {
	s, clk := openClockStore(t)
	regAt(t, s, "alpha")
	clk.advance(time.Hour)
	p, err := s.Inbox(t.Context(), plain("alpha"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := clk.now().Add(24 * time.Hour); !p.Identity.Expires.Equal(want) {
		t.Errorf("the inbox answers with expiry %v, want the renewed %v", p.Identity.Expires, want)
	}
}

func TestWatcher_leftByAClosedSessionKeepsNothing(t *testing.T) {
	s, clk := openClockStore(t)
	a := regAt(t, s, "alpha")
	if err := s.EndSession(t.Context(), sess("alpha")); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		clk.advance(10 * time.Minute)
		_, _ = s.Watcher(t.Context(), plain("alpha"))
		mustSweep(t, s)
	}
	if row := getIdentity(t, s, a.ID); row.State != stateDormant {
		t.Errorf("state %s an hour after the session's end, want dormant", row.State)
	}
}

func TestLease_aDelegatesOwnRequestsNeverExtendIt(t *testing.T) {
	s, clk := openClockStore(t)
	_, d := delegateOf(t, s, "parent", "review")
	clk.advance(10 * time.Minute)
	if _, err := s.Inbox(t.Context(), as(sess("parent"), d.Name), 0); err != nil {
		t.Fatal(err)
	}
	if got := getIdentity(t, s, d.ID).Lease.Expires; !got.Equal(d.Expires) {
		t.Errorf("expires %v after a request of its own, want its grant's %v", got, d.Expires)
	}
}
