package product

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// markRead acks who's delivery of the post id now, as a page listing it
// alone is acked.
func markRead(t *testing.T, tf *testFile, id ids.Message, who ids.Identity) {
	t.Helper()
	seq := deliveryOf(t, tf, id, who).Seq
	now := tf.clock.now()
	if err := tf.Messages().Ack(t.Context(), who, store.Ack{At: now, Head: headNow(t, tf), Lo: seq, Hi: seq}); err != nil {
		t.Fatalf("ack post %d for %d: %v", id, who, err)
	}
}

// headNow is the file's newest commit stamp, the head an inbox read made
// now carries.
func headNow(t *testing.T, tf *testFile) time.Time {
	t.Helper()
	var head time.Time
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		head, _, err = r.StampHead()
		return err
	})
	if err != nil {
		t.Fatalf("StampHead: %v", err)
	}
	return head
}

// deliveryOf is who's delivery of the post id.
func deliveryOf(t *testing.T, tf *testFile, id ids.Message, who ids.Identity) deliveryRow {
	t.Helper()
	var d deliveryRow
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		d, _, err = deliveries.Get(r, deliveryKey{Table: tablePosts, ID: int64(id), Who: int64(who)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func replacement(by ids.Identity, id ids.Message, subject string) store.Replace {
	return store.Replace{Ref: ids.MessageRef{Kind: ids.MessagePost, ID: id}, By: by, Subject: subject, Body: "new body"}
}

func TestAReplaceRearmsReadDeliveries(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "a")
	b := agent(t, tf, "b")
	c := agent(t, tf, "c")
	follow(t, tf, pathFollow(c.ID, "/workspace/lib", rule.LevelMentions))
	p := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNames, "b"))
	markRead(t, tf, p.Message.ID, b.ID)
	tf.clock.advance(10 * time.Minute)
	got, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, "fixed")))
	if err != nil {
		t.Fatal(err)
	}
	now := testStart.Add(10 * time.Minute)
	if !got.Changed || got.Rearmed != 1 || !got.RetractBy.Equal(testStart.Add(time.Hour)) {
		t.Errorf("answered changed %v rearmed %d retract_by %v, want true, 1, %v", got.Changed, got.Rearmed, got.RetractBy, testStart.Add(time.Hour))
	}
	if got.Message.Subject != "fixed" || !got.Message.ReplacedAt.Equal(now) || got.Message.ID != p.Message.ID {
		t.Errorf("the sender's row %+v, want post %d replaced at %v", got.Message, p.Message.ID, now)
	}
	if d := deliveryOf(t, tf, p.Message.ID, b.ID); !d.Read.IsZero() || !d.ReplacedAt.Equal(now) || !d.Woken {
		t.Errorf("@b's delivery %+v, want unread again, stamped and still woken", d)
	}
	if d := deliveryOf(t, tf, p.Message.ID, c.ID); !d.Read.IsZero() || !d.ReplacedAt.IsZero() || d.Woken {
		t.Errorf("@c's delivery %+v, want unread, quiet and unstamped", d)
	}
	t.Run("history shows one row at its place", func(t *testing.T) {
		for reader, stamped := range map[ids.Identity]bool{b.ID: true, c.ID: false} {
			h := history(t, tf, &store.HistoryQuery{Thread: p.Message.Thread, Reader: reader, Window: store.Window{Limit: 10}})
			if len(h.Rows) != 1 || h.Rows[0].Seq != p.Message.Seq || h.Rows[0].Subject != "fixed" {
				t.Fatalf("history %+v, want the one replaced row at seq %d", h.Rows, p.Message.Seq)
			}
			if h.Rows[0].ReplacedAt.IsZero() == stamped {
				t.Errorf("reader %d reads replaced_at %v, want it set %v", reader, h.Rows[0].ReplacedAt, stamped)
			}
		}
	})
	t.Run("an identical replace changes nothing", func(t *testing.T) {
		again, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, "fixed")))
		if err != nil || again.Changed || again.Rearmed != 0 {
			t.Errorf("answered %+v, %v; want unchanged with nothing re-armed", again, err)
		}
	})
	t.Run("another identity", func(t *testing.T) {
		if _, err := tf.Messages().Replace(t.Context(), new(replacement(b.ID, p.Message.ID, "x"))); !errors.Is(err, store.ErrNotSender) {
			t.Errorf("answered %v, want ErrNotSender", err)
		}
	})
	t.Run("a server post", func(t *testing.T) {
		poll := post(t, tf, openPoll(a.ID, at("/workspace/lib"), 1, "A", "B"))
		post(t, tf, ballot(a.ID, poll.Message.ID, "A"))
		reached := int64(0)
		_ = tf.view(t.Context(), func(r *bolttable.ReadTx) error {
			cs, err := comments(r, rule.AboutPoll, int64(poll.Message.ID))
			for i := range cs {
				if cs[i].Status != "" {
					reached = cs[i].id
				}
			}
			return err
		})
		if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, ids.Message(reached), "x"))); !errors.Is(err, store.ErrNotSender) {
			t.Errorf("answered %v, want ErrNotSender", err)
		}
	})
	t.Run("a missing post", func(t *testing.T) {
		if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, 999, "x"))); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("answered %v, want ErrNotFound", err)
		}
	})
	t.Run("at the window's end", func(t *testing.T) {
		tf.clock.advance(50 * time.Minute)
		if _, err := tf.Messages().Replace(t.Context(), new(replacement(a.ID, p.Message.ID, "late"))); !errors.Is(err, store.ErrRetractClosed) {
			t.Errorf("answered %v, want ErrRetractClosed", err)
		}
	})
}

func TestReplaceABallot(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "runner", "/workspace/lib")
	voter := agent(t, tf, "voter", "/workspace/lib")
	w := openPoll(runner.ID, at("/workspace/lib"), 0, "A", "B")
	w.Poll.ClosesIn = 30 * time.Minute
	poll := post(t, tf, w)
	b := post(t, tf, ballot(voter.ID, poll.Message.ID, "A"))
	counts := func() []rule.OptionCount {
		h := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: voter.ID, Window: store.Window{Limit: 10}})
		return h.Rows[0].Poll.Options
	}
	choose := func(c string) store.Replace {
		r := replacement(voter.ID, b.Message.ID, "B after all")
		r.Choice = &c
		return r
	}
	if _, err := tf.Messages().Replace(t.Context(), new(choose("B"))); err != nil {
		t.Fatal(err)
	}
	if got := counts(); !slices.Equal(got, []rule.OptionCount{{Option: "A", Count: 0}, {Option: "B", Count: 1}}) {
		t.Errorf("counts %v, want A 0, B 1", got)
	}
	h := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: voter.ID, Window: store.Window{Limit: 10}})
	if mine := h.Rows[0].Poll.Mine; mine == nil || mine.Choice != "B" || !mine.ReplaceBy.Equal(testStart.Add(30*time.Minute)) {
		t.Errorf("mine %+v, want B replaceable until the close", mine)
	}
	t.Run("a choice the poll lacks", func(t *testing.T) {
		_, err := tf.Messages().Replace(t.Context(), new(choose("C")))
		rootErrOf(t, err, store.ErrPollChoiceUnknown)
	})
	t.Run("a choice on a post that is not a ballot", func(t *testing.T) {
		p := post(t, tf, root(voter.ID, at("/workspace/lib"), rule.WakeNone))
		r := replacement(voter.ID, p.Message.ID, "x")
		r.Choice = new("A")
		if _, err := tf.Messages().Replace(t.Context(), &r); !errors.Is(err, store.ErrChoiceNotBallot) {
			t.Errorf("answered %v, want ErrChoiceNotBallot", err)
		}
	})
	t.Run("the poll itself", func(t *testing.T) {
		tf.clock.advance(time.Minute)
		if _, err := tf.Messages().Replace(t.Context(), new(replacement(runner.ID, poll.Message.ID, "x"))); !errors.Is(err, store.ErrReplacePoll) {
			t.Errorf("answered %v, want ErrReplacePoll", err)
		}
		if got := postRowOf(t, tf, poll.Message.ID); got.Subject != "s" {
			t.Errorf("the poll's subject is %q, want it unchanged", got.Subject)
		}
	})
	t.Run("after the close", func(t *testing.T) {
		tf.clock.advance(30 * time.Minute)
		_, err := tf.Messages().Replace(t.Context(), new(choose("A")))
		rootErrOf(t, err, store.ErrPollClosed)
	})
}

// A ballot on a removed poll is never offered for a replace: its render
// answers no replace_by and its replace is refused root_unknown, one
// predicate deciding both.
func TestABallotOnARemovedPollIsNotReplaceable(t *testing.T) {
	tf := newFile(t, nil)
	runner := agent(t, tf, "runner", "/workspace/lib")
	voter := agent(t, tf, "voter", "/workspace/lib")
	w := openPoll(runner.ID, at("/workspace/lib"), 0, "A", "B")
	w.Poll.ClosesIn = 30 * time.Minute
	poll := post(t, tf, w)
	b := post(t, tf, ballot(voter.ID, poll.Message.ID, "A"))
	if _, _, err := ownerDelete(t, tf, poll.Message.Ref()); err != nil {
		t.Fatal(err)
	}
	h := history(t, tf, &store.HistoryQuery{Thread: poll.Message.Thread, Reader: voter.ID, Window: store.Window{Limit: 10}})
	for i := range h.Rows {
		if pl := h.Rows[i].Poll; pl != nil && pl.Mine != nil && !pl.Mine.ReplaceBy.IsZero() {
			t.Errorf("the removed poll answers the ballot replaceable until %v", pl.Mine.ReplaceBy)
		}
	}
	_, err := tf.Messages().Replace(t.Context(), new(replacement(voter.ID, b.Message.ID, "B after all")))
	rootErrOf(t, err, store.ErrRootUnknown)
}

func TestAReplaceCarriesItsSecretFlag(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "a")
	b := agent(t, tf, "b")
	p := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNames, "b"))
	r := replacement(a.ID, p.Message.ID, "key")
	r.SecretWarned = true
	if _, err := tf.Messages().Replace(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	h := history(t, tf, &store.HistoryQuery{Thread: p.Message.Thread, Reader: b.ID, Window: store.Window{Limit: 10}})
	if !h.Rows[0].SecretWarned {
		t.Error("a replacement that matched a secret pattern carries no flag")
	}
	r.Subject, r.SecretWarned = "clean", false
	if _, err := tf.Messages().Replace(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	if postRowOf(t, tf, p.Message.ID).SecretWarned {
		t.Error("a clean replacement kept the flag")
	}
}

func TestADelegatesPostIsReplacedByItsParent(t *testing.T) {
	if !servesLeases {
		t.Skip("this build serves no leases, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada")
	sub := spawnDelegate(t, tf, &ada, "review")
	p := post(t, tf, root(sub.ID, at("/workspace/lib"), rule.WakeNone))
	got, err := tf.Messages().Replace(t.Context(), new(replacement(ada.ID, p.Message.ID, "by the parent")))
	if err != nil || !got.Changed || got.Message.ReplacedAt.IsZero() {
		t.Errorf("answered %+v, %v; want the parent's replace with its replaced_at", got, err)
	}
}
