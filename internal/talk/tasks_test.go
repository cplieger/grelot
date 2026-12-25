//go:build linux

package talk

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const shop = "/workspace/shop"

// open opens a task on the shop's path.
func (r *room) open(by, title string, n NewTask) (Task, Sent) {
	r.t.Helper()
	n.Title = title
	if n.Path == "" {
		n.Path = shop
	}
	t, sent, err := r.OpenTask(r.t.Context(), who(by), &n)
	if err != nil {
		r.t.Fatalf("%s opens %q: %v", by, title, err)
	}
	return t, sent
}

// did fails the test on err and answers whom it woke.
func (r *room) did(what string, sent Sent, err error, want string) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
	r.wakes(what, sent, want)
}

func (r *room) task(id uint64) Task {
	r.t.Helper()
	t, err := r.Task(r.t.Context(), who("ann"), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return t
}

// The table "who is woken" of the tasks' design, line by line.
func TestWhomATaskWakes(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		r.join("eve")
		r.join("fan", shop)
		one, sent := r.open("ann", "one", NewTask{Text: "the first, @eve"})
		r.wakes("opening: who follows the path, and whom it names", sent, "eve fan")
		_, sent = r.open("ann", "idea", NewTask{Draft: true, Text: "@eve"})
		r.wakes("a draft", sent, "")
		two, sent := r.open("ann", "two", NewTask{Needs: []uint64{one.ID}})
		r.wakes("opening the second", sent, "fan")
		if err := r.FollowTask(ctx, who("eve"), one.ID, true); err != nil {
			t.Fatal(err)
		}

		word := r.send("bob", Draft{Task: one.ID, Body: "I look at it"})
		r.wakes("a word while nobody owns it: who opened it, and who follows it", word, "ann eve")
		_, sent, err := r.Take(ctx, who("bob"), one.ID, "")
		r.did("a take", sent, err, "")
		r.wakes("an answer to the first message by its number", r.send("fan", Draft{Answers: r.task(one.ID).Post, Body: "why?"}), "ann bob eve")
		word = r.send("ann", Draft{Task: one.ID, Body: "good"})
		r.wakes("a word to its owner", word, "bob eve")
		r.wakes("an answer to that word", r.send("fan", Draft{Answers: word.ID, Body: "me too"}), "ann bob eve")
		if m, err := r.Message(ctx, who("fan"), word.ID, 0, Page{Messages: 9}); err != nil || m.Message.Task != one.ID {
			t.Errorf("a word about T%d says task %d, %v", one.ID, m.Message.Task, err)
		}

		_, sent, err = r.EndTask(ctx, who("bob"), one.ID, false, "in 1.2")
		r.did("done: who opened it, who follows it, and the people of what waited", sent, err, "ann eve")
		box := r.box("ann").Messages
		var last []string
		for _, m := range box[len(box)-2:] {
			last = append(last, m.Subject, m.Body)
		}
		if want := []string{fmt.Sprintf("T%d is done, says @bob", one.ID), "in 1.2", fmt.Sprintf("T%d can go on, T%d is done", two.ID, one.ID), "two"}; !slices.Equal(last, want) {
			t.Errorf("ann reads %q, want %q", last, want)
		}
		if got := r.task(two.ID); !got.Ready || len(got.Waits) != 0 {
			t.Errorf("the second is %+v, want it ready", got)
		}

		_, sent = r.open("ann", "for bob", NewTask{Path: "/workspace/lib", For: "bob"})
		r.wakes("one opened for somebody", sent, "bob")
		_, sent, err = r.Give(ctx, who("ann"), two.ID, "eve")
		r.did("a gift", sent, err, "eve")
		if m := r.box("eve").Messages; m[len(m)-1].From != "ann" || m[len(m)-1].Kind != kindNote {
			t.Errorf("eve reads %+v, want grelot's word of what ann did", m[len(m)-1])
		}
		_, sent, err = r.FreeTask(ctx, who("eve"), two.ID)
		r.did("given back: who opened it", sent, err, "ann")
		if got := r.task(two.ID); got.Owner != "" || got.Last != "eve" || got.Until.IsZero() {
			t.Errorf("after it was given back: %+v", got)
		}

		three, _ := r.open("ann", "three", NewTask{Needs: []uint64{two.ID}})
		_, sent, err = r.Take(ctx, who("bob"), three.ID, "")
		r.did("taking one that still waits", sent, err, "")
		_, sent, err = r.EndTask(ctx, who("eve"), two.ID, true, "")
		r.did("dropped: who opened it, and the owner of what waited", sent, err, "ann bob")
		if got := r.task(three.ID); !slices.Equal(got.Waits, []uint64{two.ID}) {
			t.Errorf("what needs a dropped task waits for %v, want T%d", got.Waits, two.ID)
		}
	})
}

func TestTakingATask(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		draft, _ := r.open("ann", "idea", NewTask{Draft: true})
		one, _ := r.open("ann", "one", NewTask{})
		two, _ := r.open("ann", "two", NewTask{Needs: []uint64{one.ID}})
		three, _ := r.open("ann", "three", NewTask{Path: "/workspace/lib"})

		got, _, err := r.Take(ctx, who("bob"), 0, "")
		if err != nil || got.ID != one.ID || got.Owner != "bob" {
			t.Fatalf("the oldest ready one is %+v, %v; want T%d", got, err, one.ID)
		}
		_, _, err = r.Take(ctx, who("ann"), one.ID, "")
		r.refused("taking what somebody owns", err, TaskTaken)
		if !strings.Contains(err.Error(), "@bob owns T") {
			t.Errorf("the refusal %q does not say who has it", err)
		}
		_, _, err = r.Take(ctx, who("ann"), 0, shop)
		r.refused("nothing else is ready there", err, NotFound)
		if got, _, err = r.Take(ctx, who("ann"), 0, "/workspace/lib"); err != nil || got.ID != three.ID {
			t.Errorf("ready in the library: %+v, %v", got, err)
		}
		_, _, err = r.Take(ctx, who("ann"), draft.ID, "")
		r.refused("taking a draft", err, Invalid)
		_, _, err = r.EndTask(ctx, who("ann"), draft.ID, false, "")
		r.refused("a draft that is done", err, Invalid)
		_, _, err = r.Give(ctx, who("ann"), one.ID, "ann")
		r.refused("giving away what is not one's own", err, NotYours)
		_, _, err = r.FreeTask(ctx, who("ann"), one.ID)
		r.refused("freeing what is not one's own", err, NotYours)
		r.refused("leaving with a task", r.Leave(ctx, who("bob")), StillHolds)

		_, _, err = r.ChangeTask(ctx, who("ann"), one.ID, &TaskChange{Needs: &[]uint64{two.ID}})
		r.refused("a circle", err, Invalid)
		_, _, err = r.ChangeTask(ctx, who("ann"), one.ID, &TaskChange{Needs: &[]uint64{one.ID}})
		r.refused("a task that needs itself", err, Invalid)
		_, _, err = r.ChangeTask(ctx, who("ann"), one.ID, &TaskChange{Needs: &[]uint64{99}})
		r.refused("a need that is not there", err, NotFound)

		if _, _, err := r.EndTask(ctx, who("ann"), one.ID, false, ""); err != nil {
			t.Fatal(err)
		}
		_, _, err = r.Take(ctx, who("ann"), one.ID, "")
		r.refused("taking what is done", err, TooLate)
		if err := r.Leave(ctx, who("bob")); err != nil {
			t.Errorf("leaving once the task is done: %v", err)
		}
	})
}

func TestATaskOutlivesItsOwner(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("fan", shop)
		bob, err := r.Register(ctx, who("bob"), &Registration{Name: "bob", About: "x", Lease: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		one, _ := r.open("ann", "one", NewTask{})
		if _, _, err := r.Take(ctx, who("bob"), one.ID, ""); err != nil {
			t.Fatal(err)
		}
		r.box("ann")
		time.Sleep(time.Hour)
		if got := r.task(one.ID); got.Owner != "" || got.Last != "bob" || !got.Until.Equal(bob.Until) || !got.Ready {
			t.Errorf("the moment bob's name fell asleep: %+v", got)
		}
		if err := r.Tidy(ctx); err != nil {
			t.Fatal(err)
		}
		box := r.box("ann").Messages
		if want := fmt.Sprintf("T%d is free: the name of @bob, who had it, is asleep or gone", one.ID); len(box) == 0 || box[len(box)-1].Subject != want {
			t.Errorf("ann reads %+v, want %q", box, want)
		}
		if _, err := r.Register(ctx, who("bob"), &Registration{Name: "bob", About: "x", Lease: 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		if got := r.task(one.ID); got.Owner != "" || got.Last != "bob" || !got.Until.Equal(bob.Until) {
			t.Errorf("after bob came back: %+v, want it free", got)
		}

		// Its conversation ends, the task does not, and a new word about it
		// reaches its people alone.
		time.Sleep(22 * time.Hour)
		for range 3 {
			for _, n := range []string{"ann", "fan"} {
				day := 24 * time.Hour
				if err := r.Set(ctx, who(n), &Change{Lease: &day}); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(24*time.Hour - time.Minute)
		}
		if err := r.DB.RemoveEnded(ctx); err != nil {
			t.Fatal(err)
		}
		if got := r.task(one.ID); got.Post != 0 || got.State != stateOpen {
			t.Errorf("after its conversation ended: %+v", got)
		}
		r.wakes("a word after that", r.send("fan", Draft{Task: one.ID, Body: "still open?"}), "ann")
		m := r.box("ann").Messages
		if n := len(m); n == 0 || m[n-1].Kind != kindPost || m[n-1].Subject != "one" || m[n-1].Task != one.ID {
			t.Errorf("ann reads %+v, want a new first message of T%d", m, one.ID)
		}
		r.wakes("the answer to it", r.send("ann", Draft{Task: one.ID, Body: "yes"}), "")
	})
}

// Whoever gives a task to a session that does not react is told.
func TestGivingATaskToADeafSession(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		if err := r.TurnBegins(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		if _, err := r.TurnEnds(ctx, who("bob"), false); err != nil {
			t.Fatal(err)
		}
		one, _ := r.open("ann", "one", NewTask{})
		if _, _, err := r.Give(ctx, who("ann"), one.ID, "bob"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if s, err := r.wait("bob", time.Minute); s == nil || err != nil {
			t.Fatalf("the signal: %+v, %v", s, err)
		}
		time.Sleep(answerTime)
		if err := r.Tidy(ctx); err != nil {
			t.Fatal(err)
		}
		if m := r.box("ann").Messages; len(m) != 1 || !strings.HasPrefix(m[0].Subject, "@bob does not react") {
			t.Errorf("ann reads %+v, want that bob does not react", m)
		}
	})
}

// A name that slept, however shortly, comes back without its tasks.
func TestSleepEndsOwnership(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		bob := &Registration{Name: "bob", About: "x", Lease: time.Hour}
		r.join("ann")
		one, _ := r.open("ann", "one", NewTask{})
		for range 2 {
			if _, err := r.Register(ctx, who("bob"), bob); err != nil {
				t.Fatal(err)
			}
			if got := r.task(one.ID); got.Owner != "" || !got.Ready {
				t.Errorf("before bob takes it: %+v", got)
			}
			if _, _, err := r.Take(ctx, who("bob"), one.ID, ""); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
			if _, err := r.Register(ctx, who("bob"), bob); err != nil {
				t.Fatal(err)
			}
			if got := r.task(one.ID); got.Owner != "bob" {
				t.Errorf("after bob registered again while awake: %+v, want it to stay with bob", got)
			}
			time.Sleep(time.Hour)
		}
		if _, err := r.Register(ctx, who("bob"), bob); err != nil {
			t.Fatal(err)
		}
		if err := r.Leave(ctx, who("bob")); err != nil {
			t.Errorf("leaving after a sleep: %v", err)
		}
	})
}

func TestListingTasks(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		if _, err := r.Register(ctx, who("bob"), &Registration{Name: "bob", About: "x", Paths: []string{shop}, Lease: time.Hour}); err != nil {
			t.Fatal(err)
		}
		pick, _ := r.open("ann", "pick a colour", NewTask{})
		ask, sent := r.open("ann", "ask for the limit", NewTask{For: person})
		r.wakes("a question for the person", sent, "")
		paint, _ := r.open("ann", "paint", NewTask{Needs: []uint64{ask.ID}})
		dry, _ := r.open("ann", "let it dry", NewTask{Needs: []uint64{paint.ID, pick.ID}})
		later, _ := r.open("ann", "look at x", NewTask{Draft: true, Again: time.Now().Add(time.Hour)})
		if _, sent, err := r.Give(ctx, who("ann"), pick.ID, person); err != nil || len(sent.Woken) != 0 {
			t.Fatalf("giving T%d to the person: %+v, %v", pick.ID, sent, err)
		}
		list := func(q TaskQuery) string {
			t.Helper()
			l, err := r.Tasks(ctx, who("ann"), &q)
			if err != nil {
				t.Fatal(err)
			}
			out := fmt.Sprintf("%d %d %d:", l.Open, l.Ready, l.Drafts)
			for i := range l.Tasks {
				out += " " + l.Tasks[i].Title
			}
			return out
		}
		for _, tc := range []struct {
			what string
			q    TaskQuery
			want string
		}{
			{"all", TaskQuery{}, "4 0 1: pick a colour, ask for the limit, paint, let it dry, look at x"},
			{"the person's, what holds up the most first", TaskQuery{Of: person}, "4 0 1: ask for the limit, pick a colour"},
			{"drafts", TaskQuery{Drafts: true}, "4 0 1: look at x"},
			{"elsewhere", TaskQuery{Path: "/workspace/lib"}, "0 0 0:"},
		} {
			if got := list(tc.q); got != strings.ReplaceAll(tc.want, ",", "") {
				t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
			}
		}
		if _, _, err := r.EndTask(ctx, who("bob"), ask.ID, false, "three"); err != nil {
			t.Fatal(err)
		}
		if got := list(TaskQuery{Ready: true}); got != "3 1 1: paint" {
			t.Errorf("ready: %q", got)
		}
		if got := list(TaskQuery{Closed: true}); got != "3 1 1: ask for the limit" {
			t.Errorf("closed: %q", got)
		}
		whole := r.task(dry.ID)
		if got := fmt.Sprint(whole.Needs); got != fmt.Sprintf("[{%d paint open  1} {%d pick a colour open user 1} {%d ask for the limit done  2}]", paint.ID, pick.ID, ask.ID) && got != fmt.Sprintf("[{%d pick a colour open user 1} {%d paint open  1} {%d ask for the limit done  2}]", pick.ID, paint.ID, ask.ID) {
			t.Errorf("the chain of what it needs is %s", got)
		}
		if got := r.task(ask.ID); len(got.NeededBy) != 2 || got.NeededBy[1].ID != dry.ID || got.NeededBy[1].Depth != 2 || got.Ended != "bob" || got.Note != "three" {
			t.Errorf("the chain of what needs it is %+v", got)
		}

		if _, _, err := r.Take(ctx, who("bob"), dry.ID, ""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour - time.Second)
		if w, err := r.Work(ctx, who("bob")); err != nil || len(w.Mine) != 1 || len(w.Mine[0].Waits) != 2 || w.Ready != 1 || w.Again != 0 {
			t.Errorf("bob has %+v, %v", w, err)
		}
		if err := r.Set(ctx, who("bob"), &Change{Lease: new(2 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if w, err := r.Work(ctx, who("bob")); err != nil || w.Again != 1 {
			t.Errorf("a draft to look at again: %+v, %v", w, err)
		}
		_, sent, err := r.ChangeTask(ctx, who("bob"), later.ID, &TaskChange{Open: true})
		r.did("a draft made real", sent, err, "ann")
		if m := r.box("ann").Messages; m[len(m)-1].Kind != kindPost || m[len(m)-1].Task != later.ID || m[len(m)-1].From != "bob" {
			t.Errorf("ann reads %+v, want bob's post that opens it", m[len(m)-1])
		}
		if got := r.task(later.ID); got.State != stateOpen || !got.Again.IsZero() || !got.Ready {
			t.Errorf("a draft made real is %+v", got)
		}
		_, _, err = r.ChangeTask(ctx, who("bob"), later.ID, &TaskChange{Again: new(time.Now())})
		r.refused("looking again at real work", err, Invalid)
		_, _, err = r.ChangeTask(ctx, who("bob"), later.ID, &TaskChange{Open: true})
		r.refused("opening what is open", err, Invalid)
	})
}
