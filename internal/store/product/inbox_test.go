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

// inbox is who's inbox page in w, read as who.
func inbox(t *testing.T, tf *testFile, who ids.Identity, w store.Window) store.InboxPage {
	t.Helper()
	w.As = who
	got, err := tf.Messages().Inbox(t.Context(), who, w)
	if err != nil {
		t.Fatalf("Inbox of %d: %v", who, err)
	}
	return got
}

// ack acks page p for who as its page token names it.
func ack(t *testing.T, tf *testFile, who ids.Identity, p *store.InboxPage) {
	t.Helper()
	a := store.Ack{At: tf.clock.now(), Head: p.Head}
	if rows := p.Page.Rows; len(rows) > 0 {
		a.Lo, a.Hi = rows[0].Seq, rows[len(rows)-1].Seq
	}
	for _, n := range p.Notices {
		a.NoticeThrough = max(a.NoticeThrough, n.ID)
	}
	if err := tf.Messages().Ack(t.Context(), who, a); err != nil {
		t.Fatalf("Ack for %d: %v", who, err)
	}
}

func seqsOf(ms []store.Message) []uint64 {
	out := make([]uint64, len(ms))
	for i := range ms {
		out[i] = ms[i].Seq
	}
	return out
}

func me(t *testing.T, tf *testFile, id ids.Identity) store.Me {
	t.Helper()
	got, err := tf.Agents().Me(t.Context(), store.MeQuery{ID: id})
	if err != nil {
		t.Fatalf("Me of %d: %v", id, err)
	}
	return got
}

// unread posts n roots from a in path p naming b, so b holds n woken
// unread deliveries.
func unread(t *testing.T, tf *testFile, a ids.Identity, n int, b ids.Name) {
	t.Helper()
	for range n {
		post(t, tf, root(a, at("/workspace/x"), rule.WakeNames, b))
	}
}

func TestInboxListsUnreadInSeqOrder(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	unread(t, tf, a.ID, 3, "bb")
	first := inbox(t, tf, b.ID, store.Window{Limit: 2})
	if got := seqsOf(first.Page.Rows); !slices.Equal(got, []uint64{1, 2}) || first.Page.Total != 3 || first.Page.Offset != 0 || first.Page.Next == nil {
		t.Fatalf("page 1 lists seqs %v of %d at %d, next %x; want [1 2] of 3 at 0", got, first.Page.Total, first.Page.Offset, first.Page.Next)
	}
	if n, ok := first.Names[a.ID]; !ok || n.Name != "aa" {
		t.Errorf("the page names %v, want the sender's current name", first.Names)
	}
	second := inbox(t, tf, b.ID, store.Window{After: first.Page.Next, Limit: 2})
	if got := seqsOf(second.Page.Rows); !slices.Equal(got, []uint64{3}) || second.Page.Offset != 2 || second.Page.Prev == nil {
		t.Errorf("page 2 lists seqs %v at %d, want [3] at 2 with a prev", got, second.Page.Offset)
	}
	t.Run("a read writes nothing", func(t *testing.T) {
		again := inbox(t, tf, b.ID, store.Window{Limit: 2})
		if !slices.Equal(seqsOf(again.Page.Rows), seqsOf(first.Page.Rows)) || again.Page.Total != 3 {
			t.Errorf("a repeated read lists %v of %d, want the same page", seqsOf(again.Page.Rows), again.Page.Total)
		}
		if m := me(t, tf, b.ID); !m.LastRead.IsZero() || m.Unread.Wake != 3 {
			t.Errorf("after reads alone, last read is %v and %d wake unread, want none and 3", m.LastRead, m.Unread.Wake)
		}
	})
}

// span is the seqs lo to hi.
func span(lo, hi uint64) []uint64 {
	var out []uint64
	for s := lo; s <= hi; s++ {
		out = append(out, s)
	}
	return out
}

func TestTheGuardedAck(t *testing.T) {
	setup := func(t *testing.T) (*testFile, ids.Identity, store.InboxPage) {
		tf := newFile(t, nil)
		a := agent(t, tf, "aa", "/workspace/a")
		b := agent(t, tf, "bb", "/workspace/b")
		unread(t, tf, a.ID, 120, "bb")
		return tf, b.ID, inbox(t, tf, b.ID, store.Window{Limit: 50})
	}
	t.Run("an ack of page 2 leaves page 1 unread", func(t *testing.T) {
		tf, b, page1 := setup(t)
		page2 := inbox(t, tf, b, store.Window{After: page1.Page.Next, Limit: 50})
		ack(t, tf, b, &page2)
		got := inbox(t, tf, b, store.Window{Limit: 200})
		if want := append(span(1, 50), span(101, 120)...); got.Page.Total != 70 || !slices.Equal(seqsOf(got.Page.Rows), want) {
			t.Errorf("after page 2's ack the inbox lists %d unread, seqs %v; want 70: 1 to 50 and 101 to 120", got.Page.Total, seqsOf(got.Page.Rows))
		}
	})
	t.Run("page 1's next after its ack", func(t *testing.T) {
		tf, b, page1 := setup(t)
		ack(t, tf, b, &page1)
		got := inbox(t, tf, b, store.Window{After: page1.Page.Next, Limit: 50})
		if got.Page.Offset != 0 || got.Page.Total != 70 || got.Page.Prev != nil || !slices.Equal(seqsOf(got.Page.Rows), span(51, 100)) {
			t.Errorf("page 1's next answers offset %d of %d, prev %x; want 51 to 100 at 0 of 70 and no prev", got.Page.Offset, got.Page.Total, got.Page.Prev)
		}
	})
	t.Run("page 1's next unacked", func(t *testing.T) {
		tf, b, page1 := setup(t)
		got := inbox(t, tf, b, store.Window{After: page1.Page.Next, Limit: 50})
		if got.Page.Offset != 50 || got.Page.Total != 120 || got.Page.Prev == nil || !slices.Equal(seqsOf(got.Page.Rows), span(51, 100)) {
			t.Errorf("page 2 answers offset %d of %d, prev %x; want 51 to 100 at 50 of 120 with a prev", got.Page.Offset, got.Page.Total, got.Page.Prev)
		}
	})
}

func TestTheLastRead(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := register(t, tf, "k1", "s1", "bb")
	unread(t, tf, a.ID, 1, "bb")
	if got := me(t, tf, b.ID).LastRead; !got.IsZero() {
		t.Fatalf("a new identity's last read is %v, want none", got)
	}
	tf.clock.advance(time.Minute)
	page := inbox(t, tf, b.ID, store.Window{Limit: 50})
	ack(t, tf, b.ID, &page)
	acked := tf.clock.now()
	if got := me(t, tf, b.ID); !got.LastRead.Equal(acked) || got.Unread != (store.Unread{}) {
		t.Fatalf("after the ack, last read %v and unread %+v, want %v and none", got.LastRead, got.Unread, acked)
	}
	t.Run("a rename keeps it", func(t *testing.T) {
		if err := renameTo(t, tf, b.ID, "bb2"); err != nil {
			t.Fatal(err)
		}
		if got := me(t, tf, b.ID).LastRead; !got.Equal(acked) {
			t.Errorf("after a rename, last read %v, want %v", got, acked)
		}
	})
	t.Run("a take-over keeps it", func(t *testing.T) {
		moved := takeOver(t, tf, "k1", "s2", "bb2")
		if moved.ID != b.ID {
			t.Fatalf("the take-over answered %d, want %d", moved.ID, b.ID)
		}
		if got := me(t, tf, b.ID).LastRead; !got.Equal(acked) {
			t.Errorf("after a take-over, last read %v, want %v", got, acked)
		}
	})
	t.Run("a new identity on the session starts with none", func(t *testing.T) {
		if err := tf.Agents().Retire(t.Context(), b.ID); err != nil {
			t.Fatal(err)
		}
		fresh := register(t, tf, "k1", "s2", "bb3")
		if got := me(t, tf, fresh.ID).LastRead; !got.IsZero() {
			t.Errorf("a new identity's last read is %v, want none", got)
		}
	})
}

// A replace committed after the page's read leaves the page's ack of the
// original unread, stamped with the replace; the next page, which shows
// the replacement, marks it read.
func TestTheAckRace(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	c := agent(t, tf, "cc", "/workspace/c")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "cc"))
	page := inbox(t, tf, c.ID, store.Window{Limit: 50})
	tf.clock.advance(time.Second)
	replaced := tf.clock.now()
	if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, "fixed"))); err != nil {
		t.Fatal(err)
	}
	ack(t, tf, c.ID, &page)
	d := deliveryOf(t, tf, p.Message.ID, c.ID)
	if !d.Read.IsZero() || !d.ReplacedAt.Equal(replaced) {
		t.Fatalf("the ack of a page read before the replace left read %v and replaced_at %v, want unread and %v", d.Read, d.ReplacedAt, replaced)
	}
	next := inbox(t, tf, c.ID, store.Window{Limit: 50})
	if len(next.Page.Rows) != 1 || !next.Page.Rows[0].ReplacedAt.Equal(replaced) || next.Page.Rows[0].Subject != "fixed" {
		t.Fatalf("the next page lists %+v, want the replacement with its replaced_at", next.Page.Rows)
	}
	tf.clock.advance(time.Second)
	ack(t, tf, c.ID, &next)
	if d := deliveryOf(t, tf, p.Message.ID, c.ID); d.Read.IsZero() {
		t.Errorf("a page read after the replace and acked left the delivery unread")
	}
}

// A replace whose write began before the page's read but committed after
// it is not what the page shows: the page's ack leaves the replacement
// unread, though the replace read the clock before the read did.
func TestAnAckLeavesAReplaceItsReadCouldNotSeeUnread(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	c := agent(t, tf, "cc", "/workspace/c")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "cc"))
	// A replace of another post takes the clock's millisecond as its
	// stamp, so the raced replace below, read at the same clock time, is
	// stamped after the page's head: a clock order would mark it read.
	other := post(t, tf, root(a.ID, at("/workspace/y"), rule.WakeNone))
	if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, other.Message.ID, "first"))); err != nil {
		t.Fatal(err)
	}
	var page store.InboxPage
	err := tf.update(t.Context(), func(tx *bolttable.Tx) error {
		if _, err := replaceIn(tx, new(replacement(a.ID, p.Message.ID, "fixed"))); err != nil {
			return err
		}
		read := make(chan error, 1)
		go func() {
			var err error
			page, err = tf.Messages().Inbox(t.Context(), c.ID, store.Window{Limit: 50, As: c.ID})
			read <- err
		}()
		select {
		case err := <-read:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("the inbox read waited for the open write")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Page.Rows) != 1 || page.Page.Rows[0].Subject != "s" {
		t.Fatalf("the page read while the replace was open lists %+v, want the original", page.Page.Rows)
	}
	tf.clock.advance(time.Minute)
	ack(t, tf, c.ID, &page)
	if d := deliveryOf(t, tf, p.Message.ID, c.ID); !d.Read.IsZero() {
		t.Errorf("the ack marked read a replacement its page did not show")
	}
}

// Two replaces in one millisecond both answer replaced_at at the clock's
// time, and the delivery they re-armed carries that time.
func TestAReplaceIsDatedByTheClock(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	c := agent(t, tf, "cc", "/workspace/c")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "cc"))
	page := inbox(t, tf, c.ID, store.Window{Limit: 50})
	ack(t, tf, c.ID, &page)
	tf.clock.advance(time.Millisecond + 123456*time.Nanosecond)
	now := tf.clock.now()
	for _, subject := range []string{"fixed", "fixed again"} {
		got, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, subject)))
		if err != nil || !got.Message.ReplacedAt.Equal(now) {
			t.Errorf("the replace %q answered replaced_at %v, %v; want the clock's %v", subject, got.Message.ReplacedAt, err, now)
		}
	}
	if d := deliveryOf(t, tf, p.Message.ID, c.ID); !d.Read.IsZero() || !d.ReplacedAt.Equal(now) {
		t.Errorf("the re-armed delivery is read %v, replaced_at %v; want unread at the clock's %v", d.Read, d.ReplacedAt, now)
	}
}

func TestPostAndAnnouncementAreReadApart(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/a")
	pp := post(t, tf, root(a.ID, at("/workspace/a"), rule.WakeNone))
	an := post(t, tf, root(a.ID, announce, rule.WakeNone))
	page := inbox(t, tf, b.ID, store.Window{Limit: 50})
	if got := page.Page.Rows; len(got) != 2 || got[0].Ref() != pp.Message.Ref() || got[1].Ref() != an.Message.Ref() {
		t.Fatalf("the inbox lists %+v, want post:%d then announcement:%d", got, pp.Message.ID, an.Message.ID)
	}
	one := page
	one.Page.Rows = page.Page.Rows[:1]
	ack(t, tf, b.ID, &one)
	if got := inbox(t, tf, b.ID, store.Window{Limit: 50}).Page.Rows; len(got) != 1 || got[0].Ref() != an.Message.Ref() {
		t.Errorf("after the post's ack the inbox lists %+v, want the announcement alone", got)
	}
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: pp.Message.Thread, By: userID}); err != nil {
		t.Fatal(err)
	}
	if got := woken(t, tf, an.Message.Ref()); len(got) != 2 {
		t.Errorf("after the post's thread delete, the announcement's deliveries are %v, want b's and @user's", got)
	}
}

func TestUnreadCounts(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	follow(t, tf, pathFollow(b.ID, "/workspace/x", rule.LevelMentions))
	unread(t, tf, a.ID, 2, "bb")
	post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	got, err := tf.Messages().Unread(t.Context(), b.ID)
	if err != nil || got != (store.Unread{Wake: 2, Quiet: 1}) {
		t.Fatalf("Unread = %+v, %v; want 2 wake and 1 quiet", got, err)
	}
	if m := me(t, tf, b.ID); m.Unread != got {
		t.Errorf("Me's unread %+v, want %+v", m.Unread, got)
	}
}

func TestReviveAnswersItsUnread(t *testing.T) {
	tf := newFile(t, nil)
	b := register(t, tf, "k1", "s1", "bb")
	tf.clock.advance(2 * time.Hour)
	a := agent(t, tf, "aa", "/workspace/a")
	unread(t, tf, a.ID, 1, "bb")
	got, err := tf.Agents().Revive(t.Context(), &store.Revival{KeyID: "k1", Session: "s1"})
	if err != nil || got.Identity.ID != b.ID || got.Unread != (store.Unread{Wake: 1}) {
		t.Errorf("Revive = %+v, %v; want bb with 1 wake unread", got, err)
	}
}

func TestTheStopHold(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	follow(t, tf, pathFollow(b.ID, "/workspace/x", rule.LevelMentions))
	hold := func() store.Held {
		t.Helper()
		h, err := tf.Hooks().Hold(t.Context(), b.ID, false)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	quiet := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	if h := hold(); h.Block || h.Unread != (store.Unread{Quiet: 1}) || h.Shown == nil || *h.Shown != quiet.Message.Ref() || h.Wake != wakePullOnly {
		t.Errorf("a quiet delivery's hold is %+v, want no block, 1 quiet, %s shown", h, quiet.Message.Ref())
	}
	named := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
	h := hold()
	if !h.Block || h.Unread != (store.Unread{Wake: 1, Quiet: 1}) || *h.Shown != named.Message.Ref() {
		t.Errorf("a waking delivery's hold is %+v, want a block over 1 wake and 1 quiet, %s shown", h, named.Message.Ref())
	}
	if again := hold(); again.Unread != h.Unread || !again.Block {
		t.Errorf("a second hold is %+v, want the same counts: a hold marks nothing read", again)
	}
}

func TestRestartKeepsTheInbox(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	unread(t, tf, a.ID, 2, "bb")
	page := inbox(t, tf, b.ID, store.Window{Limit: 1})
	ack(t, tf, b.ID, &page)
	tf.reopen(t)
	if got := inbox(t, tf, b.ID, store.Window{Limit: 50}); !slices.Equal(seqsOf(got.Page.Rows), []uint64{2}) {
		t.Errorf("after a restart the inbox lists %v, want [2]", seqsOf(got.Page.Rows))
	}
	if got := me(t, tf, b.ID).LastRead; !got.Equal(tf.clock.now()) {
		t.Errorf("after a restart the last read is %v, want %v", got, tf.clock.now())
	}
}

func TestInboxCodecsGolden(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bolttabletest.GoldenValues(t, noticeCodec, "testdata/removal_notice.golden", map[string]noticeRow{
		"post":   {At: at, Kind: store.RemovalRetracted, Table: tablePosts, Message: 7, Thread: 4, By: 2},
		"thread": {At: at, Kind: store.RemovalDeleted, Thread: 4, By: 1},
		"poll":   {At: at, Kind: store.RemovalRetracted, Table: tablePosts, Message: 8, Poll: true, Thread: 4, By: 2},
	})
	bolttabletest.GoldenKeys(t, noticeKeys, "testdata/removal_notice_key.golden", map[string]noticeKey{"notice": {Who: 3, ID: 9}})
	bolttabletest.GoldenValues(t, ackCodec, "testdata/ack.golden", map[string]ackRow{
		"page":    {At: at, Head: at.Add(-time.Second), Lo: 3, Hi: 9, Notices: 2},
		"notices": {At: at, Head: at, Notices: 2},
	})
}
