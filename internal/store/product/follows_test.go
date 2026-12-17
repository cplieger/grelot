package product

import (
	"errors"
	"strconv"
	"testing"

	"github.com/cplieger/bolttable/v2/bolttabletest"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func pathFollow(who ids.Identity, p string, l rule.Level) store.Follow {
	return store.Follow{Target: rule.Target{Kind: rule.TargetPath, Key: p}, Level: l, Who: who}
}

func TestFollowAPath(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	key := followKey(pathFollow(ada.ID, "/workspace/other", ""))
	if err := tf.Messages().Follow(t.Context(), pathFollow(ada.ID, "/workspace/other", rule.LevelTasks)); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	if got := subscriptionsOfWho(t, tf, ada.ID)[key]; got != rule.LevelTasks {
		t.Errorf("the follow reads level %q, want tasks", got)
	}
	if err := tf.Messages().Follow(t.Context(), pathFollow(ada.ID, "/workspace/other", rule.LevelAll)); err != nil {
		t.Fatal(err)
	}
	if got := subscriptionsOfWho(t, tf, ada.ID)[key]; got != rule.LevelAll {
		t.Errorf("a repeat follow reads level %q, want all", got)
	}
	if err := tf.Messages().Unfollow(t.Context(), pathFollow(ada.ID, "/workspace/other", "")); err != nil {
		t.Fatal(err)
	}
	if _, ok := subscriptionsOfWho(t, tf, ada.ID)[key]; ok {
		t.Error("the unfollow left the row")
	}
	if err := tf.Messages().Unfollow(t.Context(), pathFollow(ada.ID, "/workspace/other", "")); err != nil {
		t.Errorf("a second unfollow answered %v, want nothing changed", err)
	}
}

func TestUnfollowKeepsRowsOfOtherReasons(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	mustReserve(t, tf, ada.ID, "/workspace/grelot")
	if err := tf.Messages().Follow(t.Context(), pathFollow(ada.ID, "/workspace/grelot", rule.LevelAll)); err != nil {
		t.Fatal(err)
	}
	if err := tf.Messages().Unfollow(t.Context(), pathFollow(ada.ID, "/workspace/grelot", "")); err != nil {
		t.Fatal(err)
	}
	subs := subscriptionsOfWho(t, tf, ada.ID)
	work := subKey{Target: rule.Target{Kind: rule.TargetPath, Key: "/workspace/grelot"}, Who: int64(ada.ID), Reason: rule.ReasonWork}
	if _, ok := subs[holdKey(int64(ada.ID), "/workspace/grelot")]; !ok {
		t.Errorf("the unfollow removed the hold row: %v", subs)
	}
	if _, ok := subs[work]; !ok {
		t.Errorf("the unfollow removed the work row: %v", subs)
	}
}

func TestFollowTargetsWithNoRow(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	for _, kind := range []rule.TargetKind{rule.TargetTask, rule.TargetPost} {
		t.Run(string(kind), func(t *testing.T) {
			err := tf.Messages().Follow(t.Context(), store.Follow{Target: rule.Target{Kind: kind, Key: "7"}, Who: ada.ID})
			if e, ok := errors.AsType[*store.RootError](err); !ok || !errors.Is(e, store.ErrRootUnknown) {
				t.Errorf("answered %v, want a RootError wrapping ErrRootUnknown", err)
			}
		})
	}
	t.Run("thread", func(t *testing.T) {
		err := tf.Messages().Follow(t.Context(), store.Follow{Target: rule.Target{Kind: rule.TargetThread, Key: "7"}, Level: rule.LevelAll, Who: ada.ID})
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("answered %v, want ErrNotFound", err)
		}
	})
	if subs := subscriptionsOfWho(t, tf, ada.ID); len(subs) != 1 {
		t.Errorf("a refused follow wrote a row: %v", subs)
	}
}

// A direct thread is followed only by a side of it: anyone else finds no
// thread, as its history refuses them.
func TestFollowADirectThreadOnlyAsASide(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	c := agent(t, tf, "cc", "/workspace/x")
	d := direct("bb")
	d.Sender = a.ID
	dm := post(t, tf, d)
	thread := rule.Target{Kind: rule.TargetThread, Key: strconv.FormatInt(int64(dm.Message.Thread), 10)}
	rows := len(subscriptionsOfWho(t, tf, c.ID))
	if err := tf.Messages().Follow(t.Context(), store.Follow{Target: thread, Level: rule.LevelAll, Who: c.ID}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a third agent's follow answered %v, want ErrNotFound", err)
	}
	if got := len(subscriptionsOfWho(t, tf, c.ID)); got != rows {
		t.Errorf("the refused follow wrote a row: %d rows, want %d", got, rows)
	}
	if err := tf.Messages().Follow(t.Context(), store.Follow{Target: thread, Level: rule.LevelAll, Who: b.ID}); err != nil {
		t.Errorf("a side's follow answered %v", err)
	}
}

func TestWorkPathsAreWorkRows(t *testing.T) {
	tf := newFile(t, nil)
	ada := register(t, tf, "k1", "s1", "ada")
	row := func(p string) subKey {
		return subKey{Target: rule.Target{Kind: rule.TargetPath, Key: p}, Who: int64(ada.ID), Reason: rule.ReasonWork}
	}
	if got, ok := subscriptionsOfWho(t, tf, ada.ID)[row("/workspace/grelot")]; !ok || got != rule.LevelMentions {
		t.Fatalf("the registration wrote no work row at mentions: %v", subscriptionsOfWho(t, tf, ada.ID))
	}
	paths := []ids.WorkPath{"/workspace/other", "/workspace/third"}
	if _, err := tf.Agents().Set(t.Context(), ada.ID, &store.IdentityPatch{Paths: &paths}); err != nil {
		t.Fatal(err)
	}
	subs := subscriptionsOfWho(t, tf, ada.ID)
	if _, ok := subs[row("/workspace/grelot")]; ok || len(subs) != 2 {
		t.Errorf("after the paths moved the rows are %v, want the two new work rows alone", subs)
	}
}

func TestSubscriptionKeysGolden(t *testing.T) {
	bolttabletest.GoldenKeys(t, subKeys, "testdata/subscription_key.golden", map[string]subKey{
		"path_hold": {Target: rule.Target{Kind: rule.TargetPath, Key: "/workspace/grelot"}, Who: 2, Reason: rule.ReasonHold},
		"task":      {Target: rule.Target{Kind: rule.TargetTask, Key: "31"}, Who: 3, Reason: rule.ReasonFollow},
	})
	bolttabletest.GoldenKeys(t, hintKeys, "testdata/follow_hint_key.golden", map[string]hintKey{"first": {Who: 2, Thread: 9}})
	bolttabletest.GoldenValues(t, subCodec, "testdata/subscription.golden", map[string]subscriptionRow{
		"path": {Level: rule.LevelTasks}, "root": {},
	})
	bolttabletest.GoldenValues(t, hintCodec, "testdata/follow_hint.golden", map[string]hintRow{"shown": {}})
}
