package product

import (
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// agent registers name from its own key and session, working on paths.
func agent(t *testing.T, tf *testFile, name ids.Name, paths ...ids.WorkPath) store.Identity {
	t.Helper()
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Name: name, KeyID: "k-" + string(name), Session: "s-" + string(name), Where: &testWhere, Paths: paths})
	if err != nil {
		t.Fatalf("Register %s: %v", name, err)
	}
	return got.Identity
}

// root is a root post by from to target, waking wake and names.
func root(from ids.Identity, target store.Target, wake rule.Wake, names ...ids.Name) *store.PostWrite {
	return &store.PostWrite{Subject: "s", Body: "b", Wake: wake, Names: names, Target: target, About: store.About{Kind: rule.AboutNone}, Sender: from}
}

func at(p ids.WorkPath) store.Target { return store.Target{Kind: rule.ThreadPath, Path: p} }

var announce = store.Target{Kind: rule.ThreadAnnounce}

func direct(to ids.Name) *store.PostWrite {
	return &store.PostWrite{Subject: "s", Body: "b", Wake: rule.WakeNone, Target: store.Target{Kind: rule.ThreadDirect}, To: to, About: store.About{Kind: rule.AboutNone}}
}

func post(t *testing.T, tf *testFile, w *store.PostWrite) store.Posted {
	t.Helper()
	got, err := tf.Messages().Post(t.Context(), w)
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	return got
}

// woken answers each recipient of the message ref names, true when its
// delivery wakes it.
func woken(t *testing.T, tf *testFile, ref ids.MessageRef) map[ids.Identity]bool {
	t.Helper()
	rs, err := tf.Messages().Receipts(t.Context(), ref, userID)
	if err != nil {
		t.Fatalf("Receipts %s: %v", ref, err)
	}
	out := map[ids.Identity]bool{}
	for _, r := range rs {
		if _, dup := out[r.Who]; dup {
			t.Errorf("%s has two deliveries to %d", ref, r.Who)
		}
		out[r.Who] = r.Woken
	}
	return out
}

func follow(t *testing.T, tf *testFile, f store.Follow) {
	t.Helper()
	if err := tf.Messages().Follow(t.Context(), f); err != nil {
		t.Fatalf("Follow %+v: %v", f, err)
	}
}

func threadFollow(who ids.Identity, thread ids.Thread, l rule.Level) store.Follow {
	return store.Follow{Target: rule.Target{Kind: rule.TargetThread, Key: itoa(int64(thread))}, Level: l, Who: who}
}

func TestAMentionOutsideOnesOwnFolder(t *testing.T) {
	tf := newFile(t, nil)
	worker := agent(t, tf, "worker", "/workspace/app")
	release := agent(t, tf, "release", "/workspace/release")
	loud := agent(t, tf, "loud", "/workspace/other")
	quiet := agent(t, tf, "quiet", "/workspace/other")
	follow(t, tf, pathFollow(loud.ID, "/workspace/lib", rule.LevelAll))
	follow(t, tf, pathFollow(quiet.ID, "/workspace/lib", rule.LevelMentions))
	p := post(t, tf, root(worker.ID, at("/workspace/lib"), rule.WakeNames, "release"))
	want := map[ids.Identity]bool{release.ID: true, loud.ID: true, quiet.ID: false}
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, want) {
		t.Errorf("deliveries %v, want %v", got, want)
	}
	t.Run("a named follower is delivered once", func(t *testing.T) {
		follow(t, tf, pathFollow(release.ID, "/workspace/lib", rule.LevelMentions))
		p := post(t, tf, root(worker.ID, at("/workspace/lib"), rule.WakeNames, "release"))
		if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, want) {
			t.Errorf("deliveries %v, want %v", got, want)
		}
	})
}

func TestAReplyToAnAnnouncement(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/b")
	c := agent(t, tf, "cc", "/workspace/c")
	p := post(t, tf, root(a.ID, announce, rule.WakeNone))
	if p.Message.Ref().Kind != ids.MessageAnnouncement {
		t.Fatalf("an announcement answered ref %s", p.Message.Ref())
	}
	quietly := map[ids.Identity]bool{userID: false, b.ID: false, c.ID: false}
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, quietly) {
		t.Errorf("an announcement naming nobody delivered %v, want %v", got, quietly)
	}
	t.Run("the reply to the sender wakes it alone", func(t *testing.T) {
		w := direct("aa")
		w.Sender = b.ID
		r := post(t, tf, w)
		if got, want := woken(t, tf, r.Message.Ref()), map[ids.Identity]bool{a.ID: true}; !maps.Equal(got, want) {
			t.Errorf("the reply delivered %v, want %v", got, want)
		}
	})
	t.Run("an announce follower at all wakes", func(t *testing.T) {
		follow(t, tf, threadFollow(c.ID, p.Message.Thread, rule.LevelAll))
		q := post(t, tf, root(a.ID, announce, rule.WakeNone))
		want := map[ids.Identity]bool{userID: false, b.ID: false, c.ID: true}
		if got := woken(t, tf, q.Message.Ref()); !maps.Equal(got, want) {
			t.Errorf("delivered %v, want %v", got, want)
		}
	})
	t.Run("a correction to all wakes everyone", func(t *testing.T) {
		q := post(t, tf, root(a.ID, announce, rule.WakeAll))
		want := map[ids.Identity]bool{userID: true, b.ID: true, c.ID: true}
		if got := woken(t, tf, q.Message.Ref()); !maps.Equal(got, want) {
			t.Errorf("delivered %v, want %v", got, want)
		}
	})
}

func TestAThreadFollowRoutesItsThreadOnly(t *testing.T) {
	tf := newFile(t, nil)
	poster := agent(t, tf, "poster", "/workspace/x")
	f := agent(t, tf, "fol", "/workspace/y")
	first := post(t, tf, root(poster.ID, at("/workspace/lib"), rule.WakeNone))
	follow(t, tf, threadFollow(f.ID, first.Message.Thread, rule.LevelMentions))
	next := post(t, tf, root(poster.ID, at("/workspace/lib"), rule.WakeNone))
	if got := woken(t, tf, next.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{f.ID: false}) {
		t.Errorf("the thread's next post delivered %v, want the follower quietly", got)
	}
	below := post(t, tf, root(poster.ID, at("/workspace/lib/sub"), rule.WakeNone))
	if got := woken(t, tf, below.Message.Ref()); len(got) != 0 {
		t.Errorf("a post below the path delivered %v, want none", got)
	}
}

func TestPostAndAnnouncementShareAnID(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/a")
	c := agent(t, tf, "cc", "/workspace/c")
	pp := post(t, tf, root(a.ID, at("/workspace/a"), rule.WakeNone))
	an := post(t, tf, root(c.ID, announce, rule.WakeNone))
	if pp.Message.ID != an.Message.ID {
		t.Fatalf("the first post is %d and the first announcement %d, want one id", pp.Message.ID, an.Message.ID)
	}
	if got := woken(t, tf, pp.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{b.ID: false}) {
		t.Errorf("post:%d delivered %v", pp.Message.ID, got)
	}
	want := map[ids.Identity]bool{userID: false, a.ID: false, b.ID: false}
	if got := woken(t, tf, an.Message.Ref()); !maps.Equal(got, want) {
		t.Errorf("announcement:%d delivered %v, want %v", an.Message.ID, got, want)
	}
	h, err := tf.Messages().History(t.Context(), &store.HistoryQuery{Window: store.Window{Limit: 10}, Reader: a.ID})
	if err != nil || len(h.Page.Rows) != 2 {
		t.Fatalf("history lists %+v, %v; want both", h.Page.Rows, err)
	}
	if refs := []ids.MessageRef{h.Page.Rows[0].Ref(), h.Page.Rows[1].Ref()}; refs[0] != an.Message.Ref() || refs[1] != pp.Message.Ref() {
		t.Errorf("history lists %v, want the announcement then the post", refs)
	}
	if _, err := tf.Messages().Receipts(t.Context(), ids.MessageRef{Kind: ids.MessagePost, ID: 9}, userID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("receipts of a missing post answered %v, want ErrNotFound", err)
	}
}

// watchOf is the read-receipt watch of the message ref names.
func watchOf(t *testing.T, tf *testFile, ref ids.MessageRef) (watchRow, bool) {
	t.Helper()
	var w watchRow
	var found bool
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		var err error
		w, found, err = receiptWatches.Get(r, msgKeyOf(ref))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return w, found
}

func TestNotifyRead(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	b := agent(t, tf, "bb", "/workspace/a")
	c := agent(t, tf, "cc", "/workspace/a")
	t.Run("named readers, an unknown one reported", func(t *testing.T) {
		w := root(a.ID, at("/workspace/a"), rule.WakeNone)
		w.NotifyRead, w.By = []ids.Name{"bb", "zz"}, time.Hour
		p := post(t, tf, w)
		got, found := watchOf(t, tf, p.Message.Ref())
		if !found || !slices.Equal(got.Who, []int64{int64(b.ID)}) || got.Sender != int64(a.ID) || !got.By.Equal(tf.now().Add(time.Hour)) {
			t.Errorf("watch %+v, %v; want bb's by an hour from now", got, found)
		}
		if !slices.Equal(p.Unmatched, []ids.Name{"zz"}) {
			t.Errorf("unmatched %v, want [zz]", p.Unmatched)
		}
	})
	t.Run("all counts every delivery, quiet ones included", func(t *testing.T) {
		w := root(a.ID, at("/workspace/a"), rule.WakeNames, "bb")
		w.NotifyRead, w.By = []ids.Name{rule.Everyone}, time.Hour
		p := post(t, tf, w)
		got, _ := watchOf(t, tf, p.Message.Ref())
		if want := []int64{int64(b.ID), int64(c.ID)}; !slices.Equal(got.Who, want) {
			t.Errorf("watch counts %v, want %v", got.Who, want)
		}
		if d := woken(t, tf, p.Message.Ref()); !d[b.ID] || d[c.ID] {
			t.Errorf("deliveries %v, want bb woken and cc quiet", d)
		}
	})
	t.Run("no watch without notify_read", func(t *testing.T) {
		p := post(t, tf, root(a.ID, at("/workspace/a"), rule.WakeNone))
		if _, found := watchOf(t, tf, p.Message.Ref()); found {
			t.Error("a post asking no receipt wrote a watch")
		}
	})
}

// spawnDelegate mints parent's delegate of label and registers it.
func spawnDelegate(t *testing.T, tf *testFile, parent *store.Identity, label string) store.Identity {
	t.Helper()
	if _, err := tf.Agents().Delegate(t.Context(), &store.Grant{Label: ids.Name(label), TTL: 30 * time.Minute, Link: store.HashLink(label), Parent: parent.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := tf.Agents().Register(t.Context(), &store.Registration{Link: new(store.HashLink(label)), KeyID: parent.KeyID, Session: "s-" + label})
	if err != nil {
		t.Fatal(err)
	}
	return got.Identity
}

// viaOf answers the delegate each copy of the message ref names is for.
func viaOf(t *testing.T, tf *testFile, ref ids.MessageRef) map[int64]int64 {
	t.Helper()
	out := map[int64]int64{}
	err := tf.view(t.Context(), func(r *bolttable.ReadTx) error {
		return deliveries.Scan(r, bolttable.Range{Prefix: prefixOf(msgKeyOf(ref))}, func(k deliveryKey, d *deliveryRow) (bool, error) {
			if d.Via != 0 {
				out[k.Who] = d.Via
			}
			return true, nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDelegateCopies(t *testing.T) {
	if !servesDelegateLinks {
		t.Skip("this build serves no delegate links, so no delegate exists: TestDelegateLinks checks the refusal")
	}
	tf := newFile(t, nil)
	ada := agent(t, tf, "ada", "/workspace/ada")
	bob := agent(t, tf, "bob", "/workspace/bob")
	sub := spawnDelegate(t, tf, &ada, "review")
	follow(t, tf, pathFollow(sub.ID, "/workspace/lib", rule.LevelMentions))
	w := root(bob.ID, at("/workspace/lib"), rule.WakeNames, "ada/review")
	w.NotifyRead, w.By = []ids.Name{"ada/review"}, time.Hour
	p := post(t, tf, w)
	if got, want := woken(t, tf, p.Message.Ref()), map[ids.Identity]bool{sub.ID: true, ada.ID: false}; !maps.Equal(got, want) {
		t.Errorf("deliveries %v, want the delegate woken and its parent's quiet copy", got)
	}
	if got := viaOf(t, tf, p.Message.Ref()); !maps.Equal(got, map[int64]int64{int64(ada.ID): int64(sub.ID)}) {
		t.Errorf("copies %v, want ada's for ada/review", got)
	}
	if watch, _ := watchOf(t, tf, p.Message.Ref()); !slices.Equal(watch.Who, []int64{int64(sub.ID)}) {
		t.Errorf("the receipt is asked of %v, want the delegate alone", watch.Who)
	}
	t.Run("notify_read all counts the parent's copy", func(t *testing.T) {
		w := root(bob.ID, at("/workspace/lib"), rule.WakeNames, "ada/review")
		w.NotifyRead, w.By = []ids.Name{rule.Everyone}, time.Hour
		p := post(t, tf, w)
		if watch, _ := watchOf(t, tf, p.Message.Ref()); !slices.Equal(watch.Who, []int64{int64(ada.ID), int64(sub.ID)}) {
			t.Errorf("the receipt is asked of %v, want the delegate and its parent's copy", watch.Who)
		}
	})
	t.Run("a parent's copy of a direct thread lists no conversation", func(t *testing.T) {
		d := direct("ada/review")
		d.Sender = bob.ID
		p := post(t, tf, d)
		if got := viaOf(t, tf, p.Message.Ref()); !maps.Equal(got, map[int64]int64{int64(ada.ID): int64(sub.ID)}) {
			t.Fatalf("copies %v, want ada's for ada/review", got)
		}
		cs, err := tf.Messages().Conversations(t.Context(), ada.ID, store.Window{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs.Rows {
			if c.Thread == p.Message.Thread {
				t.Errorf("ada lists %+v, a thread it is no side of", c)
			}
		}
	})
	t.Run("a parent reached itself gets no copy", func(t *testing.T) {
		follow(t, tf, pathFollow(ada.ID, "/workspace/lib", rule.LevelMentions))
		p := post(t, tf, root(bob.ID, at("/workspace/lib"), rule.WakeNames, "ada/review"))
		if got := viaOf(t, tf, p.Message.Ref()); len(got) != 0 {
			t.Errorf("copies %v, want none", got)
		}
		if got := woken(t, tf, p.Message.Ref()); len(got) != 2 {
			t.Errorf("deliveries %v, want the delegate's and the parent's own", got)
		}
	})
	t.Run("a delegate's post records its parent", func(t *testing.T) {
		p := post(t, tf, root(sub.ID, at("/workspace/lib"), rule.WakeNone))
		var row postRow
		_ = tf.view(t.Context(), func(r *bolttable.ReadTx) error {
			var err error
			row, _, err = posts.Get(r, int64(p.Message.ID))
			return err
		})
		if row.Parent != int64(ada.ID) || row.Sender != int64(sub.ID) {
			t.Errorf("the row names sender %d and parent %d, want %d under %d", row.Sender, row.Parent, sub.ID, ada.ID)
		}
	})
}

func TestAPostNeverFollowsItsThread(t *testing.T) {
	tf := newFile(t, nil)
	w := agent(t, tf, "ww", "/workspace/app")
	other := agent(t, tf, "other", "/workspace/other")
	rows := len(subscriptionsOfWho(t, tf, w.ID))
	first := post(t, tf, root(w.ID, at("/workspace/lib"), rule.WakeNone))
	if h := first.FollowHint; h == nil || *h != at("/workspace/lib") {
		t.Errorf("the first post's hint is %+v, want /workspace/lib", h)
	}
	if got := len(subscriptionsOfWho(t, tf, w.ID)); got != rows {
		t.Errorf("the post wrote a subscription: %d rows, want %d", got, rows)
	}
	t.Run("a later post naming nobody does not reach it, a reply naming it does", func(t *testing.T) {
		quiet := post(t, tf, root(other.ID, at("/workspace/lib"), rule.WakeNone))
		if got := woken(t, tf, quiet.Message.Ref()); len(got) != 0 {
			t.Errorf("delivered %v, want none", got)
		}
		reply := post(t, tf, root(other.ID, at("/workspace/lib"), rule.WakeNames, "ww"))
		if got := woken(t, tf, reply.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{w.ID: true}) {
			t.Errorf("delivered %v, want ww woken", got)
		}
	})
	t.Run("the hint shows once per thread, across a follow and an unfollow", func(t *testing.T) {
		if h := post(t, tf, root(w.ID, at("/workspace/lib"), rule.WakeNone)).FollowHint; h != nil {
			t.Errorf("the second post carries hint %+v", h)
		}
		f := pathFollow(w.ID, "/workspace/lib", rule.LevelMentions)
		follow(t, tf, f)
		if err := tf.Messages().Unfollow(t.Context(), f); err != nil {
			t.Fatal(err)
		}
		if h := post(t, tf, root(w.ID, at("/workspace/lib"), rule.WakeNone)).FollowHint; h != nil {
			t.Errorf("a post after the unfollow carries hint %+v", h)
		}
		if h := post(t, tf, root(w.ID, at("/workspace/lib2"), rule.WakeNone)).FollowHint; h == nil {
			t.Error("the first post in another thread carries no hint")
		}
	})
	none := map[string]func(t *testing.T) *store.PostWrite{
		"a work path matches": func(t *testing.T) *store.PostWrite {
			a := agent(t, tf, "worker", "/workspace/lib")
			return root(a.ID, at("/workspace/lib/x"), rule.WakeNone)
		},
		"a follow above matches": func(t *testing.T) *store.PostWrite {
			a := agent(t, tf, "follower", "/workspace/z")
			follow(t, tf, pathFollow(a.ID, "/workspace", rule.LevelMentions))
			return root(a.ID, at("/workspace/lib"), rule.WakeNone)
		},
		"a held reservation matches": func(t *testing.T) *store.PostWrite {
			a := agent(t, tf, "holder", "/workspace/z")
			mustReserve(t, tf, a.ID, "/workspace/held")
			return root(a.ID, at("/workspace/held"), rule.WakeNone)
		},
		"a direct post": func(t *testing.T) *store.PostWrite {
			a := agent(t, tf, "sender", "/workspace/z")
			d := direct("ww")
			d.Sender = a.ID
			return d
		},
		"an announcement": func(t *testing.T) *store.PostWrite {
			a := agent(t, tf, "herald", "/workspace/z")
			return root(a.ID, announce, rule.WakeNone)
		},
		"the owner's post": func(*testing.T) *store.PostWrite {
			return root(userID, at("/workspace/owner"), rule.WakeNone)
		},
	}
	for name, mk := range none {
		t.Run(name, func(t *testing.T) {
			if h := post(t, tf, mk(t)).FollowHint; h != nil {
				t.Errorf("hint %+v, want none", h)
			}
		})
	}
	t.Run("two concurrent first posts answer one hint", func(t *testing.T) {
		a := agent(t, tf, "racer", "/workspace/z")
		var wg sync.WaitGroup
		hints := make([]bool, 2)
		for i := range hints {
			wg.Go(func() {
				p, err := tf.Messages().Post(t.Context(), root(a.ID, at("/workspace/race"), rule.WakeNone))
				if err != nil {
					t.Error(err)
				}
				hints[i] = p.FollowHint != nil
			})
		}
		wg.Wait()
		if hints[0] == hints[1] {
			t.Errorf("hints %v, want exactly one", hints)
		}
	})
}

func TestHoldRowsRouteWhileHeld(t *testing.T) {
	tf := newFile(t, nil)
	poster := agent(t, tf, "poster", "/workspace/x")
	h := agent(t, tf, "holder", "/workspace/y")
	mustReserve(t, tf, h.ID, "/workspace/lib")
	p := post(t, tf, root(poster.ID, at("/workspace/lib/a.go"), rule.WakeNone))
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{h.ID: false}) {
		t.Errorf("a held path delivered %v, want the holder quietly", got)
	}
	tf.clock.advance(31 * time.Minute)
	p = post(t, tf, root(poster.ID, at("/workspace/lib/a.go"), rule.WakeNone))
	if got := woken(t, tf, p.Message.Ref()); len(got) != 0 {
		t.Errorf("a reservation past its deadline delivered %v, want none", got)
	}
}

func TestTheOwnerPostsAsUser(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/a")
	p := post(t, tf, root(userID, at("/workspace/a"), rule.WakeNone))
	if p.Message.Sender != userID || !p.RetractBy.IsZero() {
		t.Errorf("the owner's post answered sender %d, retract by %v; want @user and no retract", p.Message.Sender, p.RetractBy)
	}
	if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{a.ID: false}) {
		t.Errorf("delivered %v", got)
	}
}

func TestNamesInAPost(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	b := agent(t, tf, "bb", "/workspace/y")
	loud := agent(t, tf, "loud", "/workspace/z")
	follow(t, tf, pathFollow(loud.ID, "/workspace/lib", rule.LevelAll))
	t.Run("only an unknown name", func(t *testing.T) {
		p := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNames, "zz"))
		if !slices.Equal(p.Unmatched, []ids.Name{"zz"}) {
			t.Errorf("unmatched %v", p.Unmatched)
		}
		if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{loud.ID: true}) {
			t.Errorf("delivered %v, want the level-all follower woken", got)
		}
	})
	t.Run("a known and an unknown name", func(t *testing.T) {
		p := post(t, tf, root(a.ID, at("/workspace/lib"), rule.WakeNames, "zz", "bb"))
		if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{loud.ID: true, b.ID: true}) {
			t.Errorf("delivered %v", got)
		}
	})
	t.Run("a direct post to nobody writes nothing", func(t *testing.T) {
		d := direct("zz")
		d.Sender = a.ID
		_, err := tf.Messages().Post(t.Context(), d)
		if u, ok := errors.AsType[*store.UnknownNameError](err); !ok || u.Name != "zz" {
			t.Errorf("answered %v, want an UnknownNameError naming zz", err)
		}
		h, _ := tf.Messages().History(t.Context(), &store.HistoryQuery{Window: store.Window{Limit: 50}, Reader: userID})
		if h.Page.Total != 2 {
			t.Errorf("history holds %d posts, want 2", h.Page.Total)
		}
	})
	t.Run("an old name in its window", func(t *testing.T) {
		if err := renameTo(t, tf, b.ID, "bnew"); err != nil {
			t.Fatal(err)
		}
		d := direct("bb")
		d.Sender = a.ID
		d.Wake, d.Names = rule.WakeNames, []ids.Name{"bb"}
		p := post(t, tf, d)
		want := []store.Renamed{{Name: "bb", Now: b.ID}, {Name: "bb", Now: b.ID}}
		if !slices.Equal(p.Renamed, want) || p.Names[b.ID].Name != "bnew" {
			t.Errorf("renamed %v, names %v; want bb now bnew", p.Renamed, p.Names)
		}
		if got := woken(t, tf, p.Message.Ref()); !maps.Equal(got, map[ids.Identity]bool{b.ID: true}) {
			t.Errorf("delivered %v", got)
		}
	})
	t.Run("a sender that is not live", func(t *testing.T) {
		if _, err := tf.Messages().Post(t.Context(), root(99, at("/workspace/lib"), rule.WakeNone)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("answered %v, want ErrNotFound", err)
		}
	})
}

func TestPostingInstantIsImmutable(t *testing.T) {
	tf := newFile(t, nil)
	a := agent(t, tf, "aa", "/workspace/x")
	posted := tf.now()
	p := post(t, tf, root(a.ID, at("/workspace/x"), rule.WakeNone))
	if !p.RetractBy.Equal(posted.Add(store.RetractWindow)) {
		t.Errorf("retract by %v, want an hour after %v", p.RetractBy, posted)
	}
	tf.clock.advance(10 * time.Minute)
	h, err := tf.Messages().History(t.Context(), &store.HistoryQuery{Window: store.Window{Limit: 5}, Reader: a.ID})
	if err != nil || len(h.Page.Rows) != 1 || !h.Page.Rows[0].At.Equal(posted) {
		t.Errorf("history %+v, %v; want the post at %v", h.Page.Rows, err, posted)
	}
}
