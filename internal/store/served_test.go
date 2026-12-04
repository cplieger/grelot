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

func TestAck_aPageTokenFromAnotherIdentityIsRefusedAndMovesNothing(t *testing.T) {
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	direct(t, s, "alpha", "bravo", 1)
	page := mustInbox(t, s, sess("bravo"), 0)
	moved := registration(sess("bravo-2"), "bravo", envA())
	moved.TakeOver = true
	mustRegister(t, s, moved)
	charlie := mustRegister(t, s, registration(sess("bravo"), "charlie", envA(), "/workspace/charlie"))
	direct(t, s, "alpha", "charlie", 1)

	_, _, err := s.Ack(t.Context(), Keyed{}, plain("bravo"), page.Entries[0].Seq, page.Token)
	wantRefusal(t, err, KindConflict, whyPageIdentity)
	if row := getIdentity(t, s, charlie.ID); row.Read != 0 {
		t.Errorf("charlie's read %d after a refused ack, want 0", row.Read)
	}
	if n := total(mustStatus(t, s, plain("bravo")).Unread); n != 1 {
		t.Errorf("charlie has %d unread after a refused ack, want 1", n)
	}

	own := mustInbox(t, s, sess("bravo"), 0)
	if a, _, err := s.Ack(t.Context(), Keyed{}, plain("bravo"), own.Entries[0].Seq, own.Token); err != nil || a.Read != own.Entries[0].Seq {
		t.Fatalf("ack with charlie's own token: %+v %v", a, err)
	}
	direct(t, s, "alpha", "charlie", 1)
	if a, _, err := s.Ack(t.Context(), Keyed{}, plain("bravo"), 1<<62, ""); err != nil || total(a.Left) != 0 {
		t.Errorf("a token-less ack: %+v %v, want today's ack of everything", a, err)
	}
}

func TestInbox_concurrentFirstReadersCommitOnce(t *testing.T) {
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 1)
	c := Caller{Session: sess("bravo")}
	for range 2 {
		if _, write, err := s.inboxRead(t.Context(), c, defaultInboxLimit); err != nil || !write {
			t.Fatalf("first read: write %v err %v, want a write for a new page", write, err)
		}
	}
	start := commitCount(t, s)
	first, err := s.inboxServe(t.Context(), c, defaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.inboxServe(t.Context(), c, defaultInboxLimit)
	if err != nil {
		t.Fatal(err)
	}
	if n := commitCount(t, s) - start; n != 1 {
		t.Errorf("two readers of the same new page committed %d times, want one", n)
	}
	if second.Token != first.Token || len(second.Entries) != 1 {
		t.Errorf("the second reader got token %q and %d entries, want %q and the page", second.Token, len(second.Entries), first.Token)
	}
}

func TestPending_countsWhatIsPastReadAndRecordsNoPage(t *testing.T) {
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	bravo := regAt(t, s, "bravo", "/workspace/bravo")
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 2)
	got, err := s.Pending(t.Context(), plain("bravo"), 0)
	if err != nil || got.Wake() != 2 {
		t.Fatalf("Pending: %+v %v, want two wake deliveries", got, err)
	}
	if row := getIdentity(t, s, bravo.ID); row.Served != row.Read {
		t.Errorf("served %d after Pending, want it left at read %d", row.Served, row.Read)
	}
	if mustStatus(t, s, plain("bravo")).Unacked {
		t.Error("status after Pending reports an unacked page, though no page was served")
	}
}

func TestInbox_aPageSaysWhetherAnEarlierPageWasStillUnacked(t *testing.T) {
	s, _ := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 2)
	if mustInbox(t, s, sess("bravo"), 0).Unacked {
		t.Error("the first page reports an earlier unacked page")
	}
	retry := mustInbox(t, s, sess("bravo"), 1)
	if !retry.Unacked {
		t.Error("a retry after an unacked page does not report it")
	}
	mustAck(t, s, sess("bravo"), retry.Entries[0].Seq)
	if !mustInbox(t, s, sess("bravo"), 0).Unacked {
		t.Error("a page after a smaller ack does not report the earlier page's message still unread")
	}
	readAll(t, s, "bravo")
	direct(t, s, "alpha", "bravo", 1)
	if mustInbox(t, s, sess("bravo"), 0).Unacked {
		t.Error("a page after every served message was acked reports an earlier unacked page")
	}
}

func TestPending_concurrentFirstPollersCommitOnce(t *testing.T) {
	s, clk := openClockStore(t)
	regAt(t, s, "alpha", "/workspace/alpha")
	regAt(t, s, "bravo", "/workspace/bravo")
	direct(t, s, "alpha", "bravo", 1)
	clk.advance(lastSeenEvery)
	c := Caller{Session: sess("bravo")}
	for range 2 {
		if _, write, err := s.pendingRead(t.Context(), c); err != nil || !write {
			t.Fatalf("first read: write %v err %v, want a write for a due last_seen", write, err)
		}
	}
	start := commitCount(t, s)
	for range 2 {
		if got, err := s.pendingWrite(t.Context(), c); err != nil || got.Wake() != 1 {
			t.Fatalf("pendingWrite: %+v %v, want one wake delivery", got, err)
		}
	}
	if n := commitCount(t, s) - start; n != 1 {
		t.Errorf("two pollers due the same last_seen committed %d times, want one", n)
	}
}
