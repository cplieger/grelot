package product

import (
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// TestWriteAnswersCarryTheirNames checks that the writes below answer the
// name of every identity their row names, read in their own write.
func TestWriteAnswersCarryTheirNames(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/x")
	named := func(t *testing.T, what string, names map[ids.Identity]store.Named, want map[ids.Identity]ids.Name) {
		t.Helper()
		for id, n := range want {
			if got := names[id]; got.Name != n || !got.Registered {
				t.Errorf("%s answered %d as %+v, want %s", what, id, got, n)
			}
		}
	}
	task := openTask(t, tf, a.ID, "/workspace/x", "names", true)
	named(t, "the create", task.Names, map[ids.Identity]ids.Name{a.ID: "aa"})
	given, err := tf.Tasks().Give(t.Context(), task.ID, a.ID, "bb")
	if err != nil {
		t.Fatal(err)
	}
	named(t, "the give", given.Names, map[ids.Identity]ids.Name{b.ID: "bb"})
	waited, err := tf.Tasks().Wait(t.Context(), task.ID, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	named(t, "the wait", waited.Names, map[ids.Identity]ids.Name{b.ID: "bb"})
	released, err := tf.Tasks().Act(t.Context(), task.ID, rule.Call{Action: rule.ActionRelease, Caller: int64(b.ID)}, false)
	if err != nil || released.LastOwner != b.ID {
		t.Fatalf("the release answered %+v, %v; want bb as its last owner", released, err)
	}
	named(t, "the release", released.Names, map[ids.Identity]ids.Name{b.ID: "bb"})
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	rp, err := tf.Messages().Replace(t.Context(), &store.Replace{Ref: p.Message.Ref(), By: a.ID, Subject: "s2", Body: "b2"})
	if err != nil {
		t.Fatal(err)
	}
	named(t, "the replace", rp.Names, map[ids.Identity]ids.Name{a.ID: "aa"})
	rm, err := tf.Messages().Remove(t.Context(), store.Remove{Kind: store.RemovalDeleted, Ref: p.Message.Ref(), By: userID})
	if err != nil || !rm.First {
		t.Fatalf("the delete answered %+v, %v; want the first removal", rm, err)
	}
	named(t, "the delete", rm.Names, map[ids.Identity]ids.Name{a.ID: "aa", userID: userName})
}
