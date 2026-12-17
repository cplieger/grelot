package product

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func history(t *testing.T, tf *testFile, q *store.HistoryQuery) store.Page[store.Message] {
	t.Helper()
	h, err := tf.Messages().History(t.Context(), q)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	return h.Page
}

func messageIDs(ms []store.Message) []ids.Message {
	out := make([]ids.Message, len(ms))
	for i := range ms {
		out[i] = ms[i].ID
	}
	return out
}

func TestHistoryIsNewestFirst(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	var thread ids.Thread
	for range 5 {
		thread = post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone)).Message.Thread
		tf.clock.advance(time.Second)
	}
	post(t, tf, root(a.ID, at("/workspace/y"), rule.WakeNone))
	first := history(t, tf, &store.HistoryQuery{Thread: thread, Window: store.Window{Limit: 2, As: a.ID}, Reader: a.ID})
	if got := messageIDs(first.Rows); !slices.Equal(got, []ids.Message{5, 4}) || first.Total != 5 || first.Next == nil {
		t.Fatalf("page 1 is %v of %d, next %v; want [5 4] of 5", got, first.Total, first.Next)
	}
	second := history(t, tf, &store.HistoryQuery{Thread: thread, Window: store.Window{After: first.Next, Limit: 2, As: a.ID}, Reader: a.ID})
	if got := messageIDs(second.Rows); !slices.Equal(got, []ids.Message{3, 2}) || second.Offset != 2 {
		t.Errorf("page 2 is %v at offset %d, want [3 2] at 2", got, second.Offset)
	}
	back := history(t, tf, &store.HistoryQuery{Thread: thread, Window: store.Window{After: second.Prev, Back: true, Limit: 2, As: a.ID}, Reader: a.ID})
	if got := messageIDs(back.Rows); !slices.Equal(got, []ids.Message{5, 4}) {
		t.Errorf("back from page 2 is %v, want [5 4]", got)
	}
	if got := messageIDs(history(t, tf, &store.HistoryQuery{Window: store.Window{Limit: 3}, Reader: a.ID}).Rows); !slices.Equal(got, []ids.Message{6, 5, 4}) {
		t.Errorf("every thread's history is %v, want [6 5 4]", got)
	}
	if got := history(t, tf, &store.HistoryQuery{Thread: 99, Window: store.Window{Limit: 3}, Reader: a.ID}); len(got.Rows) != 0 {
		t.Errorf("a missing thread lists %v", got.Rows)
	}
}

func TestDirectThreadsAreReadByTheirParties(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/y")
	c := agent(t, tf, "cc", "/workspace/z")
	d := direct("bb")
	d.Sender = a.ID
	p := post(t, tf, d)
	reply := direct("aa")
	reply.Sender = b.ID
	if r := post(t, tf, reply); r.Message.Thread != p.Message.Thread {
		t.Errorf("the reply went to thread %d, want the pair's %d", r.Message.Thread, p.Message.Thread)
	}
	for who, want := range map[ids.Identity]int{a.ID: 2, b.ID: 2, userID: 2, c.ID: 0} {
		q := &store.HistoryQuery{Thread: p.Message.Thread, Window: store.Window{Limit: 5}, Reader: who}
		if got := len(history(t, tf, q).Rows); got != want {
			t.Errorf("identity %d reads %d posts of the direct thread, want %d", who, got, want)
		}
	}
}

func TestConversations(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	path := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	d := direct("bb")
	d.Sender = a.ID
	dm := post(t, tf, d)
	post(t, tf, d)
	cs, err := tf.Messages().Conversations(t.Context(), b.ID, store.Window{Limit: 10})
	if err != nil || len(cs.Rows) != 2 {
		t.Fatalf("bb's conversations %+v, %v; want two", cs.Rows, err)
	}
	dc, pc := cs.Rows[0], cs.Rows[1]
	if dc.Thread != dm.Message.Thread || dc.Target.Direct != a.ID || dc.Unread != 2 || dc.Last.ID != dm.Message.ID+1 {
		t.Errorf("the direct conversation is %+v, want aa's thread, its newest post and 2 unread", dc)
	}
	if pc.Thread != path.Message.Thread || pc.Target.Path != "/workspace/x" || pc.Unread != 1 {
		t.Errorf("the path conversation is %+v", pc)
	}
	mine, _ := tf.Messages().Conversations(t.Context(), a.ID, store.Window{Limit: 10})
	if len(mine.Rows) != 2 || mine.Rows[0].Target.Direct != b.ID || mine.Rows[0].Unread != 0 {
		t.Errorf("the sender's conversations %+v, want both threads, nothing unread", mine.Rows)
	}
}

// @user reads every direct thread: one it follows lists as a conversation
// named by the newest root's addressee from the follow on, before any
// delivery reaches it.
func TestTheOwnerFollowsADirectThread(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	d := direct("bb")
	d.Sender = a.ID
	first := post(t, tf, d)
	thread := rule.Target{Kind: rule.TargetThread, Key: strconv.FormatInt(int64(first.Message.Thread), 10)}
	if err := tf.Messages().Follow(t.Context(), store.Follow{Target: thread, Level: rule.LevelAll, Who: userID}); err != nil {
		t.Fatal(err)
	}
	for unread, label := range []string{"after the follow", "after the next post"} {
		if unread == 1 {
			post(t, tf, d)
		}
		cs, err := tf.Messages().Conversations(t.Context(), userID, store.Window{Limit: 10})
		if err != nil || len(cs.Rows) != 1 || cs.Rows[0].Thread != first.Message.Thread || cs.Rows[0].Target.Direct != b.ID || cs.Rows[0].Unread != unread {
			t.Errorf("%s @user's conversations are %+v, %v; want the followed thread named by bb, %d unread", label, cs.Rows, err, unread)
		}
	}
}

// A direct post between two agents, posted by no delegate, is read by its
// two sides and @user (and would be by an identity it was delivered to):
// to a third agent, its receipts, a follow or a comment naming it, and a
// retract or a replace of it answer as for an id that names no post,
// while a side meets the direct thread's own refusal.
func TestADirectPostIsHiddenFromAThirdAgent(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/y")
	c := agent(t, tf, "cc", "/workspace/z")
	d := direct("bb")
	d.Sender = a.ID
	dm := post(t, tf, d).Message
	m := tf.Messages()
	for _, who := range []ids.Identity{a.ID, b.ID, userID} {
		if rs, err := m.Receipts(t.Context(), dm.Ref(), who); err != nil || len(rs) != 1 || rs[0].Who != b.ID {
			t.Errorf("identity %d reads the receipts %+v, %v; want bb's", who, rs, err)
		}
	}
	missing := ids.MessageRef{Kind: ids.MessagePost, ID: dm.ID + 100}
	for _, ref := range []ids.MessageRef{dm.Ref(), missing} {
		if _, err := m.Receipts(t.Context(), ref, c.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a third agent's receipts of %s answered %v, want ErrNotFound", ref, err)
		}
		follow := store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: strconv.FormatInt(int64(ref.ID), 10)}, Level: rule.LevelAll, Who: c.ID}
		if err := m.Follow(t.Context(), follow); !errors.Is(err, store.ErrRootUnknown) {
			t.Errorf("a third agent's follow of %s answered %v, want root_unknown", ref, err)
		}
		if _, err := m.Post(t.Context(), on(c.ID, aboutPost(ref.ID), rule.WakeNone)); !errors.Is(err, store.ErrRootUnknown) {
			t.Errorf("a third agent's comment on %s answered %v, want root_unknown", ref, err)
		}
		if _, err := m.Remove(t.Context(), store.Remove{Ref: ref, By: c.ID, Kind: store.RemovalRetracted}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a third agent's retract of %s answered %v, want ErrNotFound", ref, err)
		}
		if _, err := m.Replace(t.Context(), &store.Replace{Ref: ref, By: c.ID, Subject: "s2", Body: "b2"}); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a third agent's replace of %s answered %v, want ErrNotFound", ref, err)
		}
	}
	follow := store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: strconv.FormatInt(int64(dm.ID), 10)}, Level: rule.LevelAll, Who: b.ID}
	if err := m.Follow(t.Context(), follow); !errors.Is(err, store.ErrRootElsewhere) {
		t.Errorf("a side's follow of the direct post answered %v, want root_elsewhere", err)
	}
	if _, err := m.Remove(t.Context(), store.Remove{Ref: dm.Ref(), By: b.ID, Kind: store.RemovalRetracted}); !errors.Is(err, store.ErrNotSender) {
		t.Errorf("the addressee's retract answered %v, want ErrNotSender", err)
	}
}

func TestHistoryShowsTheCurrentName(t *testing.T) {
	tf := newFile(t, nil)
	w := agent(t, tf, "ww", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	p := post(t, tf, root(w.ID, at("/workspace/x"), rule.WakeNone))
	if err := renameTo(t, tf, w.ID, "wnew"); err != nil {
		t.Fatal(err)
	}
	if err := renameTo(t, tf, b.ID, "bnew"); err != nil {
		t.Fatal(err)
	}
	rows := history(t, tf, &store.HistoryQuery{Window: store.Window{Limit: 5}, Reader: b.ID}).Rows
	rs, err := tf.Messages().Receipts(t.Context(), p.Message.Ref(), userID)
	if err != nil || len(rows) != 1 || len(rs) != 1 {
		t.Fatalf("history %v, receipts %v, %v", rows, rs, err)
	}
	names, err := tf.Identities().Names(t.Context(), []ids.Identity{rows[0].Sender, rs[0].Who})
	if err != nil || names[w.ID].Name != "wnew" || names[b.ID].Name != "bnew" {
		t.Errorf("history names sender %d and receipt %d, rendered %v, %v; want wnew and bnew", rows[0].Sender, rs[0].Who, names, err)
	}
}

func TestRestartKeepsMessages(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	tf.reopen(t)
	if got := messageIDs(history(t, tf, &store.HistoryQuery{Window: store.Window{Limit: 5}, Reader: a.ID}).Rows); !slices.Equal(got, []ids.Message{p.Message.ID}) {
		t.Errorf("after a restart history is %v", got)
	}
	if got := woken(t, tf, p.Message.Ref()); len(got) != 1 {
		t.Errorf("after a restart the deliveries are %v, want bb's", got)
	}
	next := post(t, tf, root(b.ID, at("/workspace/x"), rule.WakeNone))
	if next.Message.Thread != p.Message.Thread || next.Message.Seq <= p.Message.Seq {
		t.Errorf("a post after the restart is thread %d seq %d, want thread %d after seq %d", next.Message.Thread, next.Message.Seq, p.Message.Thread, p.Message.Seq)
	}
}

func TestMessageCodecsGolden(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	bolttabletest.GoldenValues(t, threadCodec, "testdata/thread.golden", map[string]threadRow{
		"path": {Created: at, Kind: rule.ThreadPath, Path: "/workspace/grelot"}, "direct": {Created: at, Kind: rule.ThreadDirect, A: 2, B: 3},
	})
	bolttabletest.GoldenValues(t, postCodec, "testdata/post.golden", map[string]postRow{
		"root":     {At: at, Subject: "s", Body: "b", Wake: rule.WakeNames, About: rule.AboutNone, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Sender: 5, Parent: 2, Seq: 9, SecretWarned: true},
		"status":   {At: at, Wake: rule.WakeNone, Status: rule.StatusUnowned, Reason: store.FreedReleased, About: rule.AboutTask, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Root: 31, Actor: 2, To: 3, Task: 31, Opens: []int64{31}, Seq: 10},
		"ballot":   {At: at, Choice: "yes", Wake: rule.WakeNone, About: rule.AboutPoll, Kind: rule.ThreadAnnounce, Thread: 1, Root: 7, Sender: 2, Seq: 11},
		"replaced": {At: at, ReplacedAt: at, ReplacedStamp: at.Add(time.Millisecond), Subject: "s2", Body: "b2", Wake: rule.WakeNone, About: rule.AboutPost, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Root: 9, Sender: 2, Seq: 15},
		"poll": {
			At: at, Subject: "q", Wake: rule.WakeNone, About: rule.AboutNone, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Sender: 2, Seq: 12,
			Poll: &pollRow{ClosesAt: at, Options: []string{"A", "B"}, BallotCount: 2, Task: 31, Reached: true},
		},
		"reached": {
			At: at, Wake: rule.WakeNone, About: rule.AboutPoll, Status: rule.StatusPollReached, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Root: 12, Seq: 13,
			Count: 2, Counts: []countRow{{Option: "A", Count: 2}, {Option: "B", Count: 0}},
		},
		"removed": {At: at, Wake: rule.WakeNone, About: rule.AboutNone, Kind: rule.ThreadPath, Path: "/workspace/grelot", Thread: 4, Sender: 2, Seq: 14, Removal: &removalRow{At: at, Kind: store.RemovalRetracted, By: 2}},
	})
	bolttabletest.GoldenValues(t, deliveryCodec, "testdata/delivery.golden", map[string]deliveryRow{
		"woken": {Seq: 9, Thread: 4, Woken: true}, "copy": {Read: at, Seq: 9, Thread: 4, Via: 6}, "rearmed": {ReplacedAt: at, Seq: 9, Thread: 4, Woken: true},
	})
	bolttabletest.GoldenValues(t, watchCodec, "testdata/receipt_watch.golden", map[string]watchRow{"named": {By: at, Who: []int64{3, 4}, Sender: 2}})
	bolttabletest.GoldenKeys(t, deliveryKeys, "testdata/delivery_key.golden", map[string]deliveryKey{
		"post": {msgKey: msgKey{Table: tablePosts, ID: 7}, Who: 3}, "announcement": {msgKey: msgKey{Table: tableAnnouncements, ID: 7}, Who: 3},
	})
	bolttabletest.GoldenKeys(t, watchKeys, "testdata/receipt_watch_key.golden", map[string]msgKey{"post": {Table: tablePosts, ID: 7}})
}
