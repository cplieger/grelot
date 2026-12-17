package rule

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

const (
	w3      int64 = 3
	w4      int64 = 4
	release int64 = 5
	author  int64 = 6
	named   int64 = 7
	sender  int64 = 9
)

func pathRow(who int64, p string, l Level, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: TargetPath, Key: p}, Level: l, Reason: r}
}

func threadRow(who int64, id string, l Level, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: TargetThread, Key: id}, Level: l, Reason: r}
}

// rootRow is a follow of a task or a post, which carries no level.
func rootRow(who int64, k TargetKind, key string, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: k, Key: key}, Reason: r}
}

func pathRoot(wake Wake, names ...int64) Post {
	return Post{Kind: ThreadPath, About: AboutNone, Sender: sender, Thread: "pth", Path: "/workspace/app/x", Wake: wake, Names: names}
}

// opening is the server root a write that opens one task posts.
func opening() Post {
	return Post{Kind: ThreadPath, About: AboutNone, Server: true, Status: StatusOpened, Opens: 1, Sender: sender, Thread: "pth", Path: "/workspace/app/x", Wake: WakeAll}
}

// comment is an agent's comment on root key of kind about, by sender, in
// the root's path thread.
func comment(about AboutKind, key string, wake Wake, names ...int64) Post {
	return Post{Kind: ThreadPath, About: about, Root: key, Author: author, Sender: sender, Thread: "pth", Path: "/workspace/app/x", Wake: wake, Names: names}
}

// taskStatus is a server status post about T88, whose owner is author.
func taskStatus(st Status, wake Wake, names ...int64) Post {
	p := comment(AboutTask, "88", wake, names...)
	p.Server, p.Status = true, st
	return p
}

func pollStatus(st Status) Post {
	p := comment(AboutPoll, "10560", WakeNone)
	p.Server, p.Status, p.Sender = true, st, 0
	return p
}

// rootKindOf is the follow kind that matches a comment about a.
func rootKindOf(a AboutKind) TargetKind {
	if a == AboutTask {
		return TargetTask
	}
	return TargetPost
}

func deliveries(t *testing.T, p Post, subs []Subscription) map[int64]bool {
	t.Helper()
	got, err := Audience(&p, subs)
	if err != nil {
		t.Fatalf("Audience: %v", err)
	}
	out := map[int64]bool{}
	for _, d := range got {
		if _, dup := out[d.Who]; dup {
			t.Fatalf("two deliveries to %d in %+v", d.Who, got)
		}
		out[d.Who] = d.Woken
	}
	return out
}

func checkDeliveries(t *testing.T, got, want map[int64]bool) {
	t.Helper()
	for who, woken := range want {
		g, in := got[who]
		switch {
		case !in:
			t.Errorf("%d gets no delivery; want one, woken %v", who, woken)
		case g != woken:
			t.Errorf("%d woken = %v; want %v", who, g, woken)
		}
	}
	for who := range got {
		if _, in := want[who]; !in {
			t.Errorf("%d gets a delivery; want none", who)
		}
	}
}

// A root reaches its path's rows at or above it and its thread's rows, by
// their levels, never a task's or a post's follow.
func TestAudience_roots(t *testing.T) {
	for _, tc := range []struct {
		name string
		post Post
		subs []Subscription
		want map[int64]bool
	}{
		{
			name: "a path post matches its path and above, never below",
			post: Post{Kind: ThreadPath, About: AboutNone, Sender: sender, Thread: "pth", Path: "/workspace/app/lib", Wake: WakeAll},
			subs: []Subscription{
				pathRow(w1, "/", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelMentions, ReasonWork),
				pathRow(w3, "/workspace/app/lib/deep", LevelMentions, ReasonWork),
				pathRow(w4, "/workspace/application", LevelMentions, ReasonWork),
			},
			want: map[int64]bool{w1: true, w2: true},
		},
		{
			name: "a root never matches a task or post follow",
			post: pathRoot(WakeAll),
			subs: []Subscription{
				rootRow(w1, TargetTask, "88", ReasonFollow),
				rootRow(w2, TargetPost, "10552", ReasonFollow),
				rootRow(w3, TargetTask, "88", ReasonWait),
			},
			want: map[int64]bool{},
		},
		{
			name: "a thread post matches the thread's rows only",
			post: Post{Kind: ThreadAnnounce, About: AboutNone, Sender: sender, Thread: "announce", Wake: WakeNone},
			subs: []Subscription{
				threadRow(w1, "announce", LevelMentions, ReasonFollow),
				threadRow(w2, "announce", LevelAll, ReasonFollow),
				threadRow(w3, "cards", LevelAll, ReasonFollow),
				pathRow(w4, "/", LevelAll, ReasonFollow),
			},
			want: map[int64]bool{w1: false, w2: true},
		},
		{
			name: "wake none still wakes an all subscriber",
			post: pathRoot(WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelTasks, ReasonFollow),
				pathRow(w3, "/workspace/app", LevelMentions, ReasonFollow),
			},
			want: map[int64]bool{w1: true, w2: false, w3: false},
		},
		{
			name: "names wake only the named",
			post: pathRoot(WakeNames, w2),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w3, "/workspace/app", LevelTasks, ReasonFollow),
			},
			want: map[int64]bool{w1: false, w2: true, w3: false},
		},
		{
			name: "all wakes every subscriber",
			post: pathRoot(WakeAll),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelTasks, ReasonHold),
			},
			want: map[int64]bool{w1: true, w2: true},
		},
		{
			name: "the most specific path's level wins",
			post: pathRoot(WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace", LevelAll, ReasonFollow),
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelAll, ReasonFollow),
			},
			want: map[int64]bool{w1: false, w2: true},
		},
		{
			name: "an announcement reaches every member, waking by its rows",
			post: Post{Kind: ThreadAnnounce, About: AboutNone, Sender: sender, Thread: "announce", Wake: WakeNone, Members: []int64{sender, w1, w2, w3}},
			subs: []Subscription{threadRow(w2, "announce", LevelAll, ReasonFollow)},
			want: map[int64]bool{w1: false, w2: true, w3: false},
		},
		{
			name: "an announcement to all wakes every member",
			post: Post{Kind: ThreadAnnounce, About: AboutNone, Sender: sender, Thread: "announce", Wake: WakeAll, Members: []int64{w1, w2}},
			want: map[int64]bool{w1: true, w2: true},
		},
		{
			name: "a thread's rows take the highest level",
			post: Post{Kind: ThreadAnnounce, About: AboutNone, Sender: sender, Thread: "announce", Wake: WakeNone},
			subs: []Subscription{
				threadRow(w1, "announce", LevelAll, ReasonFollow),
				threadRow(w1, "announce", LevelMentions, ReasonFollow),
			},
			want: map[int64]bool{w1: true},
		},
		{
			name: "rows at one target take the highest level",
			post: pathRoot(WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonWork),
				pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
			},
			want: map[int64]bool{w1: true},
		},
		{
			name: "a direct post wakes its recipient",
			post: Post{Kind: ThreadDirect, About: AboutNone, Sender: sender, Thread: "d:2:9", Direct: w2, Wake: WakeNone},
			subs: []Subscription{threadRow(sender, "d:2:9", LevelMentions, ReasonFollow)},
			want: map[int64]bool{w2: true},
		},
		{
			name: "the sender gets no delivery, even named",
			post: pathRoot(WakeNames, sender, w1),
			subs: []Subscription{pathRow(sender, "/workspace/app", LevelAll, ReasonFollow)},
			want: map[int64]bool{w1: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDeliveries(t, deliveries(t, tc.post, tc.subs), tc.want)
		})
	}
}

// A task's opening post reaches the home path's rows and its thread's rows
// and wakes every one of them but the actor.
func TestAudience_openingPost(t *testing.T) {
	subs := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
		pathRow(w2, "/workspace/app/x", LevelTasks, ReasonWork),
		pathRow(w3, "/workspace/app/x", LevelMentions, ReasonHold),
		threadRow(w4, "pth", LevelMentions, ReasonFollow),
		pathRow(sender, "/workspace/app", LevelMentions, ReasonWork),
		pathRow(release, "/workspace/lib", LevelAll, ReasonFollow),
		rootRow(named, TargetTask, "88", ReasonFollow),
	}
	checkDeliveries(t, deliveries(t, opening(), subs), map[int64]bool{w1: true, w2: true, w3: true, w4: true})
	t.Run("a promotion", func(t *testing.T) {
		p := opening()
		p.Status = StatusPromoted
		checkDeliveries(t, deliveries(t, p, subs), map[int64]bool{w1: true, w2: true, w3: true, w4: true})
	})
}

// An agent's comment, on any root kind, reaches the root's author, the
// root's follows and its named agents, waking them all; a ballot wakes no
// one. Path and thread rows never receive it.
func TestAudience_agentComments(t *testing.T) {
	for _, about := range []AboutKind{AboutTask, AboutPost, AboutPoll} {
		t.Run(string(about), func(t *testing.T) {
			k := rootKindOf(about)
			other := TargetPost
			if k == TargetPost {
				other = TargetTask
			}
			subs := []Subscription{
				rootRow(w1, k, "88", ReasonFollow),
				rootRow(w2, k, "89", ReasonFollow),
				rootRow(w3, other, "88", ReasonFollow),
				pathRow(w4, "/workspace/app", LevelAll, ReasonFollow),
				threadRow(release, "pth", LevelAll, ReasonFollow),
			}
			if k == TargetTask {
				subs = append(subs, rootRow(named, TargetTask, "88", ReasonWait))
			}
			if about == AboutPoll {
				checkDeliveries(t, deliveries(t, comment(about, "88", WakeNone), subs), map[int64]bool{author: false, w1: false})
				return
			}
			checkDeliveries(t, deliveries(t, comment(about, "88", WakeNone), subs), map[int64]bool{author: true, w1: true})
			checkDeliveries(t, deliveries(t, comment(about, "88", WakeNames, w2), subs), map[int64]bool{author: true, w1: true, w2: true})
		})
	}
	t.Run("a comment by the root's author", func(t *testing.T) {
		p := comment(AboutPost, "10552", WakeNames, named)
		p.Author = sender
		subs := []Subscription{rootRow(w1, TargetPost, "10552", ReasonFollow)}
		checkDeliveries(t, deliveries(t, p, subs), map[int64]bool{w1: true, named: true})
	})
	t.Run("a root with no author", func(t *testing.T) {
		p := comment(AboutPost, "10552", WakeNone)
		p.Author = 0
		checkDeliveries(t, deliveries(t, p, nil), map[int64]bool{})
	})
	t.Run("a ballot naming anyone is a bad call", func(t *testing.T) {
		for _, p := range []Post{comment(AboutPoll, "10560", WakeNames, named), comment(AboutPoll, "10560", WakeAll)} {
			if _, err := Audience(&p, nil); !errors.Is(err, ErrBadCall) {
				t.Errorf("ballot with wake %s: err = %v; want ErrBadCall", p.Wake, err)
			}
		}
	})
}

// A server comment reaches the targets it names, the root's author and
// follows, the wait rows on done or dropped and, about a task, the path
// rows whose level wakes on its kind; drafted and started reach the owner
// and follows quietly.
func TestAudience_serverComments(t *testing.T) {
	subs := []Subscription{
		rootRow(w1, TargetTask, "88", ReasonFollow),
		pathRow(w2, "/workspace/app", LevelTasks, ReasonFollow),
		pathRow(w3, "/workspace", LevelAll, ReasonFollow),
		pathRow(w4, "/workspace/app", LevelMentions, ReasonWork),
		rootRow(release, TargetTask, "88", ReasonWait),
		threadRow(named, "pth", LevelAll, ReasonFollow),
		pathRow(sender, "/workspace/lib", LevelAll, ReasonFollow),
	}
	for _, tc := range []struct {
		want map[int64]bool
		name string
		post Post
	}{
		{name: "ready", post: taskStatus(StatusReady, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true}},
		{name: "taken", post: taskStatus(StatusTaken, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true}},
		{name: "unowned", post: taskStatus(StatusUnowned, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true}},
		{name: "drafted", post: taskStatus(StatusDrafted, WakeNone), want: map[int64]bool{author: false, w1: false, w3: true}},
		{name: "started", post: taskStatus(StatusStarted, WakeNone), want: map[int64]bool{author: false, w1: false, w3: true}},
		{name: "done", post: taskStatus(StatusDone, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true, release: true}},
		{name: "dropped", post: taskStatus(StatusDropped, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true, release: true}},
		{name: "given to its new owner", post: taskStatus(StatusGiven, WakeNames, w4), want: map[int64]bool{author: true, w1: true, w2: true, w3: true, w4: true}},
		{name: "draft_due naming a follower", post: taskStatus(StatusDraftDue, WakeNames, w4), want: map[int64]bool{author: true, w1: true, w2: true, w3: true, w4: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDeliveries(t, deliveries(t, tc.post, subs), tc.want)
		})
	}

	polls := []Subscription{
		rootRow(w1, TargetPost, "10560", ReasonFollow),
		pathRow(w2, "/workspace/app", LevelAll, ReasonFollow),
		threadRow(w3, "pth", LevelAll, ReasonFollow),
	}
	t.Run("poll_reached", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, pollStatus(StatusPollReached), polls), map[int64]bool{author: true})
	})
	t.Run("poll_closed", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, pollStatus(StatusPollClosed), polls), map[int64]bool{author: true, w1: true})
	})
	t.Run("a quiet status post naming anyone is a bad call", func(t *testing.T) {
		for _, st := range []Status{StatusDrafted, StatusStarted} {
			for _, p := range []Post{taskStatus(st, WakeAll), taskStatus(st, WakeNames, w1)} {
				if _, err := Audience(&p, subs); !errors.Is(err, ErrBadCall) {
					t.Errorf("%s with wake %s: err = %v; want ErrBadCall", st, p.Wake, err)
				}
			}
		}
	})
}

// An identity reached two ways gets one delivery, woken when either way
// wakes it.
func TestAudience_matchedTwice(t *testing.T) {
	t.Run("the author named", func(t *testing.T) {
		got, err := Audience(new(comment(AboutPost, "10552", WakeNames, author, author)), []Subscription{rootRow(author, TargetPost, "10552", ReasonFollow)})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != (Delivery{Who: author, Woken: true}) {
			t.Errorf("deliveries = %+v; want one woken delivery to %d", got, author)
		}
	})
	t.Run("a root follower that follows the path at all", func(t *testing.T) {
		subs := []Subscription{rootRow(w1, TargetPost, "10552", ReasonFollow), pathRow(w1, "/workspace/app", LevelAll, ReasonFollow)}
		checkDeliveries(t, deliveries(t, comment(AboutPost, "10552", WakeNone), subs), map[int64]bool{author: true, w1: true})
		checkDeliveries(t, deliveries(t, comment(AboutPost, "10552", WakeNone), subs[1:]), map[int64]bool{author: true})
	})
	t.Run("a quiet follower on a path row at all", func(t *testing.T) {
		subs := []Subscription{rootRow(w1, TargetTask, "88", ReasonFollow), pathRow(w1, "/workspace", LevelAll, ReasonFollow)}
		checkDeliveries(t, deliveries(t, taskStatus(StatusStarted, WakeNone), subs), map[int64]bool{author: false, w1: true})
	})
	t.Run("a waiter that follows the task", func(t *testing.T) {
		subs := []Subscription{rootRow(w1, TargetTask, "88", ReasonWait), rootRow(w1, TargetTask, "88", ReasonFollow)}
		checkDeliveries(t, deliveries(t, taskStatus(StatusStarted, WakeNone), subs), map[int64]bool{author: false, w1: false})
		checkDeliveries(t, deliveries(t, taskStatus(StatusDone, WakeNone), subs), map[int64]bool{author: true, w1: true})
	})
}

func TestAudience_sortedByRecipient(t *testing.T) {
	subs := []Subscription{
		pathRow(w4, "/workspace", LevelMentions, ReasonFollow),
		pathRow(w1, "/workspace", LevelMentions, ReasonFollow),
		pathRow(w3, "/workspace", LevelMentions, ReasonFollow),
	}
	got, err := Audience(new(pathRoot(WakeNames, w2)), subs)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(got))
	for _, d := range got {
		ids = append(ids, d.Who)
	}
	if want := []int64{w1, w2, w3, w4}; !slices.Equal(ids, want) {
		t.Errorf("recipients = %v; want %v", ids, want)
	}
}

// TestAudience_sameRowsAnyOrder checks the answer over every order of one
// identity's equally specific work and follow rows, a broader follow, the
// task's follow and wait rows and a thread row.
func TestAudience_sameRowsAnyOrder(t *testing.T) {
	rows := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonWork),
		pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
		rootRow(w1, TargetTask, "88", ReasonWait),
		pathRow(w2, "/workspace", LevelAll, ReasonFollow),
		pathRow(w2, "/workspace/app", LevelMentions, ReasonWork),
		rootRow(w2, TargetTask, "88", ReasonFollow),
		rootRow(w3, TargetTask, "88", ReasonWait),
		threadRow(w3, "pth", LevelTasks, ReasonFollow),
	}
	for _, tc := range []struct {
		want map[int64]bool
		name string
		post Post
	}{
		{name: "started", post: taskStatus(StatusStarted, WakeNone), want: map[int64]bool{author: false, w1: true, w2: false}},
		{name: "ready", post: taskStatus(StatusReady, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true}},
		{name: "done", post: taskStatus(StatusDone, WakeNone), want: map[int64]bool{author: true, w1: true, w2: true, w3: true}},
		{name: "an agent comment naming the waiter", post: comment(AboutTask, "88", WakeNames, w3), want: map[int64]bool{author: true, w2: true, w3: true}},
		{name: "a root", post: pathRoot(WakeNone), want: map[int64]bool{w1: true, w2: false, w3: false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachOrder(slices.Clone(rows), func(order []Subscription) {
				got := deliveries(t, tc.post, order)
				if !maps.Equal(got, tc.want) {
					t.Fatalf("rows %+v:\ndeliveries %v; want %v", order, got, tc.want)
				}
			})
		})
	}
}

// eachOrder calls f with every permutation of s, by Heap's algorithm.
func eachOrder(s []Subscription, f func([]Subscription)) {
	var walk func(k int)
	walk = func(k int) {
		if k <= 1 {
			f(s)
			return
		}
		for i := range k - 1 {
			walk(k - 1)
			if k%2 == 0 {
				s[i], s[k-1] = s[k-1], s[i]
			} else {
				s[0], s[k-1] = s[k-1], s[0]
			}
		}
		walk(k - 1)
	}
	walk(len(s))
}

func TestAudience_badCalls(t *testing.T) {
	good := Post{Kind: ThreadPath, About: AboutNone, Sender: sender, Thread: "pth", Path: "/workspace", Wake: WakeNone}
	row := pathRow(w1, "/workspace", LevelMentions, ReasonFollow)
	for _, tc := range []struct {
		name string
		edit func(*Post)
		row  func(*Subscription)
	}{
		{name: "no sender", edit: func(p *Post) { p.Sender = 0 }},
		{name: "unknown kind", edit: func(p *Post) { p.Kind = "letter" }},
		{name: "the task thread kind", edit: func(p *Post) { p.Kind = "task" }},
		{name: "path post without a path", edit: func(p *Post) { p.Path = "" }},
		{name: "thread post without a thread", edit: func(p *Post) { p.Kind = ThreadCards; p.Path, p.Thread = "", "" }},
		{name: "direct post without a recipient", edit: func(p *Post) { p.Kind = ThreadDirect; p.Thread = "d" }},
		{name: "unknown wake", edit: func(p *Post) { p.Wake = "some" }},
		{name: "members off an announcement", edit: func(p *Post) { p.Members = []int64{w1} }},
		{name: "names without wake names", edit: func(p *Post) { p.Names = []int64{w1} }},
		{name: "path post without a thread", edit: func(p *Post) { p.Thread = "" }},
		{name: "no about", edit: func(p *Post) { p.About = "" }},
		{name: "unknown about", edit: func(p *Post) { p.About = "card" }},
		{name: "a root with a root", edit: func(p *Post) { p.Root = "88" }},
		{name: "a root with an author", edit: func(p *Post) { p.Author = author }},
		{name: "a comment with no root", edit: func(p *Post) { *p = comment(AboutPost, "", WakeNone) }},
		{name: "a comment in a direct thread", edit: func(p *Post) {
			*p = comment(AboutPost, "10552", WakeNone)
			p.Kind, p.Path, p.Direct = ThreadDirect, "", w1
		}},
		{name: "an agent comment with wake all", edit: func(p *Post) { *p = comment(AboutTask, "88", WakeAll) }},
		{name: "a status on an agent's post", edit: func(p *Post) { p.Status = StatusReady }},
		{name: "a server post with no status", edit: func(p *Post) { p.Server = true }},
		{name: "a task status on a root", edit: func(p *Post) { p.Server, p.Status = true, StatusReady }},
		{name: "a task status about a poll", edit: func(p *Post) { *p = pollStatus(StatusReady) }},
		{name: "a task status about a post", edit: func(p *Post) { *p = taskStatus(StatusReady, WakeNone); p.About = AboutPost }},
		{name: "a poll status about a task", edit: func(p *Post) { *p = taskStatus(StatusPollClosed, WakeNone) }},
		{name: "an opening comment", edit: func(p *Post) { *p = taskStatus(StatusOpened, WakeAll); p.Opens = 1 }},
		{name: "an opening post that opens nothing", edit: func(p *Post) { *p = opening(); p.Opens = 0 }},
		{name: "an opening post that wakes no one", edit: func(p *Post) { *p = opening(); p.Wake = WakeNone }},
		{name: "an opening post outside a path thread", edit: func(p *Post) { *p = opening(); p.Kind, p.Path = ThreadAnnounce, "" }},
		{name: "a status comment that opens tasks", edit: func(p *Post) { *p = taskStatus(StatusReady, WakeNone); p.Opens = 1 }},
		{name: "unknown status", edit: func(p *Post) { *p = taskStatus("moved", WakeNone) }},
		{name: "unknown level", row: func(s *Subscription) { s.Level = "loud" }},
		{name: "no level on a path row", row: func(s *Subscription) { s.Level = "" }},
		{name: "a level on a task row", row: func(s *Subscription) { *s = rootRow(w1, TargetTask, "88", ReasonFollow); s.Level = LevelAll }},
		{name: "a level on a post row", row: func(s *Subscription) { *s = rootRow(w1, TargetPost, "8", ReasonFollow); s.Level = LevelMentions }},
		{name: "unknown target kind", row: func(s *Subscription) { s.Target.Kind = "repo" }},
		{name: "unknown reason", row: func(s *Subscription) { s.Reason = "like" }},
		{name: "the cut poster reason", row: func(s *Subscription) { s.Reason = "poster" }},
		{name: "a row with no target key", row: func(s *Subscription) { s.Target.Key = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, r := good, row
			if tc.edit != nil {
				tc.edit(&p)
			}
			if tc.row != nil {
				tc.row(&r)
			}
			if _, err := Audience(&p, []Subscription{r}); !errors.Is(err, ErrBadCall) {
				t.Errorf("err = %v; want ErrBadCall", err)
			}
		})
	}
	for _, p := range []Post{good, opening(), taskStatus(StatusReady, WakeNone), pollStatus(StatusPollClosed), comment(AboutPoll, "10560", WakeNone)} {
		if _, err := Audience(&p, []Subscription{row, rootRow(w2, TargetPost, "10560", ReasonFollow)}); err != nil {
			t.Errorf("good call %+v: %v", p, err)
		}
	}
}

func TestStatus_Quiet(t *testing.T) {
	for _, v := range Status("").Values() {
		st := Status(v)
		if want := st == StatusDrafted || st == StatusStarted; st.Quiet() != want {
			t.Errorf("%s.Quiet() = %v; want %v", st, st.Quiet(), want)
		}
	}
}

// TestAudience_namesThatAllMiss is the no-names case: an unmatched name
// adds no wake target and matching subscriptions keep their levels. The
// post's answer, not the audience, reports the unmatched names.
func TestAudience_namesThatAllMiss(t *testing.T) {
	subs := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
		pathRow(w2, "/workspace/app", LevelAll, ReasonFollow),
		pathRow(w4, "/workspace/app", LevelTasks, ReasonFollow),
	}
	t.Run("an unknown name only", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, pathRoot(WakeNames), subs), map[int64]bool{w1: false, w2: true, w4: false})
	})
	t.Run("a known and an unknown name", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, pathRoot(WakeNames, w3), subs), map[int64]bool{w1: false, w2: true, w3: true, w4: false})
	})
	t.Run("a comment", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, comment(AboutTask, "88", WakeNames), subs), map[int64]bool{author: true})
	})
}

// TestAudience_threadRows checks that a thread row matches the roots of its
// own thread only, so it ends with its thread.
func TestAudience_threadRows(t *testing.T) {
	path := []Subscription{threadRow(w3, "pth", LevelMentions, ReasonFollow)}
	p := pathRoot(WakeAll)
	t.Run("the path thread's next post", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, p, path), map[int64]bool{w3: true})
	})
	t.Run("a post below the path", func(t *testing.T) {
		below := p
		below.Thread, below.Path = "pth-x", "/workspace/app/x/y"
		checkDeliveries(t, deliveries(t, below, path), map[int64]bool{})
	})
	t.Run("the path's recreated thread", func(t *testing.T) {
		again := p
		again.Thread = "pth2"
		checkDeliveries(t, deliveries(t, again, path), map[int64]bool{})
	})
	t.Run("a comment in the thread", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, comment(AboutPost, "10552", WakeNone), path), map[int64]bool{author: true})
	})
}

func TestThreadKindValues(t *testing.T) {
	got := ThreadKind("").Values()
	if want := []string{"path", "direct", "announce", "cards"}; !slices.Equal(got, want) {
		t.Fatalf("Values() = %q; want %q", got, want)
	}
}

func TestStatusValues(t *testing.T) {
	want := []string{"opened", "drafted", "promoted", "ready", "taken", "given", "started", "unowned", "draft_due", "done", "dropped", "poll_reached", "poll_closed"}
	if got := Status("").Values(); !slices.Equal(got, want) {
		t.Fatalf("Values() = %q; want %q", got, want)
	}
}

func TestAboutAndTargetKindValues(t *testing.T) {
	if got, want := AboutKind("").Values(), []string{"none", "task", "post", "poll"}; !slices.Equal(got, want) {
		t.Errorf("AboutKind Values() = %q; want %q", got, want)
	}
	if got, want := TargetKind("").Values(), []string{"path", "thread", "task", "post"}; !slices.Equal(got, want) {
		t.Errorf("TargetKind Values() = %q; want %q", got, want)
	}
}
