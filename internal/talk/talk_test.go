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
		if err := r.Follow(r.t.Context(), who(name), f, 0, true); err != nil {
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
	b, err := r.Box(r.t.Context(), who(name), Page{Messages: 50})
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func code(err error) string {
	if ref, ok := errors.AsType[*RefusalError](err); ok {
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
		if err := r.Follow(t.Context(), who("dan"), "", reply.ID, true); err != nil {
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
		last := r.send("dan", Draft{Answers: vote.ID, Choice: "red"})
		b := r.box("ann")
		if len(b.Messages) != 1 || !b.Messages[0].Wakes || b.Messages[0].Subject != fmt.Sprintf("The vote %d has as many answers as you wanted (2): red 0, blue 2. It stays open until %s", vote.ID, stamp(time.Now().Add(time.Hour))) {
			t.Errorf("at the wanted number the asker has %+v, want one message that says so", b.Messages)
		}
		next, err := r.closeVotes(t.Context())
		if err != nil || time.Until(next) != time.Hour {
			t.Errorf("CloseVotes = %v, %v, want the vote's end", next, err)
		}
		time.Sleep(time.Hour)
		if _, err := r.closeVotes(t.Context()); err != nil {
			t.Fatal(err)
		}
		b = r.box("ann")
		if len(b.Messages) != 2 || b.Messages[1].Subject != fmt.Sprintf("The vote %d has ended, answers: 3. red 1, blue 2", vote.ID) {
			t.Errorf("at the end the asker has %+v, want a second message with the count", b.Messages)
		}
		_, err = r.Send(t.Context(), who("dan"), nil, &Draft{Answers: vote.ID, Choice: "blue"})
		r.refused("an answer after the end", err, TooLate)
		r.refused("taking an answer back after the end", r.Retract(t.Context(), who("dan"), last.ID), TooLate)
		c, err := r.Message(t.Context(), who("dan"), vote.ID, 0, Page{Messages: 50})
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
		"@ann-bob-, @a1":                       "ann-bob a1",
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
		if err := r.Read(t.Context(), who("bob"), old.ID); err != nil {
			t.Fatal(err)
		}
		if err := r.Read(t.Context(), who("cid"), 999); err != nil { // reads what is there, not the future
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
		c, err := r.Message(t.Context(), who("bob"), old.ID, 0, Page{Messages: 50})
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
		if b, err := r.Box(ctx, Speaker{"key:1", "claude:x"}, Page{Messages: 9}); err != nil || len(b.Messages) != 1 {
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
		// What she wrote keeps her name after a goodbye, and with it the box.
		if _, err := r.Send(ctx, Speaker{"key:1", "claude:y"}, nil, &Draft{Path: "/workspace/lib", Subject: "s", Body: "last words"}); err != nil {
			t.Fatal(err)
		}
		if err := r.Leave(ctx, Speaker{"key:1", "claude:y"}); err != nil {
			t.Fatal(err)
		}
		if back, err = reg(Speaker{"key:1", "claude:z"}, false); err != nil || back.Back || len(back.Follows) != 0 {
			t.Errorf("the name after a goodbye = %+v, %v; want it new", back, err)
		}
		if b, err := r.Box(ctx, Speaker{"key:1", "claude:z"}, Page{Messages: 9}); err != nil || len(b.Messages) != 0 {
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
		if l, _, err := r.History(t.Context(), who("bob"), &Question{Messages: 9}); err != nil || len(l) != 2 || l[0].From != "ann" {
			t.Errorf("after 71 hours = %+v, %v; want both with ann's name", l, err)
		}
		r.send("bob", Draft{Answers: post.ID, Body: "late"}) // keeps the first message as long as the reply
		time.Sleep(2 * time.Hour)
		if l, _, err := r.History(t.Context(), who("bob"), &Question{Messages: 9}); err != nil || len(l) != 1 || l[0].ID != post.ID || l[0].Replies != 1 {
			t.Errorf("after 73 hours = %+v, %v; want the one that was answered", l, err)
		}
		if b := r.box("bob"); len(b.Messages) != 0 {
			t.Errorf("bob's box = %+v, want it empty", b.Messages)
		}
	})
}

func TestADirectMessageIsForItsOwnAlone(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		for _, n := range []string{"ann", "bob", "cid", "dan", "eve"} {
			r.join(n)
		}
		d := r.send("ann", Draft{To: []string{"bob"}, Subject: "Our secret", Body: "between us"})
		reply := r.send("bob", Draft{Answers: d.ID, Body: "@cid should know"})
		reads := func(name string, id uint64, want string) {
			t.Helper()
			_, err := r.Message(ctx, who(name), id, 0, Page{Messages: 9})
			if want == "" && err != nil || want != "" && code(err) != want {
				t.Errorf("%s reads %d: %v, want %q", name, id, err, want)
			}
		}
		reads("ann", d.ID, "")
		reads("bob", d.ID, "")
		reads("cid", d.ID, NotFound)
		reads("dan", d.ID, NotFound)
		reads("dan", reply.ID, NotFound)
		if b := r.box("cid"); len(b.Messages) != 1 || b.Messages[0].ID != reply.ID || b.Messages[0].Subject != "" {
			t.Errorf("cid, whom the reply names, has %+v; want that reply alone, without the subject", b.Messages)
		}
		if l, _, err := r.History(ctx, who("dan"), &Question{Text: "between", Messages: 9}); err != nil || len(l) != 0 {
			t.Errorf("dan finds %+v, %v; want nothing", l, err)
		}

		// Nobody gets in by answering, following, taking back or replacing.
		_, err := r.Send(ctx, who("dan"), nil, &Draft{Answers: d.ID, Body: "and me?"})
		r.refused("answering what one may not read", err, NotFound)
		err = r.Follow(ctx, who("dan"), "", d.ID, true)
		r.refused("following what one may not read", err, NotFound)
		err = r.Follow(ctx, who("cid"), "", reply.ID, true)
		r.refused("following it by the one reply one may read", err, NotFound)
		r.refused("taking back what one may not read", r.Retract(ctx, who("dan"), d.ID), NotFound)

		// Whom the first message names is a receiver, and everybody sees it.
		open := r.send("ann", Draft{To: []string{"bob"}, Body: "ask @eve too"})
		r.wakes("a name in a direct message", open, "bob eve")
		c, err := r.Message(ctx, who("bob"), open.ID, 0, Page{Messages: 9})
		if err != nil || !slices.Equal(c.Message.To, []string{"bob", "eve"}) {
			t.Errorf("bob sees it sent to %v, %v; want eve named", c.Message.To, err)
		}
	})
}

func TestReplace_goesToTheSameAgents(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		for _, n := range []string{"ann", "bob", "cid"} {
			r.join(n)
		}
		d := r.send("ann", Draft{To: []string{"bob"}, Body: "the key is hunter2"})
		_, err := r.Send(ctx, who("ann"), nil, &Draft{To: []string{"cid"}, Subject: "s", Body: "x", Replaces: d.ID})
		r.refused("another receiver", err, Invalid)
		b := r.send("ann", Draft{To: []string{"bob"}, Body: "no key", Replaces: d.ID})
		c, err := r.Message(ctx, who("bob"), d.ID, 0, Page{Messages: 9})
		if err != nil || c.Message.Body != "" || c.Message.Newer != b.ID {
			t.Errorf("the replaced message reads %+v, %v; want no text", c.Message, err)
		}
	})
}

func TestVote_answersStayAsLongAsTheVote(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		for _, n := range []string{"ann", "bob"} {
			if _, err := r.Register(ctx, who(n), &Registration{Name: n, About: "x", Lease: 7 * 24 * time.Hour}); err != nil {
				t.Fatal(err)
			}
		}
		vote := r.send("ann", Draft{Path: "/workspace/lib", Body: "?", Options: []string{"red", "blue"}, Open: 6 * 24 * time.Hour})
		r.send("bob", Draft{Answers: vote.ID, Choice: "blue"})
		second := r.send("bob", Draft{Answers: vote.ID, Choice: "red"})
		tally := func(want ...int) {
			t.Helper()
			c, err := r.Message(ctx, who("ann"), vote.ID, 0, Page{Messages: 9})
			if err != nil {
				t.Fatal(err)
			}
			for i, n := range want {
				if got := c.Message.Vote.Options[i]; len(got.By) != n {
					t.Errorf("%s has %v, want %d", got.Text, got.By, n)
				}
			}
		}
		tally(1, 0)
		if err := r.Retract(ctx, who("bob"), second.ID); err != nil {
			t.Fatal(err)
		}
		tally(0, 0) // the first answer does not come back
		r.send("bob", Draft{Answers: vote.ID, Choice: "blue"})
		time.Sleep(6*24*time.Hour - time.Minute)
		tally(0, 1)
	})
}

func TestReply_keepsTheNameOfWhoItAnswers(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		if _, err := r.Register(ctx, who("bob"), &Registration{Name: "bob", About: "x", Lease: 7 * 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		post := r.send("ann", Draft{Path: "/workspace/lib", Body: "one"})
		time.Sleep(71 * time.Hour)
		r.send("bob", Draft{Answers: post.ID, Body: "late"})
		time.Sleep(30 * time.Hour) // ann is gone for five hours now
		_, err := r.Register(ctx, Speaker{"key:2", "claude:x"}, &Registration{Name: "ann", About: "another", Lease: time.Hour})
		r.refused("her name while her post stands", err, NameTaken)
		c, err := r.Message(ctx, who("bob"), post.ID, 0, Page{Messages: 9})
		if err != nil || c.Message.From != "ann" {
			t.Errorf("her post is from %q, %v", c.Message.From, err)
		}
	})
}

func TestPages(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		text := strings.Repeat("x", 1000)
		for range 5 {
			r.send("ann", Draft{To: []string{"bob"}, Body: text})
		}
		b, err := r.Box(ctx, who("bob"), Page{Messages: 50, Bytes: 2500})
		if err != nil || len(b.Messages) != 3 || b.Unread.Total != 5 {
			t.Errorf("a box of 2,500 bytes has %d messages of %d, %v; want 3 of 5", len(b.Messages), b.Unread.Total, err)
		}
		l, more, err := r.History(ctx, who("bob"), &Question{Messages: 2})
		if err != nil || len(l) != 2 || !more {
			t.Errorf("two of the history: %d, more %v, %v", len(l), more, err)
		}
	})
}

func TestTooMuch(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		for range perMinute {
			r.send("ann", Draft{Path: "/workspace/lib", Body: "x"})
		}
		_, err := r.Send(ctx, who("ann"), nil, &Draft{Path: "/workspace/lib", Subject: "s", Body: "x"})
		r.refused("one more in the same minute", err, TooFast)
		time.Sleep(time.Minute)
		r.send("ann", Draft{Path: "/workspace/lib", Body: "x"})
		for i := range maxHolds {
			if _, err := r.Hold(ctx, who("ann"), fmt.Sprintf("/workspace/f%d", i), "x", time.Hour); err != nil {
				t.Fatal(err)
			}
		}
		_, err = r.Hold(ctx, who("ann"), "/workspace/more", "x", time.Hour)
		r.refused("one more file", err, Full)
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
		h, err := r.Hold(ctx, who("bob"), "/workspace/long", "longer than the name", 48*time.Hour)
		if me, merr := r.Me(ctx, who("bob")); err != nil || merr != nil || !h.Until.Equal(me.Until) {
			t.Errorf("held until %v, %v; want the end of the lease", h.Until, err)
		}
		r.join("dan")
		if s := r.send("dan", Draft{Path: "/workspace/lib/ab/c", Body: "about bob's file"}); s.Quiet != 1 {
			t.Errorf("a post on a held file reaches %d quietly, want its holder", s.Quiet)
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
	return r.Wait(ctx, who(name), false)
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

func TestWait_aReplacedOneTakesNoSignal(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		r.join("ann")
		id := r.join("bob")
		old, now := r.enter(id), r.enter(id)
		m := r.send("ann", Draft{To: []string{"bob"}, Body: "hello"})
		var sig *Signal
		if _, err := r.due(t.Context(), id, old, &sig); err != nil || sig != nil {
			t.Errorf("the replaced wait took %+v, %v", sig, err)
		}
		if _, err := r.due(t.Context(), id, now, &sig); err != nil || sig == nil || sig.Newest != m.ID {
			t.Errorf("the newest wait got %+v, %v; want message %d", sig, err, m.ID)
		}
	})
}

func TestTurn(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		end := func() Rest {
			t.Helper()
			rest, err := r.TurnEnds(ctx, who("bob"), false)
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
		if rest := end(); rest.Unread.Wakes != 1 || !rest.Fresh || rest.Stopped {
			t.Errorf("the turn's end = %+v, want the message, and a watcher that may start again", rest)
		}
		if rest := end(); rest.Fresh {
			t.Errorf("the next turn's end = %+v, want nothing said twice of one message", rest)
		}
		if err := r.Read(ctx, who("bob"), m.ID); err != nil {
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
			if l, _, err := r.History(t.Context(), who("ann"), &Question{Messages: 9}); err != nil || len(l) != want {
				t.Errorf("after %d hours: %+v, %v; want %d", 1-want, l, err, want)
			}
			time.Sleep(time.Hour)
		}
	})
}

func TestWatcherThatLeaves(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("bob")
		m := r.send("ann", Draft{To: []string{"bob"}, Body: "hello"})
		if s, err := r.Wait(ctx, who("bob"), true); err != nil || s == nil {
			t.Fatalf("Wait = %+v, %v", s, err)
		}
		if on, _ := r.Watched(r.number("bob")); on {
			t.Error("a watcher that left with its signal counts as running")
		}
		if err := r.Read(ctx, who("bob"), m.ID); err != nil {
			t.Fatal(err)
		}
		// Started again in the same moment, it is given time to arrive.
		done := make(chan Rest, 1)
		go func() { rest, _ := r.TurnEnds(ctx, who("bob"), false); done <- rest }()
		time.Sleep(startTime / 2)
		go func() { _, _ = r.wait("bob", time.Minute) }()
		if rest := <-done; rest.Stopped {
			t.Error("a turn was held for a watcher that had just been started")
		}
		if err := r.SessionEnds(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if on, _ := r.Watched(r.number("bob")); on {
			// number asked as bob, so the session goes on; its old watcher is gone all the same.
			t.Error("the watcher outlived its session")
		}
	})
}

func TestASignalNobodyReactsTo(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		r.join("ann")
		r.join("eve")
		bob := r.join("bob")
		notes := func(name string) []Message {
			t.Helper()
			if err := r.Tidy(ctx); err != nil {
				t.Fatal(err)
			}
			return r.box(name).Messages
		}
		signal := func() {
			t.Helper()
			time.Sleep(time.Second)
			if s, err := r.wait("bob", 20*time.Minute); s == nil || err != nil {
				t.Fatalf("the signal: %+v, %v", s, err)
			}
		}
		if err := r.TurnBegins(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		if _, err := r.TurnEnds(ctx, who("bob"), false); err != nil {
			t.Fatal(err)
		}
		m := r.send("ann", Draft{To: []string{"bob"}, Body: "hello"})
		r.send("eve", Draft{To: []string{"bob"}, Body: "between us"})
		signal()
		time.Sleep(answerTime - time.Second)
		if l := notes("ann"); len(l) != 0 {
			t.Errorf("before the time is over ann has %+v", l)
		}
		time.Sleep(time.Second)
		want := fmt.Sprintf("@bob does not react: it was told of your message %d and did nothing since. It is read when that session runs again", m.ID)
		if l := notes("ann"); len(l) != 1 || l[0].Subject != want || !l[0].Wakes || l[0].Answers != m.ID {
			t.Errorf("ann has %+v, want %q about her own message alone", l, want)
		}
		if l := notes("ann"); len(l) != 1 {
			t.Errorf("ann is told %d times, want once", len(l))
		}
		stop, end := context.WithCancel(ctx)
		go func() { _, _ = r.Wait(stop, who("bob"), false) }()
		synctest.Wait()
		if on, _ := r.Watched(bob); on {
			t.Error("a watcher whose session does not react counts as listening")
		}
		if _, err := r.Me(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		if on, _ := r.Watched(bob); !on {
			t.Error("the session is back, and its watcher does not count")
		}
		end()

		// It did not read, is told again and does nothing again.
		signal()
		time.Sleep(answerTime)
		if l := notes("ann"); len(l) != 1 {
			t.Errorf("ann is told %d times of the same message, want once", len(l))
		}
		r.box("bob")

		// In a long turn silence says nothing.
		if err := r.TurnBegins(ctx, who("bob")); err != nil {
			t.Fatal(err)
		}
		had := len(r.box("eve").Messages)
		r.send("eve", Draft{To: []string{"bob"}, Body: "you too"})
		time.Sleep(turnLapse + time.Second)
		if s, err := r.wait("bob", time.Minute); s == nil || err != nil {
			t.Fatalf("the signal in a long turn: %+v, %v", s, err)
		}
		time.Sleep(2 * answerTime)
		if err := r.Tidy(ctx); err != nil {
			t.Fatal(err)
		}
		if l := r.box("eve").Messages; len(l) != had {
			t.Errorf("eve is told of an agent at work: %+v", l[had:])
		}

		// Of a tool that reports no turns, silence says little.
		r.join("cat")
		r.send("ann", Draft{To: []string{"cat"}, Body: "hello"})
		time.Sleep(time.Second)
		if s, err := r.wait("cat", time.Minute); s == nil || err != nil {
			t.Fatalf("cat's signal: %+v, %v", s, err)
		}
		time.Sleep(longTurn - time.Second)
		if l := notes("ann"); len(l) != 1 {
			t.Errorf("ann is told of cat too early: %+v", l)
		}
		time.Sleep(time.Second)
		if l := notes("ann"); len(l) != 2 {
			t.Errorf("ann has %d notes, want one of cat too", len(l))
		}
	})
}
