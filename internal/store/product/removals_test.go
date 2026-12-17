package product

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func retract(t *testing.T, tf *testFile, by ids.Identity, ref ids.MessageRef) (store.Message, bool, error) {
	t.Helper()
	got, err := tf.Messages().Remove(t.Context(), store.Remove{Kind: store.RemovalRetracted, Ref: ref, By: by})
	return got.Message, got.First, err
}

func ownerDelete(t *testing.T, tf *testFile, ref ids.MessageRef) (store.Message, bool, error) {
	t.Helper()
	got, err := tf.Messages().Remove(t.Context(), store.Remove{Kind: store.RemovalDeleted, Ref: ref, By: userID})
	return got.Message, got.First, err
}

// noticesFor is who's removal notices, read from its inbox.
func noticesFor(t *testing.T, tf *testFile, who ids.Identity) []store.Notice {
	t.Helper()
	return inbox(t, tf, who, store.Window{Limit: 200}).Notices
}

func postRef(id ids.Message) ids.MessageRef { return ids.MessageRef{Kind: ids.MessagePost, ID: id} }

func TestOwnerDelete(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/y")
	first := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
	reply := post(t, tf, on(b.ID, aboutPost(first.Message.ID), rule.WakeNone))
	markRead(t, tf, first.Message.ID, b.ID)
	for range 3 {
		post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	}
	q := &store.HistoryQuery{Thread: first.Message.Thread, Reader: b.ID, Window: store.Window{Limit: 2, As: b.ID}}
	page1 := history(t, tf, q)
	q.Window.After = page1.Next
	before := history(t, tf, q)
	receipts, _ := tf.Messages().Receipts(t.Context(), first.Message.Ref(), userID)
	got, fresh, err := ownerDelete(t, tf, first.Message.Ref())
	if err != nil || !fresh || got.Removal == nil || got.Removal.Kind != store.RemovalDeleted || got.Removal.By != userID || got.Subject != "" || got.Body != "" {
		t.Fatalf("the delete answered %+v, %v, %v; want a fresh tombstone by @user", got, fresh, err)
	}
	if row := postRowOf(t, tf, first.Message.ID); row.Subject != "" || row.Body != "" {
		t.Errorf("the stored tombstone keeps subject %q and body %q, want neither", row.Subject, row.Body)
	}
	after := history(t, tf, q)
	if !slices.Equal(messageIDs(after.Rows), messageIDs(before.Rows)) || after.Rows[len(after.Rows)-1].Removal == nil {
		t.Errorf("the cursor's next page lists %v, want %v ending with the tombstone", messageIDs(after.Rows), messageIDs(before.Rows))
	}
	if again, _ := tf.Messages().Receipts(t.Context(), first.Message.Ref(), userID); !slices.Equal(again, receipts) {
		t.Errorf("the receipts are %+v after the delete, want %+v", again, receipts)
	}
	if row := postRowOf(t, tf, reply.Message.ID); row.Removal != nil || row.Subject != "c" || row.Root != int64(first.Message.ID) {
		t.Errorf("the reply became %+v, want it unchanged", row)
	}
}

func TestTheRetractWindow(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	late := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	if !p.RetractBy.Equal(testStart.Add(time.Hour)) {
		t.Fatalf("retract_by is %v, want an hour after the posting", p.RetractBy)
	}
	if _, _, err := retract(t, tf, b.ID, p.Message.Ref()); !errors.Is(err, store.ErrNotSender) {
		t.Errorf("another agent's retract answered %v, want ErrNotSender", err)
	}
	tf.clock.advance(time.Hour - time.Second)
	if _, fresh, err := retract(t, tf, a.ID, p.Message.Ref()); err != nil || !fresh {
		t.Errorf("a retract at 59:59 answered %v, %v; want accepted", fresh, err)
	}
	tf.clock.advance(time.Second)
	if _, _, err := retract(t, tf, a.ID, late.Message.Ref()); !errors.Is(err, store.ErrRetractClosed) {
		t.Errorf("a retract at the hour answered %v, want ErrRetractClosed", err)
	}
	if _, fresh, err := ownerDelete(t, tf, late.Message.Ref()); err != nil || !fresh {
		t.Errorf("the owner's delete past the hour answered %v, %v; want accepted", fresh, err)
	}
}

func TestARetractHeldPastTheHourIsRefused(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	tf.clock.advance(time.Hour - time.Second)
	entered, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- tf.update(t.Context(), func(*bolttable.Tx) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	refused := make(chan error, 1)
	go func() {
		_, err := tf.Messages().Remove(t.Context(), store.Remove{Kind: store.RemovalRetracted, Ref: p.Message.Ref(), By: a.ID})
		refused <- err
	}()
	tf.clock.advance(time.Second)
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if err := <-refused; !errors.Is(err, store.ErrRetractClosed) {
		t.Errorf("a retract whose transaction ran at the hour answered %v, want ErrRetractClosed", err)
	}
}

func TestReadersNotices(t *testing.T) {
	tf := newFile(t, nil)
	s := agent(t, tf, "ss", "/workspace/s")
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	w := root(s.ID, at("/workspace/x"), rule.WakeNames, "aa", "bb")
	w.NotifyRead, w.By = []ids.Name{"aa"}, time.Hour
	p := post(t, tf, w)
	markRead(t, tf, p.Message.ID, a.ID)
	receipts, _ := tf.Messages().Receipts(t.Context(), p.Message.Ref(), userID)
	if _, _, err := retract(t, tf, s.ID, p.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	notice := store.Notice{At: tf.clock.now(), Kind: store.RemovalRetracted, Ref: p.Message.Ref(), Thread: p.Message.Thread, By: s.ID}
	got := noticesFor(t, tf, a.ID)
	if len(got) != 1 || got[0].ID == 0 {
		t.Fatalf("the reader's notices are %+v, want one with an id", got)
	}
	if notice.ID = got[0].ID; got[0] != notice {
		t.Fatalf("the reader's notice is %+v, want %+v", got[0], notice)
	}
	t.Run("a repeated read lists it again", func(t *testing.T) {
		if got := noticesFor(t, tf, a.ID); len(got) != 1 {
			t.Errorf("a second read lists %+v, want the notice again", got)
		}
	})
	t.Run("the unread reader sees only the tombstone", func(t *testing.T) {
		if got := noticesFor(t, tf, b.ID); len(got) != 0 {
			t.Errorf("the reader that had not read holds %+v, want no notice", got)
		}
		rows := inbox(t, tf, b.ID, store.Window{Limit: 10}).Page.Rows
		if len(rows) != 1 || rows[0].Removal == nil || rows[0].Subject != "" {
			t.Errorf("its inbox lists %+v, want the tombstone", rows)
		}
	})
	t.Run("the watch ends and its sender is noticed", func(t *testing.T) {
		if _, found := watchOf(t, tf, p.Message.Ref()); found {
			t.Error("the receipt watch outlived the retract")
		}
		if got := noticesFor(t, tf, s.ID); len(got) != 1 || got[0].Ref != p.Message.Ref() {
			t.Errorf("the watch sender holds %+v, want one notice", got)
		}
	})
	t.Run("receipts are unchanged", func(t *testing.T) {
		if got, _ := tf.Messages().Receipts(t.Context(), p.Message.Ref(), userID); !slices.Equal(got, receipts) {
			t.Errorf("receipts %+v, want %+v", got, receipts)
		}
	})
	t.Run("an ack of a page of notices alone deletes them", func(t *testing.T) {
		page := inbox(t, tf, a.ID, store.Window{Limit: 10})
		if len(page.Page.Rows) != 0 || len(page.Notices) != 1 {
			t.Fatalf("the page lists %d rows and %d notices, want the notice alone", len(page.Page.Rows), len(page.Notices))
		}
		ack(t, tf, a.ID, &page)
		if got := noticesFor(t, tf, a.ID); len(got) != 0 {
			t.Errorf("after the ack the reader holds %+v, want none", got)
		}
		if got := noticesFor(t, tf, s.ID); len(got) != 1 {
			t.Errorf("another identity's ack deleted the watch sender's notice: %+v", got)
		}
	})
	t.Run("an ack deletes only the notices its page listed", func(t *testing.T) {
		q := post(t, tf, root(s.ID, at("/workspace/x"), rule.WakeNames, "aa"))
		markRead(t, tf, q.Message.ID, a.ID)
		r := post(t, tf, root(s.ID, at("/workspace/x"), rule.WakeNames, "aa"))
		markRead(t, tf, r.Message.ID, a.ID)
		if _, _, err := retract(t, tf, s.ID, q.Message.Ref()); err != nil {
			t.Fatal(err)
		}
		listed := inbox(t, tf, a.ID, store.Window{Limit: 10})
		if _, _, err := retract(t, tf, s.ID, r.Message.Ref()); err != nil {
			t.Fatal(err)
		}
		ack(t, tf, a.ID, &listed)
		if got := noticesFor(t, tf, a.ID); len(got) != 1 || got[0].Ref != r.Message.Ref() {
			t.Errorf("after acking a page that listed one notice, the reader holds %+v, want the later one", got)
		}
	})
}

func TestAThreadDeleteNoticesAWatchSender(t *testing.T) {
	tf := newFile(t, nil)
	s := agent(t, tf, "ss", "/workspace/s")
	agent(t, tf, "aa", "/workspace/a")
	w := root(s.ID, at("/workspace/x"), rule.WakeNames, "aa")
	w.NotifyRead, w.By = []ids.Name{"aa"}, time.Hour
	p := post(t, tf, w)
	post(t, tf, root(s.ID, at("/workspace/x"), rule.WakeNames, "aa"))
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: p.Message.Thread, By: userID}); err != nil {
		t.Fatal(err)
	}
	if got := noticesFor(t, tf, s.ID); len(got) != 1 || got[0].Thread != p.Message.Thread || got[0].Ref != (ids.MessageRef{}) {
		t.Errorf("the watch sender holds %+v, want one notice naming the thread", got)
	}
}

func TestExactlyOnce(t *testing.T) {
	t.Run("a second retract", func(t *testing.T) {
		tf := newFile(t, nil)
		a := agent(t, tf, "aa", "/workspace/x")
		b := agent(t, tf, "bb", "/workspace/y")
		p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
		markRead(t, tf, p.Message.ID, b.ID)
		first, _, err := retract(t, tf, a.ID, p.Message.Ref())
		if err != nil {
			t.Fatal(err)
		}
		tf.clock.advance(time.Minute)
		again, fresh, err := retract(t, tf, a.ID, p.Message.Ref())
		if err != nil || fresh || !again.Removal.At.Equal(first.Removal.At) {
			t.Errorf("a second retract answered %+v, %v, %v; want the first tombstone, not fresh", again.Removal, fresh, err)
		}
		if got := noticesFor(t, tf, b.ID); len(got) != 1 {
			t.Errorf("the reader holds %d notices, want 1", len(got))
		}
	})
	t.Run("a delete racing a retract", func(t *testing.T) {
		tf := newFile(t, nil)
		a := agent(t, tf, "aa", "/workspace/x")
		b := agent(t, tf, "bb", "/workspace/y")
		p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
		markRead(t, tf, p.Message.ID, b.ID)
		var wg sync.WaitGroup
		fresh := make([]bool, 2)
		for i, r := range []store.Remove{{Kind: store.RemovalRetracted, Ref: p.Message.Ref(), By: a.ID}, {Kind: store.RemovalDeleted, Ref: p.Message.Ref(), By: userID}} {
			wg.Go(func() {
				got, err := tf.Messages().Remove(t.Context(), r)
				if err != nil {
					t.Errorf("Remove %s: %v", r.Kind, err)
				}
				fresh[i] = got.First
			})
		}
		wg.Wait()
		if fresh[0] == fresh[1] {
			t.Errorf("first answers %v, want exactly one", fresh)
		}
		if got := noticesFor(t, tf, b.ID); len(got) != 1 {
			t.Errorf("the reader holds %d notices, want 1", len(got))
		}
	})
}

func TestTypedReferences(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	pw := root(a.ID, at("/workspace/x"), rule.WakeNames, "bb")
	pw.NotifyRead, pw.By = []ids.Name{"bb"}, time.Hour
	pp := post(t, tf, pw)
	aw := root(a.ID, announce, rule.WakeNames, "bb")
	aw.NotifyRead, aw.By = []ids.Name{"bb"}, time.Hour
	an := post(t, tf, aw)
	if pp.Message.ID != an.Message.ID {
		t.Fatalf("post:%d and announcement:%d, want one id", pp.Message.ID, an.Message.ID)
	}
	markRead(t, tf, pp.Message.ID, b.ID)
	page := inbox(t, tf, b.ID, store.Window{Limit: 10})
	ack(t, tf, b.ID, &page)
	if _, _, err := retract(t, tf, a.ID, an.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	if got := postRowOf(t, tf, pp.Message.ID); got.Removal != nil || got.Subject != "s" {
		t.Errorf("the post with the same id became %+v, want it whole", got)
	}
	if _, found := watchOf(t, tf, pp.Message.Ref()); !found {
		t.Error("the post's watch ended with the announcement's")
	}
	if _, found := watchOf(t, tf, an.Message.Ref()); found {
		t.Error("the announcement's watch outlived its retract")
	}
	if got := noticesFor(t, tf, b.ID); len(got) != 1 || got[0].Ref != an.Message.Ref() {
		t.Errorf("the reader holds %+v, want one notice naming %s", got, an.Message.Ref())
	}
}

func TestAThreadDelete(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	c := agent(t, tf, "cc", "/workspace/c")
	first := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
	if first.FollowHint == nil {
		t.Fatal("the agent's first post in the thread answered no hint")
	}
	thread := first.Message.Thread
	follow(t, tf, threadFollow(c.ID, thread, rule.LevelAll))
	follow(t, tf, pathFollow(c.ID, "/workspace/x", rule.LevelMentions))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(first.Message.ID))}, Who: b.ID})
	second := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNames, "bb"))
	markRead(t, tf, first.Message.ID, b.ID)
	markRead(t, tf, second.Message.ID, b.ID)
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: thread, By: userID}); err != nil {
		t.Fatal(err)
	}
	if got := noticesFor(t, tf, b.ID); len(got) != 1 || got[0].Thread != thread || got[0].Ref != (ids.MessageRef{}) || got[0].Kind != store.RemovalDeleted {
		t.Errorf("the reader of two posts holds %+v, want one notice naming the thread", got)
	}
	if got := noticesFor(t, tf, c.ID); len(got) != 0 {
		t.Errorf("a follower that read nothing holds %+v, want none", got)
	}
	for _, id := range []ids.Message{first.Message.ID, second.Message.ID} {
		if _, err := tf.Messages().Receipts(t.Context(), postRef(id), userID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("post:%d's receipts answered %v, want ErrNotFound", id, err)
		}
	}
	if err := tf.Messages().DeleteThread(t.Context(), store.ThreadDelete{ID: thread, By: userID}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a second delete answered %v, want ErrNotFound", err)
	}
	rows := subscriptionsOfWho(t, tf, c.ID)
	for k := range rows {
		if k.Target.Kind == rule.TargetThread {
			t.Errorf("the thread's follow %+v outlived it", k)
		}
	}
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		return followHints.Scan(r, bolttable.Range{}, func(k hintKey, _ *hintRow) (bool, error) {
			if k.Thread == int64(thread) {
				t.Errorf("the hint %+v outlived its thread", k)
			}
			return true, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptionsOfWho(t, tf, b.ID)) != 1 {
		t.Errorf("b keeps %v, want its work row alone", subscriptionsOfWho(t, tf, b.ID))
	}
	t.Run("the next post creates the thread again", func(t *testing.T) {
		again := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
		if again.Message.Thread == thread {
			t.Errorf("the next post went to the deleted thread %d", thread)
		}
		if again.FollowHint == nil {
			t.Error("the hint did not come back with the new thread")
		}
		if got := woken(t, tf, again.Message.Ref()); len(got) != 1 || got[c.ID] {
			t.Errorf("the next post delivered %v, want c by its path follow alone, quietly", got)
		}
	})
}

func TestARemovalEndsWhatFollowsTheRoot(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(p.Message.ID))}, Who: b.ID})
	if _, _, err := retract(t, tf, a.ID, p.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	for k := range subscriptionsOfWho(t, tf, b.ID) {
		if k.Target.Kind == rule.TargetPost {
			t.Errorf("the follow %+v outlived its root's retract", k)
		}
	}
	if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, "again"))); !errors.Is(err, store.ErrReplaceRemoved) {
		t.Errorf("a replace of the retracted post answered %v, want ErrReplaceRemoved", err)
	}
}

func TestARetractedBallotDoesNotReachTheCountTwice(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "rr", "/workspace/x")
	v1 := agent(t, tf, "v1", "/workspace/x")
	v2 := agent(t, tf, "v2", "/workspace/x")
	v3 := agent(t, tf, "v3", "/workspace/x")
	poll := post(t, tf, openPoll(runner.ID, at("/workspace/x"), 2, "A", "B"))
	reached := func() int {
		t.Helper()
		cs, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: aboutPoll(poll.Message.ID), Reader: runner.ID, Window: store.Window{Limit: 50, As: runner.ID}})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, m := range cs.Page.Rows {
			if m.Status == rule.StatusPollReached {
				n++
			}
		}
		return n
	}
	post(t, tf, ballot(v1.ID, poll.Message.ID, "A"))
	b2 := post(t, tf, ballot(v2.ID, poll.Message.ID, "B"))
	if n := reached(); n != 1 {
		t.Fatalf("two ballots wrote %d poll_reached posts, want 1", n)
	}
	if _, _, err := retract(t, tf, v2.ID, b2.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	post(t, tf, ballot(v3.ID, poll.Message.ID, "A"))
	if n := reached(); n != 1 {
		t.Errorf("reaching the count again wrote %d poll_reached posts, want still 1", n)
	}
}

func TestDailyPosts(t *testing.T) {
	tf := newFile(t, nil)
	a := renewFor(t, tf, agent(t, tf, "aa", "/workspace/a").ID, 72*time.Hour)
	post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	post(t, tf, root(a.ID, announce, rule.WakeNone))
	tf.clock.advance(24 * time.Hour)
	post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	post(t, tf, root(a.ID, at("/workspace/y"), rule.WakeNone))
	tf.clock.advance(24 * time.Hour)
	post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	from := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	got, err := tf.Stats().DailyPosts(t.Context(), from, 3, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{from, from.AddDate(0, 0, 1), from.AddDate(0, 0, 2)}; !slices.Equal(got.Days, want) {
		t.Errorf("days %v, want %v", got.Days, want)
	}
	if p := got.ByKind[rule.ThreadPath]; !slices.Equal(p, []int64{0, 1, 2}) {
		t.Errorf("path posts by day %v, want [0 1 2]", p)
	}
	if an := got.ByKind[rule.ThreadAnnounce]; !slices.Equal(an, []int64{0, 1, 0}) {
		t.Errorf("announcements by day %v, want [0 1 0]", an)
	}
	if _, ok := got.ByKind[rule.ThreadDirect]; ok {
		t.Errorf("a kind with no post is listed: %v", got.ByKind)
	}
}

// DailyPosts labels each span by the instant it starts, 24 hours apart,
// across a daylight-saving change too.
func TestDailyPostsLabelsItsSpans(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 28, 0, 0, 0, 0, paris)
	got, err := newFile(t, nil).Stats().DailyPosts(t.Context(), from, 3, userID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{from, from.Add(24 * time.Hour), from.Add(48 * time.Hour)}; !slices.Equal(got.Days, want) {
		t.Errorf("days %v, want %v", got.Days, want)
	}
}

// A direct post counts in the statistics for its two sides and @user,
// not for an unrelated agent.
func TestDailyPostsCountADirectPostForItsReaders(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/y")
	c := agent(t, tf, "cc", "/workspace/z")
	d := direct("bb")
	d.Sender = a.ID
	post(t, tf, d)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	for who, want := range map[ids.Identity][]int64{a.ID: {1}, b.ID: {1}, userID: {1}, c.ID: nil} {
		got, err := tf.Stats().DailyPosts(t.Context(), from, 1, who)
		if err != nil {
			t.Fatal(err)
		}
		if n := got.ByKind[rule.ThreadDirect]; !slices.Equal(n, want) {
			t.Errorf("identity %d counts direct posts %v, want %v", who, n, want)
		}
	}
}
