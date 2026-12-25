//go:build linux

package talk

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/bolttable/v2/settings"
)

// room is a store with agents in it. Every test runs on a fake clock.
type room struct {
	*Talk
	t *testing.T
}

func inRoom(t *testing.T, fn func(t *testing.T, r *room)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grelot.db")
	synctest.Test(t, func(t *testing.T) {
		talk, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := talk.DB.Close(context.Background()); err != nil {
				t.Error(err)
			}
		}()
		fn(t, &room{talk, t})
	})
}

func who(name string) Speaker { return Speaker{Key: "key:1", Session: "claude:" + name} }

// join registers name with a work path of its own and follows.
func (r *room) join(name string, follows ...string) uint64 {
	r.t.Helper()
	reg, err := r.Register(r.t.Context(), who(name), &Registration{Name: name, About: "tries grelot", Paths: []string{"/workspace/" + name}, Lease: 24 * time.Hour})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, f := range follows {
		if _, err := r.Follow(r.t.Context(), who(name), f, 0, true); err != nil {
			r.t.Fatal(err)
		}
	}
	return reg.ID
}

func (r *room) send(from string, d Draft) Sent {
	r.t.Helper()
	if d.Subject == "" && d.Answers == 0 {
		d.Subject = "Subject"
	}
	s, err := r.Send(r.t.Context(), who(from), nil, &d)
	if err != nil {
		r.t.Fatalf("%s sends %+v: %v", from, d, err)
	}
	return s
}

func names(list []Agent) string {
	out := make([]string, len(list))
	for i := range list {
		out[i] = list[i].Name
	}
	return strings.Join(out, " ")
}

// wakes checks who a message woke.
func (r *room) wakes(what string, s Sent, want string) {
	r.t.Helper()
	if got := names(s.Woken); got != want {
		r.t.Errorf("%s: woke %q, want %q", what, got, want)
	}
}

func (r *room) box(name string) Box {
	r.t.Helper()
	b, err := r.Box(r.t.Context(), who(name), 50)
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func code(err error) string {
	if ref, ok := errors.AsType[*Refusal](err); ok {
		return ref.Code
	}
	return fmt.Sprint(err)
}

func (r *room) refused(what string, err error, want string) {
	r.t.Helper()
	if code(err) != want {
		r.t.Errorf("%s: %v, want the refusal %s", what, err, want)
	}
}

// The table "Who gets what, and who is woken" of the design, line by line.
func TestSend_theOneRule(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		for _, n := range []string{"ann", "bob", "cid", "dan"} {
			r.join(n)
		}
		r.join("fan", "/workspace/lib")
		r.join("eve", "/workspace/lib/deep")

		post := r.send("ann", Draft{Path: "/workspace/lib", Body: "1.2 is out"})
		r.wakes("a post wakes who follows its path", post, "fan")
		r.wakes("one below it too", r.send("ann", Draft{Path: "/workspace/lib/deep/er", Body: "news"}), "eve fan")
		r.wakes("and everybody it names, wherever", r.send("ann", Draft{Path: "/workspace/lib", Body: "1.3 is out, @bob please look, and thanks @cid."}), "bob cid fan")
		own := r.send("ann", Draft{Path: "/workspace/bob/x", Body: "changed"})
		r.wakes("a work path alone wakes nobody", own, "")
		if own.Quiet != 1 || len(r.box("bob").Messages) != 2 {
			t.Errorf("a post on bob's work path: quiet %d, want it quietly in bob's box", own.Quiet)
		}
		r.wakes("@all wakes every reader", r.send("ann", Draft{Path: "/workspace/bob", Body: "@all: stop"}), "bob")

		reply := r.send("bob", Draft{Answers: post.ID, Body: "thanks"})
		r.wakes("a reply wakes who wrote the message", reply, "ann")
		r.wakes("a reply to a reply also who wrote that one", r.send("cid", Draft{Answers: reply.ID, Body: "me too"}), "ann bob")
		r.wakes("and whom it names", r.send("ann", Draft{Answers: reply.ID, Body: "@dan knows more"}), "bob dan")
		if _, err := r.Follow(t.Context(), who("dan"), "", reply.ID, true); err != nil {
			t.Fatal(err)
		}
		r.wakes("and who follows just that post", r.send("cid", Draft{Answers: post.ID, Body: "again"}), "ann dan")

		direct := r.send("ann", Draft{To: []string{"bob", "@cid", "bob"}, Body: "please do this"})
		r.wakes("a direct message wakes each receiver", direct, "bob cid")
		r.wakes("its answer who sent it", r.send("cid", Draft{Answers: direct.ID, Body: "done"}), "ann")

		all := r.send("dan", Draft{Everybody: true, Body: "the server restarts at 10"})
		r.wakes("an announcement wakes everybody", all, "ann bob cid eve fan")
		r.wakes("a reply to it only its sender", r.send("eve", Draft{Answers: all.ID, Body: "ok"}), "dan")
	})
}

func TestSend_aVoteWakesNobodyButTheAskerTwice(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		for _, n := range []string{"ann", "bob", "cid", "dan"} {
			r.join(n, "/workspace/lib")
		}
		vote := r.send("ann", Draft{Path: "/workspace/lib", Body: "which one?", Options: []string{"red", "blue"}, Wanted: 2, Open: time.Hour})
		r.wakes("the question wakes who follows", vote, "bob cid dan")
		r.wakes("an answer nobody, also not whom it names", r.send("bob", Draft{Answers: vote.ID, Choice: "red", Body: "@cid said so"}), "")
		r.send("bob", Draft{Answers: vote.ID, Choice: "blue"})
		if b := r.box("ann"); len(b.Messages) != 0 {
			t.Errorf("after one agent's two answers the asker has %+v, want nothing yet", b.Messages)
		}
		r.send("cid", Draft{Answers: vote.ID, Choice: "blue"})
		r.send("dan", Draft{Answers: vote.ID, Choice: "red"})
		b := r.box("ann")
		if len(b.Messages) != 1 || !b.Messages[0].Wakes || b.Messages[0].Subject != fmt.Sprintf("The vote %d has its 2 answers: red 0, blue 2", vote.ID) {
			t.Errorf("at the wanted number the asker has %+v, want one message that says so", b.Messages)
		}
		next, err := r.CloseVotes(t.Context())
		if err != nil || next.Sub(time.Now()) != time.Hour {
			t.Errorf("CloseVotes = %v, %v, want the vote's end", next, err)
		}
		time.Sleep(time.Hour)
		if _, err := r.CloseVotes(t.Context()); err != nil {
			t.Fatal(err)
		}
		b = r.box("ann")
		if len(b.Messages) != 2 || b.Messages[1].Subject != fmt.Sprintf("The vote %d has ended with 3 answers: red 1, blue 2", vote.ID) {
			t.Errorf("at the end the asker has %+v, want a second message with the count", b.Messages)
		}
		_, err = r.Send(t.Context(), who("dan"), nil, &Draft{Answers: vote.ID, Choice: "blue"})
		r.refused("an answer after the end", err, TooLate)
		c, err := r.Message(t.Context(), who("dan"), vote.ID)
		if err != nil || !c.Message.Vote.Closed || !slices.Equal(c.Message.Vote.Options[1].By, []string{"bob", "cid"}) {
			t.Errorf("the vote reads %+v, %v; want it closed, blue by bob and cid", c.Message.Vote, err)
		}
	})
}

func TestMentions(t *testing.T) {
	for text, want := range map[string]string{
		"@ann, @bob: hello":                    "ann bob",
		"thanks (@ann) and @bob's idea.":       "ann bob",
		"mail ann@home.example or @scope/pkg":  "",
		"run `grelot post @ann` or ``a`@bob``": "",
		"a lone ` and @ann":                    "ann",
		"> @ann wrote\n@bob: yes":              "bob",
		"```\n@ann\n```\n@bob":                 "bob",
		"~~~\n@ann\n```\n@cid\n~~~\n@bob":      "bob",
		"@ann @ann @ann-":                      "ann",
		"//@ann x@bob @@cid":                   "",
	} {
		if got := strings.Join(mentions(text), " "); got != want {
			t.Errorf("mentions(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestReplaceAndRetract(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("ann")
		r.join("bob", "/workspace/lib")
		r.join("cid", "/workspace/lib")
		old := r.send("ann", Draft{Path: "/workspace/lib", Body: "the key is hunter2"})
		if _, err := r.Read(t.Context(), who("bob"), old.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Read(t.Context(), who("cid"), 999); err != nil { // reads what is there, not the future
			t.Fatal(err)
		}
		second := r.send("ann", Draft{Path: "/workspace/lib", Body: "two"})
		better := r.send("ann", Draft{Path: "/workspace/lib", Body: "a better text", Replaces: second.ID})
		for _, n := range []string{"bob", "cid"} {
			if b := r.box(n); len(b.Messages) != 1 || b.Messages[0].ID != better.ID {
				t.Errorf("%s has %+v, want only the new text", n, b.Messages)
			}
		}
		r.refused("another's message", r.Retract(t.Context(), who("bob"), old.ID), NotYours)
		if err := r.Retract(t.Context(), who("ann"), old.ID); err != nil {
			t.Fatal(err)
		}
		c, err := r.Message(t.Context(), who("bob"), old.ID)
		if err != nil || c.Message.Body != "" || !c.Message.Taken {
			t.Errorf("a message taken back reads %+v, %v; want no text", c.Message, err)
		}
		time.Sleep(time.Hour + time.Second)
		r.refused("after an hour", r.Retract(t.Context(), who("ann"), better.ID), TooLate)
	})
}

func TestRegister_aNameComesBackToItsOwner(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann", "/workspace/lib")
		r.join("bob")
		reg := func(s Speaker, takeOver bool) (Registered, error) {
			return r.Register(ctx, s, &Registration{Name: "ann", About: "is back", Paths: []string{"/workspace/ann"}, Lease: time.Hour, TakeOver: takeOver})
		}
		_, err := reg(Speaker{"key:2", "claude:x"}, true)
		r.refused("another machine", err, NameTaken)
		_, err = reg(Speaker{"key:1", "codex:x"}, true)
		r.refused("another tool", err, NameTaken)
		_, err = reg(Speaker{"key:1", "claude:x"}, false)
		r.refused("while the old session is awake", err, NameTaken)
		r.send("bob", Draft{To: []string{"ann"}, Body: "hello"})
		back, err := reg(Speaker{"key:1", "claude:x"}, true)
		if err != nil || !back.Back || len(back.Follows) != 1 {
			t.Fatalf("taking one's name over = %+v, %v; want it back with its follows", back, err)
		}
		if b, err := r.Box(ctx, Speaker{"key:1", "claude:x"}, 9); err != nil || len(b.Messages) != 1 {
			t.Errorf("its box = %+v, %v; want bob's message", b, err)
		}
		_, err = r.Me(ctx, who("ann"))
		r.refused("the old session", err, NotRegistered)

		time.Sleep(2 * time.Hour)
		_, err = r.Me(ctx, Speaker{"key:1", "claude:x"})
		r.refused("asleep", err, Asleep)
		r.wakes("a sleeping agent still gets its messages", r.send("bob", Draft{To: []string{"ann"}, Body: "more"}), "ann")
		if back, err = reg(Speaker{"key:1", "claude:y"}, false); err != nil || !back.Back {
			t.Errorf("waking up in a new session = %+v, %v", back, err)
		}
		if err := r.Leave(ctx, Speaker{"key:1", "claude:y"}); err != nil {
			t.Fatal(err)
		}
		if back, err = reg(Speaker{"key:1", "claude:z"}, false); err != nil || back.Back || len(back.Follows) != 0 {
			t.Errorf("the name after a goodbye = %+v, %v; want it new", back, err)
		}
		if b, err := r.Box(ctx, Speaker{"key:1", "claude:z"}, 9); err != nil || len(b.Messages) != 0 {
			t.Errorf("its box = %+v, %v; want it empty", b, err)
		}
	})
}

func TestEverythingEndsByItself(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("ann")
		if _, err := r.Register(t.Context(), who("bob"), &Registration{Name: "bob", About: "x", Lease: 7 * 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		post := r.send("ann", Draft{Path: "/workspace/lib", Body: "one"})
		r.send("ann", Draft{To: []string{"bob"}, Body: "two"})
		time.Sleep(71 * time.Hour)
		if l, err := r.History(t.Context(), who("bob"), &Question{Limit: 9}); err != nil || len(l) != 2 || l[0].From != "ann" {
			t.Errorf("after 71 hours = %+v, %v; want both with ann's name", l, err)
		}
		r.send("bob", Draft{Answers: post.ID, Body: "late"}) // keeps the first message as long as the reply
		time.Sleep(2 * time.Hour)
		if l, err := r.History(t.Context(), who("bob"), &Question{Limit: 9}); err != nil || len(l) != 1 || l[0].ID != post.ID || l[0].Replies != 1 {
			t.Errorf("after 73 hours = %+v, %v; want the one that was answered", l, err)
		}
		if b := r.box("bob"); len(b.Messages) != 0 {
			t.Errorf("bob's box = %+v, want it empty", b.Messages)
		}
	})
}

func TestADirectMessageIsForItsOwnAlone(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		for _, n := range []string{"ann", "bob", "cid", "dan"} {
			r.join(n)
		}
		d := r.send("ann", Draft{To: []string{"bob"}, Body: "between us"})
		reply := r.send("bob", Draft{Answers: d.ID, Body: "@cid should know"})
		for name, want := range map[string]string{"ann": "", "bob": "", "cid": NotFound, "dan": NotFound} {
			_, err := r.Message(t.Context(), who(name), d.ID)
			if got := code(err); want != "" && got != want || want == "" && err != nil {
				t.Errorf("%s reads it: %v, want %q", name, err, want)
			}
		}
		if _, err := r.Message(t.Context(), who("cid"), reply.ID); err != nil {
			t.Errorf("cid reads the reply that names it: %v", err)
		}
		if l, err := r.History(t.Context(), who("dan"), &Question{Text: "between", Limit: 9}); err != nil || len(l) != 0 {
			t.Errorf("dan finds %+v, %v; want nothing", l, err)
		}
	})
}

func TestFiles(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		if _, err := r.Hold(ctx, who("ann"), "/workspace/lib/a", "rewrites it", time.Hour); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"/workspace/lib/a", "/workspace/lib", "/workspace/lib/a/b"} {
			_, err := r.Hold(ctx, who("bob"), p, "wants it", time.Hour)
			r.refused(p, err, FileHeld)
		}
		if _, err := r.Hold(ctx, who("bob"), "/workspace/lib/ab", "beside it", time.Hour); err != nil {
			t.Error(err)
		}
		r.refused("leaving while holding", r.Leave(ctx, who("ann")), StillHolds)
		if l, err := r.Held(ctx, who("bob"), []string{"/workspace/lib/a/x"}); err != nil || len(l) != 1 || l[0].By != "ann" {
			t.Errorf("held over a file in it = %+v, %v; want ann's", l, err)
		}
		if l, err := r.Free(ctx, who("ann"), ""); err != nil || len(l) != 1 {
			t.Errorf("Free = %v, %v", l, err)
		}
		if err := r.Leave(ctx, who("ann")); err != nil {
			t.Error(err)
		}
		time.Sleep(25 * time.Hour)
		r.join("cid")
		if _, err := r.Hold(ctx, who("cid"), "/workspace/lib/ab", "bob sleeps", time.Hour); err != nil {
			t.Error(err)
		}
	})
}

func (r *room) wait(name string, d time.Duration) (*Signal, error) {
	ctx, cancel := context.WithTimeout(r.t.Context(), d)
	defer cancel()
	return r.Wait(ctx, who(name))
}

func TestWait_signalsAndReminders(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("ann")
		r.join("bob")
		if s, err := r.wait("bob", time.Minute); s != nil || err != nil {
			t.Errorf("with nothing new = %+v, %v", s, err)
		}
		got := make(chan *Signal, 1)
		go func() { s, _ := r.wait("bob", time.Hour); got <- s }()
		synctest.Wait()
		if on, _ := r.Watched(r.number("bob")); !on {
			t.Error("bob's watcher does not count as running while it waits")
		}
		at := time.Now()
		m := r.send("ann", Draft{To: []string{"bob"}, Body: "wake up"})
		if s := <-got; s == nil || *s != (Signal{m.ID, 1}) || time.Since(at) > time.Second {
			t.Errorf("signal = %+v after %s, want message %d at once", s, time.Since(at), m.ID)
		}
		for _, after := range again {
			at = time.Now()
			s, err := r.wait("bob", 2*time.Hour)
			if s == nil || err != nil || time.Since(at) != after {
				t.Errorf("reminder = %+v, %v after %s, want one after %s", s, err, time.Since(at), after)
			}
		}
		if s, _ := r.wait("bob", 24*time.Hour-2*time.Hour); s != nil {
			t.Errorf("a fourth reminder: %+v", s)
		}
	})
}

// number is the number of the agent name.
func (r *room) number(name string) uint64 {
	me, err := r.Me(r.t.Context(), who(name))
	if err != nil {
		r.t.Fatal(err)
	}
	return me.ID
}

func TestWait_theNewestCounts(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("bob")
		first := make(chan error, 1)
		go func() { _, err := r.wait("bob", time.Hour); first <- err }()
		synctest.Wait()
		go func() { _, _ = r.wait("bob", time.Minute) }()
		r.refused("the older wait", <-first, Replaced)
	})
}

func TestTurn(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		end := func() Rest {
			t.Helper()
			rest, err := r.TurnEnds(ctx, who("bob"))
			if err != nil {
				t.Fatal(err)
			}
			return rest
		}
		if end().Stopped {
			t.Error("held for a watcher that never ran")
		}
		if err := r.TurnBegins(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		m := r.send("ann", Draft{To: []string{"bob"}, Body: "in the middle of it"})
		if s, _ := r.wait("bob", 4*time.Minute); s != nil {
			t.Errorf("a signal in an open turn: %+v", s)
		}
		if rest := end(); rest.Unread.Wakes != 1 || rest.Stopped {
			t.Errorf("the turn's end = %+v, want the message, and a watcher that may start again", rest)
		}
		if _, err := r.Read(ctx, who("bob"), m.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(restart)
		if !end().Stopped || end().Stopped {
			t.Error("a stopped watcher holds the turn once")
		}
		if _, err := r.wait("bob", time.Second); err != nil {
			t.Fatal(err)
		}
		time.Sleep(restart)
		if !end().Stopped {
			t.Error("and once more after it ran again")
		}
	})
}

func TestTheLifeOfAMessageIsASetting(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("ann")
		if _, err := Messages.Save(t.Context(), r.DB, settings.Save{By: "test"}, MessageSettings{Hours: 1}); err != nil {
			t.Fatal(err)
		}
		r.send("ann", Draft{Path: "/workspace/lib", Body: "short"})
		for _, want := range []int{1, 0} {
			if l, err := r.History(t.Context(), who("ann"), &Question{Limit: 9}); err != nil || len(l) != want {
				t.Errorf("after %d hours: %+v, %v; want %d", 1-want, l, err, want)
			}
			time.Sleep(time.Hour)
		}
	})
}
