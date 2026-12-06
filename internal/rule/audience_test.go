package rule

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

const (
	w3      uint64 = 3
	w4      uint64 = 4
	release uint64 = 5
	sender  uint64 = 9
)

func pathRow(who uint64, p string, l Level, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: TargetPath, Key: p}, Level: l, Reason: r}
}

func taskRow(who uint64, id string, l Level, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: TargetTask, Key: id}, Level: l, Reason: r}
}

func threadRow(who uint64, id string, l Level, r Reason) Subscription {
	return Subscription{Who: who, Target: Target{Kind: TargetThread, Key: id}, Level: l, Reason: r}
}

func taskPost(st Status, wake Wake, names ...uint64) Post {
	return Post{Kind: ThreadTask, Sender: sender, Thread: "th88", Task: "T88", Path: "/workspace/app/x", Status: st, Wake: wake, Names: names}
}

func deliveries(t *testing.T, p Post, subs []Subscription, allowed func(uint64) bool) map[uint64]bool {
	t.Helper()
	got, err := Audience(&p, subs, allowed)
	if err != nil {
		t.Fatalf("Audience: %v", err)
	}
	out := map[uint64]bool{}
	for _, d := range got {
		if _, dup := out[d.Who]; dup {
			t.Fatalf("two deliveries to %d in %+v", d.Who, got)
		}
		out[d.Who] = d.Woken
	}
	return out
}

func checkDeliveries(t *testing.T, got, want map[uint64]bool) {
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

// TestAudience_quietAndReminderWakes is the rule half of design section 10
// "Reminder and quiet-post wakes".
func TestAudience_quietAndReminderWakes(t *testing.T) {
	subs := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
		pathRow(w2, "/workspace/app", LevelTasks, ReasonFollow),
		pathRow(w3, "/workspace/app", LevelAll, ReasonFollow),
	}
	for _, tc := range []struct {
		name string
		post Post
		want map[uint64]bool
	}{
		{name: "drafted wakes only all", post: taskPost(StatusDrafted, WakeNone), want: map[uint64]bool{w1: false, w2: false, w3: true}},
		{name: "started wakes only all", post: taskPost(StatusStarted, WakeNone), want: map[uint64]bool{w1: false, w2: false, w3: true}},
		{
			name: "draft_due wakes its named followers",
			post: taskPost(StatusDraftDue, WakeNames, w1, w2, w3),
			want: map[uint64]bool{w1: true, w2: true, w3: true},
		},
		{
			name: "draft_due leaves an unnamed mentions follower quiet",
			post: taskPost(StatusDraftDue, WakeNames, w2),
			want: map[uint64]bool{w1: false, w2: true, w3: true},
		},
		{name: "ready wakes tasks and all", post: taskPost(StatusReady, WakeNone), want: map[uint64]bool{w1: false, w2: true, w3: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDeliveries(t, deliveries(t, tc.post, subs, nil), tc.want)
		})
	}

	t.Run("a draft body quoting all wakes nobody by it", func(t *testing.T) {
		// The body is never read for names, so the post's wake choice stays none.
		got := deliveries(t, taskPost(StatusDrafted, WakeNone), subs[:2], nil)
		checkDeliveries(t, got, map[uint64]bool{w1: false, w2: false})
	})
	t.Run("a quiet status post naming anyone is a bad call", func(t *testing.T) {
		for _, st := range []Status{StatusDrafted, StatusStarted} {
			for _, p := range []Post{taskPost(st, WakeAll), taskPost(st, WakeNames, w1)} {
				if _, err := Audience(&p, subs, nil); !errors.Is(err, ErrBadCall) {
					t.Errorf("%s with wake %s: err = %v; want ErrBadCall", st, p.Wake, err)
				}
			}
		}
	})
	t.Run("one follower through two project paths and the task", func(t *testing.T) {
		twice := []Subscription{
			pathRow(w4, "/workspace", LevelMentions, ReasonFollow),
			pathRow(w4, "/workspace/app", LevelMentions, ReasonWork),
			taskRow(w4, "T88", LevelMentions, ReasonFollow),
		}
		got, err := Audience(new(taskPost(StatusDraftDue, WakeNames, w4, w4)), twice, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0] != (Delivery{Who: w4, Woken: true}) {
			t.Errorf("deliveries = %+v; want one woken delivery to %d", got, w4)
		}
	})
	t.Run("a wait subscriber alone wakes only on done or dropped", func(t *testing.T) {
		wait := []Subscription{taskRow(w4, "T88", LevelAll, ReasonWait)}
		for _, st := range []Status{StatusOpened, StatusDrafted, StatusPromoted, StatusReady, StatusTaken, StatusGiven, StatusStarted, StatusUnowned, StatusDone, StatusDropped} {
			wake := WakeNone
			if !st.Quiet() {
				wake = WakeAll
			}
			want := st == StatusDone || st == StatusDropped
			checkDeliveries(t, deliveries(t, taskPost(st, wake), wait, nil), map[uint64]bool{w4: want})
		}
		agentPost := Post{Kind: ThreadTask, Sender: sender, Thread: "th88", Task: "T88", Path: "/workspace/app/x", Wake: WakeAll}
		checkDeliveries(t, deliveries(t, agentPost, wait, nil), map[uint64]bool{w4: false})
	})
	t.Run("a tasks follower with a creator's follow on its planned task", func(t *testing.T) {
		// Design section 3.9 steps 4 and 5: the planner opened T88, so it
		// holds the creator's mentions follow beside its tasks follow.
		rows := []Subscription{
			pathRow(w4, "/workspace/app", LevelTasks, ReasonFollow),
			taskRow(w4, "T88", LevelMentions, ReasonFollow),
		}
		for st, want := range map[Status]bool{StatusReady: true, StatusDone: true, StatusStarted: false, StatusDrafted: false} {
			t.Run(string(st), func(t *testing.T) {
				checkDeliveries(t, deliveries(t, taskPost(st, WakeNone), rows, nil), map[uint64]bool{w4: want})
			})
		}
	})
	t.Run("a wait beside a follow keeps the follow's level", func(t *testing.T) {
		rows := []Subscription{
			taskRow(w4, "T88", LevelMentions, ReasonWait),
			pathRow(w4, "/workspace/app", LevelTasks, ReasonFollow),
		}
		checkDeliveries(t, deliveries(t, taskPost(StatusReady, WakeNone), rows, nil), map[uint64]bool{w4: true})
	})
}

// TestAudience_mentionOutsideOwnFolder is the rule half of design section 10
// "A mention outside one's own folder".
func TestAudience_mentionOutsideOwnFolder(t *testing.T) {
	subs := []Subscription{
		pathRow(sender, "/workspace/app", LevelMentions, ReasonWork),
		pathRow(release, "/workspace/app", LevelMentions, ReasonWork),
		pathRow(w1, "/workspace/lib", LevelAll, ReasonFollow),
		pathRow(w2, "/workspace/lib", LevelMentions, ReasonWork),
	}
	post := Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/lib", Wake: WakeNames, Names: []uint64{release}}
	checkDeliveries(t, deliveries(t, post, subs, nil), map[uint64]bool{release: true, w1: true, w2: false})

	t.Run("removing a follow keeps the owner and wait rows", func(t *testing.T) {
		rows := []Subscription{
			taskRow(w3, "T88", LevelMentions, ReasonOwner),
			taskRow(w4, "T88", LevelMentions, ReasonWait),
		}
		got := deliveries(t, taskPost(StatusDone, WakeNames, w3, w4), rows, nil)
		checkDeliveries(t, got, map[uint64]bool{w3: true, w4: true})
	})
}

func TestAudience_routes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		post    Post
		subs    []Subscription
		allowed func(uint64) bool
		want    map[uint64]bool
	}{
		{
			name: "a path post matches its path and above, never below",
			post: Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app/lib", Wake: WakeAll},
			subs: []Subscription{
				pathRow(w1, "/", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelMentions, ReasonWork),
				pathRow(w3, "/workspace/app/lib/deep", LevelMentions, ReasonWork),
				pathRow(w4, "/workspace/application", LevelMentions, ReasonWork),
			},
			want: map[uint64]bool{w1: true, w2: true},
		},
		{
			name: "a task post matches the task and its home path's audience",
			post: taskPost(StatusOpened, WakeNone),
			subs: []Subscription{
				taskRow(w1, "T88", LevelTasks, ReasonOwner),
				taskRow(w2, "T89", LevelAll, ReasonOwner),
				pathRow(w3, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w4, "/workspace/app/x/y", LevelAll, ReasonFollow),
			},
			want: map[uint64]bool{w1: true, w3: false},
		},
		{
			name: "a thread post matches the thread's rows only",
			post: Post{Kind: ThreadAnnounce, Sender: sender, Thread: "announce", Wake: WakeNone},
			subs: []Subscription{
				threadRow(w1, "announce", LevelMentions, ReasonFollow),
				threadRow(w2, "announce", LevelAll, ReasonFollow),
				threadRow(w3, "cards", LevelAll, ReasonFollow),
				pathRow(w4, "/", LevelAll, ReasonFollow),
			},
			want: map[uint64]bool{w1: false, w2: true},
		},
		{
			name: "wake none still wakes an all subscriber",
			post: Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeNone},
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelTasks, ReasonFollow),
				pathRow(w3, "/workspace/app", LevelMentions, ReasonFollow),
			},
			want: map[uint64]bool{w1: true, w2: false, w3: false},
		},
		{
			name: "names wake only the named",
			post: Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeNames, Names: []uint64{w2}},
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w3, "/workspace/app", LevelTasks, ReasonFollow),
			},
			want: map[uint64]bool{w1: false, w2: true, w3: false},
		},
		{
			name: "all wakes every subscriber",
			post: Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeAll},
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelTasks, ReasonHold),
			},
			want: map[uint64]bool{w1: true, w2: true},
		},
		{
			name: "the most specific path's level wins",
			post: taskPost(StatusDrafted, WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace", LevelAll, ReasonFollow),
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace", LevelMentions, ReasonFollow),
				pathRow(w2, "/workspace/app", LevelAll, ReasonFollow),
			},
			want: map[uint64]bool{w1: false, w2: true},
		},
		{
			name: "a task row never lowers a path follow's level",
			post: taskPost(StatusStarted, WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace/app/x", LevelAll, ReasonFollow),
				taskRow(w1, "T88", LevelMentions, ReasonFollow),
			},
			want: map[uint64]bool{w1: true},
		},
		{
			name: "a task row raises a path follow's level",
			post: taskPost(StatusStarted, WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
				taskRow(w1, "T88", LevelAll, ReasonOwner),
			},
			want: map[uint64]bool{w1: true},
		},
		{
			name: "a task row raises a more specific path row's level",
			post: taskPost(StatusReady, WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace", LevelAll, ReasonFollow),
				pathRow(w1, "/workspace/app", LevelMentions, ReasonWork),
				taskRow(w1, "T88", LevelTasks, ReasonOwner),
			},
			want: map[uint64]bool{w1: true},
		},
		{
			name: "a thread's rows take the highest level",
			post: Post{Kind: ThreadAnnounce, Sender: sender, Thread: "announce", Wake: WakeNone},
			subs: []Subscription{
				threadRow(w1, "announce", LevelAll, ReasonFollow),
				threadRow(w1, "announce", LevelMentions, ReasonFollow),
			},
			want: map[uint64]bool{w1: true},
		},
		{
			name: "rows at one target take the highest level",
			post: taskPost(StatusStarted, WakeNone),
			subs: []Subscription{
				pathRow(w1, "/workspace/app", LevelMentions, ReasonWork),
				pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
			},
			want: map[uint64]bool{w1: true},
		},
		{
			name: "a direct post wakes its recipient",
			post: Post{Kind: ThreadDirect, Sender: sender, Thread: "d:2:9", Direct: w2, Wake: WakeNone},
			subs: []Subscription{threadRow(sender, "d:2:9", LevelMentions, ReasonFollow)},
			want: map[uint64]bool{w2: true},
		},
		{
			name: "the sender gets no delivery, even named",
			post: Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeNames, Names: []uint64{sender, w1}},
			subs: []Subscription{pathRow(sender, "/workspace/app", LevelAll, ReasonFollow)},
			want: map[uint64]bool{w1: true},
		},
		{
			name:    "delegate scope applies to every route, denies included",
			post:    Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeNames, Names: []uint64{w2, w3}},
			subs:    []Subscription{pathRow(w1, "/workspace/app", LevelAll, ReasonScope), pathRow(w4, "/workspace/app", LevelAll, ReasonFollow)},
			allowed: func(id uint64) bool { return id != w1 && id != w2 },
			want:    map[uint64]bool{w3: true, w4: true},
		},
		{
			name:    "a direct recipient outside scope gets nothing",
			post:    Post{Kind: ThreadDirect, Sender: sender, Thread: "d:2:9", Direct: w2, Wake: WakeNone},
			allowed: func(id uint64) bool { return id != w2 },
			want:    map[uint64]bool{},
		},
		{
			name: "a ready post reaches only its own project's followers",
			post: Post{Kind: ThreadTask, Sender: sender, Thread: "th6", Task: "T6", Path: "/workspace/cli", Status: StatusReady, Wake: WakeNone},
			subs: []Subscription{
				pathRow(w1, "/workspace/cli", LevelTasks, ReasonFollow),
				pathRow(w2, "/workspace/web", LevelTasks, ReasonFollow),
			},
			want: map[uint64]bool{w1: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDeliveries(t, deliveries(t, tc.post, tc.subs, tc.allowed), tc.want)
		})
	}
}

func TestAudience_sortedByRecipient(t *testing.T) {
	subs := []Subscription{
		pathRow(w4, "/workspace", LevelMentions, ReasonFollow),
		pathRow(w1, "/workspace", LevelMentions, ReasonFollow),
		pathRow(w3, "/workspace", LevelMentions, ReasonFollow),
	}
	got, err := Audience(&Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace", Wake: WakeNames, Names: []uint64{w2}}, subs, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint64, 0, len(got))
	for _, d := range got {
		ids = append(ids, d.Who)
	}
	if want := []uint64{w1, w2, w3, w4}; !slices.Equal(ids, want) {
		t.Errorf("recipients = %v; want %v", ids, want)
	}
}

// TestAudience_sameRowsAnyOrder checks design section 2.2's tie rule over
// every order of one identity's equally specific work and follow rows, a
// broader follow, a task owner row, task waits and a task thread's row.
func TestAudience_sameRowsAnyOrder(t *testing.T) {
	rows := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonWork),
		pathRow(w1, "/workspace/app", LevelAll, ReasonFollow),
		taskRow(w1, "T88", LevelMentions, ReasonWait),
		pathRow(w2, "/workspace", LevelAll, ReasonFollow),
		pathRow(w2, "/workspace/app", LevelMentions, ReasonWork),
		taskRow(w2, "T88", LevelTasks, ReasonOwner),
		taskRow(w3, "T88", LevelAll, ReasonWait),
		threadRow(w3, "th88", LevelTasks, ReasonFollow),
	}
	notW1 := func(id uint64) bool { return id != w1 }
	agentPost := func(names ...uint64) Post { return taskPost("", WakeNames, names...) }
	for _, tc := range []struct {
		allowed func(uint64) bool
		want    map[uint64]bool
		name    string
		post    Post
	}{
		{name: "started", post: taskPost(StatusStarted, WakeNone), want: map[uint64]bool{w1: true, w2: false, w3: false}},
		{name: "ready", post: taskPost(StatusReady, WakeNone), want: map[uint64]bool{w1: true, w2: true, w3: true}},
		{name: "done", post: taskPost(StatusDone, WakeNone), want: map[uint64]bool{w1: true, w2: true, w3: true}},
		{name: "an agent post naming the waiter", post: agentPost(w3), want: map[uint64]bool{w1: true, w2: false, w3: true}},
		{name: "scope denies an all follower", post: taskPost(StatusStarted, WakeNone), allowed: notW1, want: map[uint64]bool{w2: false, w3: false}},
		{name: "scope denies a named follower", post: agentPost(w1), allowed: notW1, want: map[uint64]bool{w2: false, w3: false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachOrder(slices.Clone(rows), func(order []Subscription) {
				got := deliveries(t, tc.post, order, tc.allowed)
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
	good := Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace", Wake: WakeNone}
	row := pathRow(w1, "/workspace", LevelMentions, ReasonFollow)
	for _, tc := range []struct {
		name string
		edit func(*Post)
		row  func(*Subscription)
	}{
		{name: "no sender", edit: func(p *Post) { p.Sender = 0 }},
		{name: "unknown kind", edit: func(p *Post) { p.Kind = "mail" }},
		{name: "path post without a path", edit: func(p *Post) { p.Path = "" }},
		{name: "task post without a task", edit: func(p *Post) { p.Kind = ThreadTask }},
		{name: "thread post without a thread", edit: func(p *Post) { p.Kind = ThreadCards; p.Path, p.Thread = "", "" }},
		{name: "direct post without a recipient", edit: func(p *Post) { p.Kind = ThreadDirect; p.Thread = "d" }},
		{name: "unknown wake", edit: func(p *Post) { p.Wake = "some" }},
		{name: "names without wake names", edit: func(p *Post) { p.Names = []uint64{w1} }},
		{name: "path post without a thread", edit: func(p *Post) { p.Thread = "" }},
		{name: "task post without a thread", edit: func(p *Post) { *p = taskPost("", WakeNone); p.Thread = "" }},
		{name: "a status outside a task thread", edit: func(p *Post) { p.Status = StatusReady }},
		{name: "unknown status", edit: func(p *Post) { *p = taskPost("moved", WakeNone) }},
		{name: "unknown level", row: func(s *Subscription) { s.Level = "loud" }},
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
			if _, err := Audience(&p, []Subscription{r}, nil); !errors.Is(err, ErrBadCall) {
				t.Errorf("err = %v; want ErrBadCall", err)
			}
		})
	}
	if _, err := Audience(&good, []Subscription{row}, nil); err != nil {
		t.Errorf("good call: %v", err)
	}
}

func TestStatus_Quiet(t *testing.T) {
	for _, st := range []Status{StatusOpened, StatusDrafted, StatusPromoted, StatusReady, StatusTaken, StatusGiven, StatusStarted, StatusUnowned, StatusDraftDue, StatusDone, StatusDropped} {
		if want := st == StatusDrafted || st == StatusStarted; st.Quiet() != want {
			t.Errorf("%s.Quiet() = %v; want %v", st, st.Quiet(), want)
		}
	}
}

// TestAudience_namesThatAllMiss is design section 2.2's "No names": an
// unmatched name adds no wake target and matching subscriptions keep their
// levels. The post's answer, not the audience, reports the unmatched names.
func TestAudience_namesThatAllMiss(t *testing.T) {
	subs := []Subscription{
		pathRow(w1, "/workspace/app", LevelMentions, ReasonFollow),
		pathRow(w2, "/workspace/app", LevelAll, ReasonFollow),
		pathRow(w4, "/workspace/app", LevelTasks, ReasonFollow),
	}
	post := func(names ...uint64) Post {
		return Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeNames, Names: names}
	}
	t.Run("an unknown name only", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, post(), subs, nil), map[uint64]bool{w1: false, w2: true, w4: false})
	})
	t.Run("a known and an unknown name", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, post(w3), subs, nil), map[uint64]bool{w1: false, w2: true, w3: true, w4: false})
	})
	t.Run("in a task thread", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, taskPost("", WakeNames), subs, nil), map[uint64]bool{w1: false, w2: true, w4: false})
	})
	t.Run("a status post keeps the tasks level", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, taskPost(StatusReady, WakeNames), subs, nil), map[uint64]bool{w1: false, w2: true, w4: true})
	})
}

// TestAudience_threadRowsInEveryKind checks that a thread row matches the
// posts of its own thread, a task or path thread included, and that a task
// row outlives its task's thread while a thread row ends with it.
func TestAudience_threadRowsInEveryKind(t *testing.T) {
	task := []Subscription{
		taskRow(w1, "T88", LevelMentions, ReasonFollow),
		threadRow(w2, "th88", LevelAll, ReasonFollow),
	}
	t.Run("the task thread's next post", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, taskPost(StatusStarted, WakeNone), task, nil), map[uint64]bool{w1: false, w2: true})
	})
	t.Run("the task's recreated thread", func(t *testing.T) {
		p := taskPost(StatusStarted, WakeNone)
		p.Thread = "th90"
		checkDeliveries(t, deliveries(t, p, task, nil), map[uint64]bool{w1: false})
	})

	path := []Subscription{threadRow(w3, "pth", LevelMentions, ReasonFollow)}
	p := Post{Kind: ThreadPath, Sender: sender, Thread: "pth", Path: "/workspace/app", Wake: WakeAll}
	t.Run("the path thread's next post", func(t *testing.T) {
		checkDeliveries(t, deliveries(t, p, path, nil), map[uint64]bool{w3: true})
	})
	t.Run("a post below the path", func(t *testing.T) {
		below := p
		below.Thread, below.Path = "pth-x", "/workspace/app/x"
		checkDeliveries(t, deliveries(t, below, path, nil), map[uint64]bool{})
	})
	t.Run("the path's recreated thread", func(t *testing.T) {
		again := p
		again.Thread = "pth2"
		checkDeliveries(t, deliveries(t, again, path, nil), map[uint64]bool{})
	})
}
