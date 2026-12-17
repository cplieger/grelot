package product

import (
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// on is from's comment on the root about names, waking wake and names.
func on(from ids.Identity, about store.About, wake rule.Wake, names ...ids.Name) *store.PostWrite {
	return &store.PostWrite{Subject: "c", Body: "b", Wake: wake, Names: names, About: about, Sender: from}
}

func aboutPost(id ids.Message) store.About { return store.About{Kind: rule.AboutPost, ID: int64(id)} }

func aboutPoll(id ids.Message) store.About { return store.About{Kind: rule.AboutPoll, ID: int64(id)} }

// ballot is from's ballot of choice in poll.
func ballot(from ids.Identity, poll ids.Message, choice string) *store.PostWrite {
	w := on(from, aboutPoll(poll), rule.WakeNone)
	w.Choice = choice
	return w
}

// openPoll is from's poll at target over options, closing in an hour and
// waking from at count ballots.
func openPoll(from ids.Identity, target store.Target, count int, options ...string) *store.PostWrite {
	w := root(from, target, rule.WakeNone)
	w.Poll = &store.PollWrite{Options: options, ClosesIn: time.Hour, BallotCount: count}
	return w
}

// A retracted poll is a tombstone whose ballots stay readable in its
// list, takes no ballot change (root_unknown), and notices its
// readers under its own kind.
func TestARetractedPoll(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "rr", "/workspace/x")
	v := agent(t, tf, "vv", "/workspace/x")
	poll := post(t, tf, openPoll(runner.ID, at("/workspace/x"), 5, "A", "B"))
	b := post(t, tf, ballot(v.ID, poll.Message.ID, "A"))
	markRead(t, tf, poll.Message.ID, v.ID)
	if _, _, err := retract(t, tf, runner.ID, poll.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	got, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: aboutPoll(poll.Message.ID), Reader: v.ID, Window: store.Window{Limit: 50, As: v.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Root == nil || got.Root.Message == nil || got.Root.Message.Removal == nil {
		t.Errorf("the about read's root is %+v, want the poll's tombstone", got.Root)
	}
	if listed := messageIDs(got.Page.Rows); !slices.Contains(listed, b.Message.ID) {
		t.Errorf("the about read lists %v, want the ballot %d", listed, b.Message.ID)
	}
	_, err = tf.Messages().Replace(t.Context(), &store.Replace{Ref: b.Message.Ref(), By: v.ID, Subject: "c", Body: "b", Choice: new("B")})
	rootErrOf(t, err, store.ErrRootUnknown)
	if ns := noticesFor(t, tf, v.ID); len(ns) != 1 || ns[0].Ref != poll.Message.Ref() {
		t.Errorf("notices %+v, want one naming %s", ns, poll.Message.Ref())
	}
}

// rootErrOf answers err's root refusal, failing unless it wraps want.
func rootErrOf(t *testing.T, err, want error) *store.RootError {
	t.Helper()
	e, ok := errors.AsType[*store.RootError](err)
	if !ok || !errors.Is(err, want) {
		t.Fatalf("answered %v, want a RootError wrapping %v", err, want)
	}
	return e
}

// postRowOf is the posts table's row id.
func postRowOf(t *testing.T, tf *testFile, id ids.Message) postRow {
	t.Helper()
	var row postRow
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		row, _, err = posts.Get(r, int64(id))
		return err
	})
	if err != nil {
		t.Fatalf("Get post %d: %v", id, err)
	}
	return row
}

func TestRootResolution(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada", "/workspace/lib")
	bob := agent(t, tf, "bob", "/workspace/lib")
	topic := post(t, tf, root(ada.ID, at("/workspace/lib"), rule.WakeNone))
	first := post(t, tf, on(bob.ID, aboutPost(topic.Message.ID), rule.WakeNone))
	t.Run("a comment on a comment joins its root", func(t *testing.T) {
		c := post(t, tf, on(bob.ID, aboutPost(first.Message.ID), rule.WakeNone))
		if c.Message.About.Kind != rule.AboutPost || c.Message.About.ID != int64(topic.Message.ID) {
			t.Errorf("about %+v, want post:%d", c.Message.About, topic.Message.ID)
		}
		if c.Message.Thread != topic.Message.Thread {
			t.Errorf("thread %d, want the root's %d", c.Message.Thread, topic.Message.Thread)
		}
	})
	t.Run("a post in a direct thread takes no comment", func(t *testing.T) {
		w := direct("bob")
		w.Sender = ada.ID
		d := post(t, tf, w)
		_, err := tf.Messages().Post(t.Context(), on(bob.ID, aboutPost(d.Message.ID), rule.WakeNone))
		rootErrOf(t, err, store.ErrRootElsewhere)
	})
	poll := post(t, tf, openPoll(ada.ID, at("/workspace/lib"), 0, "A", "B"))
	b := post(t, tf, ballot(bob.ID, poll.Message.ID, "A"))
	t.Run("a post ref naming a ballot names its poll", func(t *testing.T) {
		_, err := tf.Messages().Post(t.Context(), on(bob.ID, aboutPost(b.Message.ID), rule.WakeNone))
		e := rootErrOf(t, err, store.ErrRootKindMismatch)
		if e.Root == nil || *e.Root != (store.RootRef{Kind: rule.AboutPoll, ID: ids.Root(poll.Message.ID)}) {
			t.Errorf("detail %+v, want poll:%d", e.Root, poll.Message.ID)
		}
	})
	t.Run("a poll ref naming a plain post", func(t *testing.T) {
		_, err := tf.Messages().Post(t.Context(), ballot(bob.ID, topic.Message.ID, "A"))
		e := rootErrOf(t, err, store.ErrRootKindMismatch)
		if e.Root == nil || *e.Root != (store.RootRef{Kind: rule.AboutPost, ID: ids.Root(topic.Message.ID)}) {
			t.Errorf("detail %+v, want post:%d", e.Root, topic.Message.ID)
		}
	})
	for name, about := range map[string]store.About{
		"a task work does not hold": {Kind: rule.AboutTask, ID: 999},
		"a post no row holds":       {Kind: rule.AboutPost, ID: 999},
		"a poll no row holds":       {Kind: rule.AboutPoll, ID: 999},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tf.Messages().Post(t.Context(), on(bob.ID, about, rule.WakeNone))
			rootErrOf(t, err, store.ErrRootUnknown)
		})
	}
	t.Run("a poll linking a task work does not hold", func(t *testing.T) {
		w := openPoll(ada.ID, at("/workspace/lib"), 0, "A", "B")
		w.Poll.Task = 31
		_, err := tf.Messages().Post(t.Context(), w)
		rootErrOf(t, err, store.ErrRootUnknown)
	})
	t.Run("a choice on a comment that is not a ballot", func(t *testing.T) {
		w := on(bob.ID, aboutPost(topic.Message.ID), rule.WakeNone)
		w.Choice = "A"
		if _, err := tf.Messages().Post(t.Context(), w); !errors.Is(err, store.ErrChoiceNotBallot) {
			t.Errorf("answered %v, want ErrChoiceNotBallot", err)
		}
	})
}

func TestACommentReachesItsRootsAudience(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "a", "/workspace/lib")
	b := agent(t, tf, "b")
	c := agent(t, tf, "c")
	d := agent(t, tf, "d")
	e := agent(t, tf, "e")
	follow(t, tf, pathFollow(e.ID, "/workspace/lib", rule.LevelAll))
	topic := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNone))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(topic.Message.ID))}, Who: d.ID})
	got := post(t, tf, on(b.ID, aboutPost(topic.Message.ID), rule.WakeNames, "c"))
	want := map[ids.Identity]bool{a.ID: true, c.ID: true, d.ID: true}
	if w := woken(t, tf, got.Message.Ref()); !maps.Equal(w, want) {
		t.Errorf("deliveries %v, want the author and @c woken and the follower woken, never the path follower", w)
	}
	if got.Comments != 1 || got.Following {
		t.Errorf("answer comments %d following %v, want 1 and false", got.Comments, got.Following)
	}
	if got.FollowHint != nil {
		t.Errorf("a comment answered the follow hint %+v", got.FollowHint)
	}
	t.Run("the root's author commenting reaches its followers and names only", func(t *testing.T) {
		own := post(t, tf, on(a.ID, aboutPost(topic.Message.ID), rule.WakeNone))
		if w := woken(t, tf, own.Message.Ref()); !maps.Equal(w, map[ids.Identity]bool{d.ID: true}) {
			t.Errorf("deliveries %v, want the follower alone", w)
		}
		if !own.Following {
			t.Error("the author's own comment answered following false")
		}
	})
}

func TestHistoryListsRootsWithTheirComments(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "a", "/workspace/lib")
	b := agent(t, tf, "b")
	d := agent(t, tf, "d")
	topic := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNone))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(topic.Message.ID))}, Who: d.ID})
	c1 := post(t, tf, on(b.ID, aboutPost(topic.Message.ID), rule.WakeNone))
	c2 := post(t, tf, on(d.ID, aboutPost(topic.Message.ID), rule.WakeNone))
	for _, tc := range []struct {
		name      string
		reader    ids.Identity
		following bool
	}{
		{name: "its author", reader: a.ID, following: true},
		{name: "a follower", reader: d.ID, following: true},
		{name: "a commenter that does not follow", reader: b.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := history(t, tf, &store.HistoryQuery{Thread: topic.Message.Thread, Reader: tc.reader, Window: store.Window{Limit: 10}})
			if got := messageIDs(p.Rows); !slices.Equal(got, []ids.Message{topic.Message.ID}) {
				t.Fatalf("history lists %v, want the root alone", got)
			}
			if p.Rows[0].Comments != 2 || p.Rows[0].Following != tc.following {
				t.Errorf("root comments %d following %v, want 2 and %v", p.Rows[0].Comments, p.Rows[0].Following, tc.following)
			}
		})
	}
	t.Run("the about read lists the comments newest first beside the root", func(t *testing.T) {
		got, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: aboutPost(c1.Message.ID), Reader: b.ID, Window: store.Window{Limit: 10}})
		if err != nil {
			t.Fatal(err)
		}
		if ms := messageIDs(got.Page.Rows); !slices.Equal(ms, []ids.Message{c2.Message.ID, c1.Message.ID}) {
			t.Errorf("comments %v, want %v", ms, []ids.Message{c2.Message.ID, c1.Message.ID})
		}
		if got.Root == nil || got.Root.Message == nil || got.Root.Message.ID != topic.Message.ID || got.Root.Message.Comments != 2 {
			t.Errorf("root %+v, want post %d with 2 comments", got.Root, topic.Message.ID)
		}
		if a := got.Page.Rows[0].About; a.Subject != "s" || a.Removed {
			t.Errorf("a comment's about %+v, want the root's subject", a)
		}
	})
	for name, about := range map[string]store.About{"a post": aboutPost(999), "a task": {Kind: rule.AboutTask, ID: 999}} {
		t.Run("an about naming no "+name+" answers an empty page", func(t *testing.T) {
			got, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: about, Reader: b.ID, Window: store.Window{Limit: 10}})
			if err != nil || len(got.Page.Rows) != 0 {
				t.Errorf("answered %d rows, %v; want none and no error", len(got.Page.Rows), err)
			}
		})
	}
}

func TestFollowARoot(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "a", "/workspace/lib")
	b := agent(t, tf, "b")
	topic := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNone))
	c := post(t, tf, on(a.ID, aboutPost(topic.Message.ID), rule.WakeNone))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(c.Message.ID))}, Who: b.ID})
	want := subKey{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(topic.Message.ID))}, Who: int64(b.ID), Reason: rule.ReasonFollow}
	if got := keysOf(subscriptionsOfWho(t, tf, b.ID)); !slices.Equal(got, []subKey{want}) {
		t.Errorf("rows %v, want the root's follow %v", got, want)
	}
	t.Run("a follow of a poll", func(t *testing.T) {
		poll := post(t, tf, openPoll(a.ID, at("/workspace/lib"), 0, "A", "B"))
		follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(poll.Message.ID))}, Who: b.ID})
		if n := len(subscriptionsOfWho(t, tf, b.ID)); n != 2 {
			t.Errorf("%d rows, want the post's and the poll's", n)
		}
	})
	t.Run("an unfollow of the comment ends the root's row", func(t *testing.T) {
		if err := tf.Messages().Unfollow(t.Context(), store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(c.Message.ID))}, Who: b.ID}); err != nil {
			t.Fatal(err)
		}
		if _, ok := subscriptionsOfWho(t, tf, b.ID)[want]; ok {
			t.Error("the root's follow outlived its unfollow")
		}
	})
}

func TestBallots(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "runner", "/workspace/lib")
	voter := agent(t, tf, "voter", "/workspace/lib")
	other := agent(t, tf, "other")
	poll := post(t, tf, openPoll(runner.ID, at("/workspace/lib"), 0, "A", "B", "C"))
	t.Run("a voter the poll did not reach", func(t *testing.T) {
		_, err := tf.Messages().Post(t.Context(), ballot(other.ID, poll.Message.ID, "A"))
		rootErrOf(t, err, store.ErrPollUnreached)
	})
	t.Run("the runner votes in its own poll", func(t *testing.T) {
		post(t, tf, ballot(runner.ID, poll.Message.ID, "B"))
	})
	first := post(t, tf, ballot(voter.ID, poll.Message.ID, "A"))
	t.Run("a second ballot names the first", func(t *testing.T) {
		_, err := tf.Messages().Post(t.Context(), ballot(voter.ID, poll.Message.ID, "B"))
		e := rootErrOf(t, err, store.ErrPollVoted)
		if e.Ballot == nil || *e.Ballot != first.Message.Ref() {
			t.Errorf("detail %+v, want %v", e.Ballot, first.Message.Ref())
		}
	})
	t.Run("a choice the poll lacks lists its options", func(t *testing.T) {
		voter2 := agent(t, tf, "voter2", "/workspace/lib")
		p := post(t, tf, openPoll(runner.ID, at("/workspace/lib"), 0, "A", "B", "C"))
		_, err := tf.Messages().Post(t.Context(), ballot(voter2.ID, p.Message.ID, "D"))
		e := rootErrOf(t, err, store.ErrPollChoiceUnknown)
		if !slices.Equal(e.Options, []string{"A", "B", "C"}) {
			t.Errorf("options %v, want A, B, C", e.Options)
		}
	})
	t.Run("a ballot at the close", func(t *testing.T) {
		late := agent(t, tf, "late", "/workspace/lib")
		w := openPoll(runner.ID, at("/workspace/lib"), 0, "A", "B")
		w.Poll.ClosesIn = 10 * time.Minute
		p := post(t, tf, w)
		tf.clock.advance(10 * time.Minute)
		_, err := tf.Messages().Post(t.Context(), ballot(late.ID, p.Message.ID, "A"))
		e := rootErrOf(t, err, store.ErrPollClosed)
		if !e.ClosesAt.Equal(p.Message.At.Add(10 * time.Minute)) {
			t.Errorf("closes_at %v, want %v", e.ClosesAt, p.Message.At.Add(10*time.Minute))
		}
	})
}

func TestABallotWakesNoOne(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "runner", "/workspace/lib")
	v1 := agent(t, tf, "v1", "/workspace/lib")
	v2 := agent(t, tf, "v2", "/workspace/lib")
	v3 := agent(t, tf, "v3", "/workspace/lib")
	fan := agent(t, tf, "fan")
	c := agent(t, tf, "c", "/workspace/lib")
	poll := post(t, tf, openPoll(runner.ID, at("/workspace/lib"), 2, "A", "B"))
	follow(t, tf, store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: itoa(int64(poll.Message.ID))}, Who: fan.ID})
	w := ballot(v1.ID, poll.Message.ID, "A")
	w.Body = "@c I vote A"
	b1 := post(t, tf, w)
	if got := woken(t, tf, b1.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{runner.ID: false, fan.ID: false}) {
		t.Errorf("deliveries %v, want the runner's and the follower's, quiet, and none to @c (%d)", got, c.ID)
	}
	reachedPosts := func() []keyedPost {
		var out []keyedPost
		_ = tf.view(t.Context(), func(r *bolttable.ReadTx) error {
			cs, err := comments(r, rule.AboutPoll, int64(poll.Message.ID))
			for i := range cs {
				if cs[i].Status == rule.StatusPollReached {
					out = append(out, cs[i])
				}
			}
			return err
		})
		return out
	}
	post(t, tf, ballot(v2.ID, poll.Message.ID, "B"))
	got := reachedPosts()
	if len(got) != 1 {
		t.Fatalf("%d poll_reached posts after the second ballot, want 1", len(got))
	}
	if got[0].Count != 2 || !slices.Equal(got[0].Counts, []countRow{{Option: "A", Count: 1}, {Option: "B", Count: 1}}) {
		t.Errorf("poll_reached fact count %d counts %v, want 2 and A 1, B 1", got[0].Count, got[0].Counts)
	}
	if w := woken(t, tf, ids.MessageRef{Kind: ids.MessagePost, ID: ids.Message(got[0].id)}); !maps.Equal(w, map[ids.Identity]bool{runner.ID: true}) {
		t.Errorf("poll_reached deliveries %v, want the runner alone, woken", w)
	}
	if !postRowOf(t, tf, poll.Message.ID).Poll.Reached {
		t.Error("the poll's reached flag is not set")
	}
	post(t, tf, ballot(v3.ID, poll.Message.ID, "B"))
	if n := len(reachedPosts()); n != 1 {
		t.Errorf("%d poll_reached posts after a third ballot, want 1", n)
	}
	t.Run("the count is of agent comments", func(t *testing.T) {
		p := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: runner.ID, Window: store.Window{Limit: 10}})
		if len(p.Rows) != 1 || p.Rows[0].Comments != 3 {
			t.Fatalf("history %+v, want the poll with 3 comments", p.Rows)
		}
		pl := p.Rows[0].Poll
		if pl == nil || !slices.Equal(pl.Options, []rule.OptionCount{{Option: "A", Count: 1}, {Option: "B", Count: 2}}) || pl.Closed || pl.Result != nil {
			t.Errorf("poll %+v, want open with A 1, B 2", pl)
		}
	})
	t.Run("the choice filter keeps one option's ballots", func(t *testing.T) {
		got, err := tf.Messages().History(t.Context(), &store.HistoryQuery{About: aboutPoll(poll.Message.ID), Choice: "B", Reader: v2.ID, Window: store.Window{Limit: 10}})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(got.Page.Rows); n != 2 {
			t.Errorf("%d rows, want the two B ballots", n)
		}
		pl := got.Root.Message.Poll
		if pl == nil || pl.Mine == nil || pl.Mine.Choice != "B" || len(pl.Options) != 2 {
			t.Errorf("root poll %+v, want every option's count and v2's B ballot", pl)
		}
	})
	t.Run("the closed poll's result", func(t *testing.T) {
		tf.clock.advance(time.Hour)
		p := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: v1.ID, Window: store.Window{Limit: 10}})
		pl := p.Rows[0].Poll
		if pl == nil || !pl.Closed || pl.Result == nil || pl.Result.Outcome != rule.OutcomeWon || !slices.Equal(pl.Result.Options, []string{"B"}) {
			t.Errorf("poll %+v, want closed, won by B", pl)
		}
		if pl.Mine == nil || !pl.Mine.ReplaceBy.IsZero() {
			t.Errorf("mine %+v, want v1's ballot past its replace", pl.Mine)
		}
	})
}

func TestAPollInAnnounce(t *testing.T) {
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	bob := agent(t, tf, "bob")
	before := post(t, tf, root(ada.ID, announce, rule.WakeNone))
	poll := post(t, tf, openPoll(ada.ID, announce, 0, "A", "B"))
	after := post(t, tf, root(ada.ID, announce, rule.WakeNone))
	if ref := poll.Message.Ref(); ref.Kind != ids.MessagePoll {
		t.Errorf("ref %v, want a poll", ref)
	}
	if poll.Message.ID != 1 || postRowOf(t, tf, poll.Message.ID).Poll == nil {
		t.Errorf("poll %d, want the posts table's first id", poll.Message.ID)
	}
	if w := woken(t, tf, poll.Message.Ref()); !maps.Equal(w, map[ids.Identity]bool{userID: false, bob.ID: false}) {
		t.Errorf("deliveries %v, want every identity's", w)
	}
	p := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: bob.ID, Window: store.Window{Limit: 10}})
	if got := messageIDs(p.Rows); !slices.Equal(got, []ids.Message{after.Message.ID, poll.Message.ID, before.Message.ID}) {
		t.Errorf("announce lists %v, want the announcements and the poll in seq order, newest first", got)
	}
	b := post(t, tf, ballot(bob.ID, poll.Message.ID, "A"))
	if b.Message.Ref().Kind != ids.MessagePost {
		t.Errorf("a ballot in announce is %v, want a post", b.Message.Ref())
	}
}

func TestTaskPollsWithNoTask(t *testing.T) {
	tf := newFile(t, nil)
	got, err := tf.Messages().TaskPolls(t.Context(), 31)
	if err != nil || len(got) != 0 {
		t.Errorf("answered %v, %v; want none", got, err)
	}
}
