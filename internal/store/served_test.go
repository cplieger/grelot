//go:build !windows

package store

import (
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func mustStatus(t *testing.T, s *Store, c Caller) Status {
	t.Helper()
	st, err := s.Status(t.Context(), c)
	if err != nil {
		t.Fatalf("Status(%+v): %v", c, err)
	}
	return st
}

func TestInbox_recordsTheHighestSeqItServedAndStatusSaysThePageIsUnacked(t *testing.T) {
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	bravo := regAt(t, s, "bravo", "/workspace/bravo")
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 2)
	if mustStatus(t, s, plain("bravo")).Unacked {
		t.Fatal("status reports an unacked page before any inbox served one")
	}

	first := mustInbox(t, s, sess("bravo"), 1)
	if got := getIdentity(t, s, bravo.ID).Served; got != first.Entries[0].Seq {
		t.Errorf("served %d after a page of one, want its seq %d", got, first.Entries[0].Seq)
	}
	if first.Token == "" {
		t.Error("a page with entries carries no token")
	}
	if !mustStatus(t, s, plain("bravo")).Unacked {
		t.Error("status after an unacked page does not say so")
	}
	mustAck(t, s, sess("bravo"), first.Entries[0].Seq)
	if mustStatus(t, s, plain("bravo")).Unacked {
		t.Error("status after the page's ack still reports it unacked: only the next, never served, message is unread")
	}
	whole := mustInbox(t, s, sess("bravo"), 0)
	if got := getIdentity(t, s, bravo.ID).Served; got != whole.Entries[0].Seq || whole.Token != first.Token {
		t.Errorf("served %d token %q, want %d and the same token %q for the same identity", got, whole.Token, whole.Entries[0].Seq, first.Token)
	}
}

func TestInbox_anUnchangedPageWritesNothing(t *testing.T) {
	s, clk := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	direct(t, s, "alpha", "bravo", 1)
	mustInbox(t, s, sess("bravo"), 0)
	start := commitCount(t, s)
	clk.advance(time.Minute)
	mustInbox(t, s, sess("bravo"), 0)
	if n := commitCount(t, s) - start; n != 0 {
		t.Errorf("a second inbox of the same page committed %d times, want none", n)
	}
	direct(t, s, "alpha", "bravo", 1)
	start = commitCount(t, s)
	mustInbox(t, s, sess("bravo"), 0)
	if n := commitCount(t, s) - start; n != 1 {
		t.Errorf("an inbox serving a new message committed %d times, want one", n)
	}
}

func TestStatus_aServedPageWhoseDeliveriesExpiredIsNotUnacked(t *testing.T) {
	clk := &clock{t: testNow}
	s, err := Open(filepath.Join(t.TempDir(), "grelot.db"), &Options{
		Logger: slog.New(newLogSink()), Now: clk.now, ThreadTTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 1)
	mustInbox(t, s, sess("bravo"), 0)
	clk.advance(11 * time.Minute)
	if mustStatus(t, s, plain("bravo")).Unacked {
		t.Error("status reports an unacked page whose only delivery expired")
	}
}

func TestInbox_aTakeOverKeepsTheTokenAndANewIdentityOrStoreGetsAnother(t *testing.T) {
	tokenOf := func(s *Store, name string) string {
		direct(t, s, "alpha", name, 1)
		return mustInbox(t, s, sess(name), 0).Token
	}
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	before := tokenOf(s, "bravo")
	moved := registration(sess("bravo-2"), "bravo", envA())
	moved.TakeOver = true
	mustRegister(t, s, moved)
	if got := mustInbox(t, s, sess("bravo-2"), 0).Token; got != before {
		t.Errorf("token after a take-over %q, want the moved identity's %q", got, before)
	}

	other, _ := openClockStore(t)
	regAt(t, other, "alpha", "/workspace/alpha")
	regAt(t, other, "bravo", "/workspace/bravo")
	if got := tokenOf(other, "bravo"); got == before {
		t.Errorf("a second store's identity with the same id and clock has token %q, the first store's", got)
	}
}
