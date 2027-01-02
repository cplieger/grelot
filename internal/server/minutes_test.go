//go:build linux

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// minutes runs a test in a bubble of its own time.
func minutes(t *testing.T, name string, test func(*lab), beats ...time.Duration) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLabIn(t, t.TempDir(), false, beats...)
			defer l.end()                // also when the test gives up, or the bubble waits for its goroutines
			time.Sleep(time.Millisecond) // whoever registers was not there before the start
			l.register("ann", "eve")
			test(l)
		})
	})
}

const holds = 55 * time.Second

// begins has a turn of eve begin, in a session that has reported the end of one before.
func (l *lab) begins() {
	l.t.Helper()
	l.report("eve", wire.TurnEnded)
	l.report("eve", wire.TurnStarted)
}

// wait is what the watcher of eve asks, again and again.
func (l *lab) wait(exits bool) wire.Waited {
	l.t.Helper()
	w := l.asks(holds)
	w.Exits = exits
	got := say[wire.Waited](l, "eve", "POST", "/api/events/wait", w)
	if got.Wake != "" {
		l.got.Store(got.Wake)
	}
	return got
}

func (l *lab) asks(long time.Duration) wire.Wait {
	return wire.Wait{StartedAt: l.began, WaitMS: wire.HoldMS(long.Milliseconds()), Got: wire.Mark(l.got.Load().(string))}
}

// watch waits in the background and gives when it was woken.
func (l *lab) watch() <-chan time.Time {
	woken := make(chan time.Time, 1)
	l.watchers.Go(func() {
		for l.wait(false).Wake == "" {
			select {
			case <-l.over:
				return
			default:
			}
		}
		woken <- time.Now()
	})
	synctest.Wait()
	return woken
}

func after(t *testing.T, since time.Time, woken <-chan time.Time, want time.Duration) {
	t.Helper()
	if got := (<-woken).Sub(since); got != want {
		t.Errorf("woken after %v, want %v", got, want)
	}
}

func TestWait_minutes(t *testing.T) {
	minutes(t, "with nothing new it ends when it said", func(l *lab) {
		began := time.Now()
		if got := l.wait(false); got.Wake != "" || time.Since(began) != holds {
			l.t.Errorf("after %v it ended with %+v", time.Since(began), got)
		}
	})
	minutes(t, "a watcher that asks again keeps its agent awake", func(l *lab) {
		for range 5 {
			l.wait(false)
			time.Sleep(askAgain - time.Second)
			if l.idle("eve") {
				l.t.Fatal("eve is idle, and its watcher only took its time")
			}
		}
	})
	minutes(t, "one that does not ask again is gone", func(l *lab) {
		l.wait(false)
		time.Sleep(askAgain - time.Second)
		if l.idle("eve") || l.stands("eve").IdleSince != nil {
			l.t.Error("a moment later nothing can wake eve")
		}
		time.Sleep(beat + time.Second)
		if !l.idle("eve") || l.stands("eve").IdleSince == nil {
			l.t.Error("nobody watches any more, and eve can be woken")
		}
		if got := say[wire.Held](l, "eve", "POST", "/api/events/hold", wire.EndOfTurn{}); !got.WatcherGone {
			l.t.Error("eve does not hear that its watcher is gone")
		}
		l.wait(false)
		if l.idle("eve") {
			l.t.Error("it is back, and eve is idle")
		}
	})
	minutes(t, "one that never ran is missed once, but not right after a start", func(l *lab) {
		gone := func() bool {
			l.t.Helper()
			return say[wire.Held](l, "eve", "POST", "/api/events/hold", wire.EndOfTurn{}).WatcherGone
		}
		if gone() {
			l.t.Error("the server has just started, and a watcher may be about to ask again")
		}
		time.Sleep(askAgain)
		if !gone() || gone() {
			l.t.Error("nobody watches, and eve hears it not once")
		}
		l.wait(true)
		if gone() {
			l.t.Error("a watcher has asked just now, and is gone")
		}
		l.report("eve", wire.SessionEnded)
		l.report("eve", wire.SessionStarted)
		time.Sleep(askAgain)
		if !gone() {
			l.t.Error("the session began again without a watcher, and eve does not hear it")
		}
	})
	minutes(t, "a turn keeps a wake back for five minutes", func(l *lab) {
		began := time.Now()
		woken := l.watch()
		l.begins()
		l.send()
		after(l.t, began, woken, turnHolds)
	})
	minutes(t, "not where nobody has said yet that one ended", func(l *lab) {
		woken := l.watch()
		l.report("eve", wire.TurnStarted)
		began := time.Now()
		l.send()
		after(l.t, began, woken, 0)
	})
	minutes(t, "or until it ends", func(l *lab) {
		began := time.Now()
		woken := l.watch()
		l.begins()
		l.send()
		time.Sleep(time.Minute)
		l.report("eve", wire.TurnEnded)
		after(l.t, began, woken, time.Minute)
	})
	minutes(t, "a page that nobody confirms wakes again", func(l *lab) {
		woken := l.watch()
		began := time.Now()
		l.send()
		after(l.t, began, woken, 0)
		woken = l.watch()
		say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil)
		after(l.t, began, woken, confirmed)
	})
	minutes(t, "behind a page that was confirmed the next news wakes at once", func(l *lab) {
		l.send()
		l.wait(false)
		page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
		say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
		woken := l.watch()
		began := time.Now()
		l.send()
		after(l.t, began, woken, 0)
	})
	minutes(t, "what a session left unread wakes it when it comes back", func(l *lab) {
		l.send()
		first := l.wait(false).Wake
		l.report("eve", wire.SessionEnded)
		time.Sleep(time.Hour)
		l.stands("eve")
		if next := l.wait(false).Wake; next == "" || next == first {
			l.t.Errorf("woken by %q, and before its end by %q", next, first)
		}
	})
	minutes(t, "a session that registers again is no longer over", func(l *lab) {
		l.report("eve", wire.SessionEnded)
		l.register("eve")
		if got := l.wait(false); got.Status == nil {
			l.t.Errorf("its watcher ends with %+v", got)
		}
	})
	minutes(t, "an open inbox brings the news itself", func(l *lab) {
		woken := l.watch()
		read := make(chan wire.Inbox, 1)
		go func() { read <- say[wire.Inbox](l, "eve", "GET", "/api/inbox?wait_ms=55000", nil) }()
		synctest.Wait()
		began := time.Now()
		l.send()
		if in := <-read; len(in.News) != 1 || time.Since(began) != 0 {
			l.t.Errorf("after %v the inbox holds %+v", time.Since(began), in.News)
		}
		after(l.t, began, woken, confirmed) // nobody has confirmed it
	})
	minutes(t, "an open inbox goes on while the store takes nothing", func(l *lab) {
		read := make(chan wire.Inbox, 1)
		go func() { read <- say[wire.Inbox](l, "eve", "GET", "/api/inbox?wait_ms=55000", nil) }()
		synctest.Wait()
		eve, err := l.store.Caller(l.t.Context(), l.session("eve"))
		if err != nil {
			l.t.Fatal(err)
		}
		l.full(func() {
			l.sessions.news(eve.ID) // it looks again
			synctest.Wait()
		})
		l.send()
		if in := <-read; len(in.News) != 1 {
			l.t.Errorf("the inbox holds %+v", in.News)
		}
	})
	minutes(t, "calls that hold the inbox open keep its agent awake", func(l *lab) {
		for range 5 {
			done := make(chan struct{})
			go func() { say[wire.Inbox](l, "eve", "GET", "/api/inbox?wait_ms=55000", nil); close(done) }()
			synctest.Wait()
			if l.idle("eve") {
				l.t.Error("its inbox is open, and eve is idle")
			}
			<-done
			time.Sleep(askAgain - time.Second)
			if l.idle("eve") {
				l.t.Error("eve is idle, and only took its time")
			}
		}
		time.Sleep(beat + time.Second)
		if !l.idle("eve") {
			l.t.Error("no inbox is open any more, and eve can be woken")
		}
	})
	minutes(t, "the end of the session ends an open inbox", func(l *lab) {
		code := make(chan int, 1)
		go func() {
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, l.request("eve", "GET", "/api/inbox?wait_ms=55000", nil))
			code <- w.Code
		}()
		synctest.Wait()
		l.report("eve", wire.SessionEnded)
		if got := <-code; got != http.StatusGone || !l.idle("eve") {
			l.t.Errorf("it ended with %d, and eve is idle: %t", got, l.idle("eve"))
		}
	})
}

// full lets no save of the store succeed until the lab opens it again.
func (l *lab) full(during func()) {
	l.t.Helper()
	undo := storetest.RefuseSaves(l.t, l.store.DB(), sqlitestore.ErrFull)
	defer undo()
	during()
}

// refused makes a report that the store cannot take.
func (l *lab) refused(who string, e wire.Event) {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request(who, "POST", "/api/lifecycle/report", wire.Report{Event: e}))
	if w.Code != http.StatusInsufficientStorage {
		l.t.Errorf("%s was not saved, and %s hears %d", e, who, w.Code)
	}
}

// "What could not be saved for a session is noted in memory, and the clockwork does it with
// its next round."
func TestFull_minutes(t *testing.T) {
	// inTurn is eve in a turn that a wake began, and gives the wake. Its watcher ended with it.
	inTurn := func(l *lab) string {
		l.t.Helper()
		l.send()
		wake := l.wait(true).Wake
		say[wire.Reported](l, "eve", "POST", "/api/lifecycle/report", wire.Report{Event: wire.TurnStarted, Wake: wire.Mark(wake)})
		return wake
	}
	anew := func(l *lab, before string) {
		l.t.Helper()
		began := time.Now()
		if next := l.wait(true).Wake; next == "" || next == before || time.Since(began) > 0 {
			l.t.Errorf("after %v woken by %q, and before the end by %q: the message is still unread", time.Since(began), next, before)
		}
	}
	minutes(t, "the end of a session", func(l *lab) {
		first := inTurn(l)
		l.full(func() { l.refused("eve", wire.SessionEnded) })
		time.Sleep(askAgain + beat)
		if !l.idle("eve") {
			l.t.Error("its session has ended with its turn, and eve can be woken")
		}
		l.stands("eve")
		anew(l, first)
	})
	minutes(t, "the end of a session that begins again at once", func(l *lab) {
		first := inTurn(l)
		l.full(func() { l.refused("eve", wire.SessionEnded) })
		l.report("eve", wire.SessionStarted)
		anew(l, first)
		time.Sleep(askAgain + beat)
		if !l.idle("eve") {
			l.t.Error("no turn runs and nobody watches, and eve can be woken")
		}
	})
	minutes(t, "the beginning of a session", func(l *lab) {
		first := inTurn(l)
		l.full(func() {
			l.refused("eve", wire.SessionEnded)
			l.refused("eve", wire.SessionStarted)
		})
		time.Sleep(beat)
		anew(l, first)
	})
	minutes(t, "the beginning of a turn", func(l *lab) {
		l.full(func() { l.refused("eve", wire.TurnStarted) })
	})
	minutes(t, "a page of the inbox", func(l *lab) {
		for range 2 {
			say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{To: wire.Names{"eve"}, Title: "for you", Text: wire.Text(strings.Repeat("a", 900))})
		}
		l.wait(false)
		var in wire.Inbox
		l.full(func() { in = say[wire.Inbox](l, "eve", "GET", "/api/inbox?bytes=1000", nil) })
		if len(in.News) != 1 || in.Left.Waking != 1 {
			l.t.Fatalf("a page of %d, and %+v left", len(in.News), in.Left)
		}
		say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)})
		select {
		case <-l.watch():
		case <-time.After(beat + time.Second):
			l.t.Error("what is left has not woken eve within the next round of the clockwork")
		}
	})
}

// "Who was woken and shows nothing for five minutes counts as idle, an hour where the
// tool reports no turns."
func TestNoReaction_minutes(t *testing.T) {
	// woken wakes eve, whose watcher goes on running.
	woken := func(l *lab) {
		l.t.Helper()
		first := l.watch()
		l.send()
		<-first
		l.watch()
	}
	minutes(t, "five minutes", func(l *lab) {
		l.report("eve", wire.TurnStarted)
		l.report("eve", wire.TurnEnded)
		woken(l)
		time.Sleep(reacts - time.Second)
		if l.idle("eve") {
			l.t.Error("idle before the five minutes are over")
		}
		time.Sleep(beat + time.Second)
		if !l.idle("eve") {
			l.t.Error("five minutes without a reaction, and it can be woken")
		}
		say[wire.Me](l, "eve", "GET", "/api/me", nil)
		if l.idle("eve") {
			l.t.Error("it is there again, its watcher runs, and it is idle")
		}
	})
	minutes(t, "an hour", func(l *lab) {
		woken(l)
		time.Sleep(reactsUnseen - time.Second)
		if l.idle("eve") {
			l.t.Error("idle before the hour is over")
		}
		time.Sleep(beat + time.Second)
		if !l.idle("eve") {
			l.t.Error("an hour without a reaction, and it can be woken")
		}
	})
	minutes(t, "a reaction", func(l *lab) {
		l.report("eve", wire.TurnEnded)
		woken(l)
		time.Sleep(time.Minute)
		l.report("eve", wire.TurnStarted)
		time.Sleep(reacts + beat)
		if l.idle("eve") {
			l.t.Error("it reacted, and counts as idle")
		}
		l.counts("nudges_unanswered_total 0")
	})
}

// counts fails unless the numbers say this.
func (l *lab) counts(want string) {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.Metrics().ServeHTTP(w, httptest.NewRequestWithContext(l.t.Context(), "GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "grelot_"+want) {
		l.t.Errorf("the numbers do not say %s", want)
	}
}

// "Is the last one given another, it is given again, with the same number, at most once
// more."
func TestWait_neverArrives(t *testing.T) {
	// cut makes a call of the watcher whose answer nobody gets, and says what stood in it.
	cut := func(l *lab) string {
		l.t.Helper()
		return say[wire.Waited](l, "eve", "POST", "/api/events/wait", l.asks(time.Second)).Wake
	}
	minutes(t, "it is given once more", func(l *lab) {
		l.send()
		first := cut(l)
		if again := cut(l); again == "" || again != first {
			l.t.Errorf("the wake %q was lost, and the next is %q", first, again)
		}
		if third := cut(l); third != "" {
			l.t.Errorf("a third time: %q", third)
		}
		say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil)
		time.Sleep(confirmed)
		if next := cut(l); next == "" || next == first {
			l.t.Errorf("behind an inbox that nobody confirmed the wake is %q, want another one than %q", next, first)
		}
	})
	minutes(t, "not to one that has it", func(l *lab) {
		l.send()
		l.wait(false)
		if got := l.wait(false); got.Wake != "" {
			l.t.Errorf("a second wake: %q", got.Wake)
		}
	})
	minutes(t, "not after a reaction", func(l *lab) {
		l.send()
		cut(l)
		say[wire.Me](l, "eve", "GET", "/api/me", nil)
		if got := cut(l); got != "" {
			l.t.Errorf("eve has called since, and is woken again: %q", got)
		}
	})
}

// "An agent whose turn is reported as running and began less than an hour ago is neither
// idle nor without reaction."
func TestLongTurn_minutes(t *testing.T) {
	// taken is what another session hears that wants the name of eve.
	taken := func(l *lab) int {
		l.t.Helper()
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, l.request("another", "POST", "/api/register", wire.Register{Name: "eve", Description: "works"}))
		return w.Code
	}
	works := func(l *lab, what string) {
		l.t.Helper()
		if l.idle("eve") || taken(l) != http.StatusConflict {
			l.t.Errorf("%s: eve is idle: %t, and another session that wants its name gets %d", what, l.idle("eve"), taken(l))
		}
	}
	minutes(t, "its wake in the middle brought no reaction", func(l *lab) {
		woken := l.watch()
		l.begins()
		l.send()
		<-woken
		l.watch()
		time.Sleep(12*time.Minute - turnHolds)
		works(l, "after twelve minutes")
		time.Sleep(47*time.Minute + beat - time.Second)
		works(l, "just within the hour")
		l.counts("nudges_unanswered_total 0")
		time.Sleep(beat + time.Second)
		if !l.idle("eve") {
			l.t.Error("behind the hour the tool may have broken down, and eve is not idle")
		}
	})
	minutes(t, "its watcher ended with that", func(l *lab) {
		l.report("eve", wire.TurnStarted)
		l.send()
		for l.wait(true).Wake == "" {
		}
		time.Sleep(20 * time.Minute)
		works(l, "without a watcher")
		l.report("eve", wire.TurnEnded)
		if !l.idle("eve") {
			l.t.Error("its turn is over, no watcher runs, and eve can be woken")
		}
	})
}

// "When an agent speaks and its description looks old (a day), the answer asks once":
// neither its helper is asked, nor a program that reads by itself.
func TestStatus_asks(t *testing.T) {
	minutes(t, "the agent itself", func(l *lab) {
		time.Sleep(23 * time.Hour)
		l.stands("eve")
		time.Sleep(time.Hour)
		asked := func(method, path string, body any, name, value string) []wire.Ask {
			l.t.Helper()
			r := l.request("eve", method, path, body)
			r.Header.Set(name, value)
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, r)
			var got struct {
				Status *wire.Status `json:"status"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Status == nil {
				l.t.Fatalf("%s: %d %v\n%s", path, w.Code, err, w.Body)
			}
			return got.Status.Asks
		}
		if got := asked("GET", "/api/me", nil, "Wire-Passive", "?1"); got != nil {
			l.t.Errorf("a program that reads by itself is asked %v", got)
		}
		if got := asked("GET", "/api/agents", nil, wire.HeaderAs, "reader"); got != nil {
			l.t.Errorf("its helper is asked %v", got)
		}
		if got := asked("POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}, wire.HeaderAs, "reader"); got != nil {
			l.t.Errorf("its helper is asked %v when it posts", got)
		}
		if got := l.stands("eve").Asks; !slices.Equal(got, []wire.Ask{wire.AskDescription}) {
			l.t.Errorf("eve is asked %v, want about its description", got)
		}
	}, slow)
}

// "A turn is held once for each wake that is unread", so one that nobody reads holds no second turn.
func TestHold_once(t *testing.T) {
	minutes(t, "each wake", func(l *lab) {
		held := func(last bool) bool {
			l.t.Helper()
			return say[wire.Held](l, "eve", "POST", "/api/events/hold", wire.EndOfTurn{Last: last}).Hold
		}
		say[wire.Me](l, "eve", "POST", "/api/me/change", wire.ChangeMe{Paths: wire.Places{{Path: "/x"}}})
		say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "quiet"})
		if held(false) {
			l.t.Error("held for what does not wake")
		}
		l.send()
		if held(true) || !held(false) || held(false) {
			l.t.Error("one thing that wakes does not hold just one turn, and none that ends in any case")
		}
		l.report("eve", wire.TurnStarted)
		say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Everyone: true, Title: "for all"})
		if !held(false) || held(false) {
			l.t.Error("the next one does not hold one more")
		}
	})
}

// "At most 30 new items a minute from one agent with its helpers, a tree counts as one."
func TestPosts_minutes(t *testing.T) {
	minutes(t, "a loop", func(l *lab) {
		key := ""
		post := func(who, helper string, n wire.NewItem) *httptest.ResponseRecorder {
			l.t.Helper()
			r := l.request(who, "POST", "/api/items", n)
			if key != "" {
				r.Header.Set("Idempotency-Key", key)
			}
			if helper != "" {
				r.Header.Set(wire.HeaderAs, helper)
			}
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, r)
			return w
		}
		small := wire.NewItem{Path: "/x", Title: "t"}
		tree := wire.NewItem{Path: "/x", Title: "t", Inside: wire.Parts{{Word: "a", Title: "a"}, {Word: "b", Title: "b"}}}
		if got := post("eve", "", wire.NewItem{To: wire.Names{"nobody"}, Title: "t"}); got.Code != http.StatusNotFound {
			l.t.Fatalf("to nobody: %d", got.Code)
		}
		for i := range 29 {
			n, helper := small, ""
			if i%2 == 0 {
				n, helper = tree, "scout"
			}
			if i == 1 {
				time.Sleep(20*time.Second + time.Millisecond)
			}
			if got := post("eve", helper, n); got.Code != http.StatusCreated {
				l.t.Fatalf("post %d: %d\n%s", i+1, got.Code, got.Body)
			}
		}
		key = `"` + strings.Repeat("sentinel", 4) + `"`
		for range 5 { // the thirtieth, sent again and again
			if got := post("eve", "", small); got.Code != http.StatusCreated {
				l.t.Fatalf("sent again: %d\n%s", got.Code, got.Body)
			}
		}
		key = ""
		if got := post("eve", "scout", small); got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") != "40" || !strings.Contains(got.Body.String(), "too_many_posts") {
			l.t.Errorf("one more: %d, again after %q\n%s", got.Code, got.Header().Get("Retry-After"), got.Body)
		}
		if got := post("ann", "", small); got.Code != http.StatusCreated {
			l.t.Errorf("another agent: %d", got.Code)
		}
		time.Sleep(40 * time.Second)
		if one, two := post("eve", "", small), post("eve", "", small); one.Code != http.StatusCreated || two.Code != http.StatusTooManyRequests {
			l.t.Errorf("a minute after the first of them: %d and %d, want room for one", one.Code, two.Code)
		}
	})
}

// "500 waiting calls for each key": one more is told when to come again.
func TestHold_minutes(t *testing.T) {
	minutes(t, "a machine with all its waits open", func(l *lab) {
		code := func(path string) int {
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, l.request("ann", "GET", path, nil))
			return w.Code
		}
		for range people.Holds {
			go code("/api/inbox?wait_ms=55000")
		}
		synctest.Wait()
		w := httptest.NewRecorder()
		if l.Handler().ServeHTTP(w, l.request("ann", "GET", "/api/inbox?wait_ms=1", nil)); w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
			l.t.Errorf("one more that waits: %d %v", w.Code, w.Header())
		}
		if got := code("/api/me"); got != http.StatusOK {
			l.t.Errorf("one that does not wait: %d", got)
		}
		time.Sleep(holds)
		synctest.Wait()
		if got := code("/api/inbox?wait_ms=1"); got != http.StatusOK {
			l.t.Errorf("afterwards: %d", got)
		}
	})
}

func TestRun_minutes(t *testing.T) {
	minutes(t, "a message goes when its time is over", func(l *lab) {
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "short", KeepMS: 60_000})
		time.Sleep(3 * beat)
		w := httptest.NewRecorder()
		l.Handler().ServeHTTP(w, l.request("ann", "GET", "/api/items/1", nil))
		if p.Item.ID != 1 || w.Code != http.StatusNotFound {
			l.t.Errorf("item %d is still there: %d", p.Item.ID, w.Code)
		}
	})
	minutes(t, "what was taken back leaves the file in the night", func(l *lab) {
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "a key"})
		say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", p.Item.ID), wire.DropItem{})
		night := rule.Night(time.Now().UTC())
		time.Sleep(time.Until(night) + 2*beat)
		synctest.Wait()
		var at []time.Time
		for line := range strings.Lines(l.log.String()) {
			var said struct {
				Time time.Time
				Msg  string
			}
			if err := json.Unmarshal([]byte(line), &said); err != nil {
				l.t.Fatal(err)
			}
			if strings.HasPrefix(said.Msg, "store.rewrite") {
				at = append(at, said.Time)
			}
		}
		if len(at) != 1 || at[0].Before(night) || at[0].After(night.Add(beat)) {
			l.t.Errorf("it was written anew at %v, want once, at %v or in the minute after it", at, night)
		}
	})
	t.Run("its health hangs on it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLab(t)
			w := httptest.NewRecorder()
			healthy := func() int {
				w = httptest.NewRecorder()
				l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/healthz", nil))
				return w.Code
			}
			time.Sleep(10 * beat)
			if got := healthy(); got != http.StatusOK {
				t.Errorf("while it runs: %d", got)
			}
			l.end()
			time.Sleep(4 * beat)
			if got := healthy(); got != http.StatusServiceUnavailable || w.Header().Get("Health-Failing") != "clock_failing" {
				t.Errorf("minutes after it has stopped: %d of %q", got, w.Header().Get("Health-Failing"))
			}
		})
	})
	minutes(t, "and on one message that cannot end, after three rounds", func(l *lab) {
		p := say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t", KeepMS: 60_000})
		if err := l.store.DB().Save(l.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
			_, err := tx.ExecContext(ctx, "create trigger item before delete on items begin select raise(abort, 'it fails'); end")
			return err
		}); err != nil {
			l.t.Fatal(err)
		}
		time.Sleep(2*beat + time.Second)
		synctest.Wait()
		w := httptest.NewRecorder()
		l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(l.t.Context(), "GET", "/healthz", nil))
		if said := fmt.Sprintf("%d: ", p.Item.ID); w.Code != http.StatusOK || !strings.Contains(l.log.String(), "clock.pass.failed") || !strings.Contains(l.log.String(), said) {
			l.t.Errorf("one of all fails: %d, and the log has %q: %t", w.Code, said, strings.Contains(l.log.String(), said))
		}
		time.Sleep(2 * beat)
		synctest.Wait()
		if code, says := l.health(); code != http.StatusServiceUnavailable {
			l.t.Errorf("it fails for ever: %d %s", code, says)
		}
	})
	minutes(t, "and on the store", func(l *lab) {
		storetest.RefuseSaves(l.t, l.store.DB(), sqlitestore.ErrFull)
		time.Sleep(2*beat + time.Second)
		synctest.Wait()
		w := httptest.NewRecorder()
		l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(l.t.Context(), "GET", "/healthz", nil))
		if failing := w.Header().Get("Health-Failing"); w.Code != http.StatusServiceUnavailable || !strings.HasPrefix(failing, "store") || !strings.Contains(l.log.String(), "clock.pass.failed") {
			l.t.Errorf("a store that takes nothing: %d of %q\n%s", w.Code, failing, l.log)
		}
	})
}

func TestSessions_give(t *testing.T) {
	now := time.Now()
	on := store.Session{Machine: 1, Tool: "claude", ID: "eve"}
	for name, b := range map[string]struct {
		meanwhile func(*sessions)
		given     bool
	}{
		"nothing happened":              {func(*sessions) {}, true},
		"a newer wait has come":         {func(s *sessions) { s.open(on, now) }, false},
		"the session has ended":         {func(s *sessions) { s.end(on) }, false},
		"a page was given out":          {func(s *sessions) { s.gave(on, true) }, false},
		"a turn has begun":              {func(s *sessions) { s.turn(on, false); s.turn(on, true) }, false},
		"somebody holds the inbox open": {func(s *sessions) { s.holds(on) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessions(func() time.Time { return now })
			w, _ := s.open(on, now)
			if l := s.outlook(on, w); !l.at.IsZero() || l.replaced || l.ended {
				t.Fatalf("a new wait: %+v, want that it can ask for a wake", l)
			}
			b.meanwhile(s)
			wake := store.Wake{Number: 1}
			if got := w.give(wake, false) == 1; got != b.given {
				t.Errorf("the wake was given: %t, want %t", got, b.given)
			}
			if again := w.again(wakeOf(wake)); again == b.given {
				t.Errorf("it has to go out once more: %t, and was given: %t", again, b.given)
			}
		})
	}
}

// A page of the inbox is on its way, and a watcher asks at the same moment: what is on
// the page does not wake once more.
func TestInbox_doesNotWake_Concurrent(t *testing.T) {
	minutes(t, "a hundred times", func(l *lab) {
		for i := range 100 {
			time.Sleep(2 * time.Second) // thirty in a minute
			l.send()
			if got := l.wait(false); got.Wake == "" {
				l.t.Fatal("no wake")
			}
			next := make(chan wire.Waited, 1)
			go func() { next <- say[wire.Waited](l, "eve", "POST", "/api/events/wait", l.asks(time.Second)) }()
			page := say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page
			if got := <-next; got.Wake != "" {
				l.t.Fatalf("round %d: woken by what the page holds", i)
			}
			say[wire.Said](l, "eve", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)})
		}
	})
}

// A wake that the store has given to a wait goes to the newer one that has come
// meanwhile, under the same number.
func TestWait_replacedMeanwhile(t *testing.T) {
	minutes(t, "the newer one wakes", func(l *lab) {
		older, _ := l.sessions.open(l.session("eve"), l.began)
		l.send()
		wake, err := l.store.Wake(l.t.Context(), l.session("eve"), false)
		if err != nil || wake.Number == 0 {
			l.t.Fatal(wake, err)
		}
		woken, began := l.watch(), time.Now()
		if older.give(wake, false) != 0 {
			l.t.Error("the older one gets it")
		}
		after(l.t, began, woken, 0)
		if got := l.got.Load(); got != wakeOf(wake) {
			l.t.Errorf("the newer one got %v, want %v", got, wake)
		}
	})
}

// "The look at the stop comes before a wake is picked": what is due then is there after the
// next start, and nobody thinks that the agent has it.
func TestWait_whileItStops(t *testing.T) {
	minutes(t, "no wake is taken", func(l *lab) {
		c := l.on.config()
		c.Sealer, c.Logger = sealed.NewEphemeral(), slog.New(slog.DiscardHandler)
		stops, err := New(c)
		if err != nil {
			l.t.Fatal(err)
		}
		l.send()
		stops.stop()
		w := httptest.NewRecorder()
		port(stops).ServeHTTP(w, l.request("eve", "POST", "/api/events/wait", l.asks(time.Second)))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"stopping"`) || strings.Contains(w.Body.String(), `"wake"`) {
			l.t.Errorf("the wait ended with %d\n%s", w.Code, w.Body)
		}
		if wake, err := l.store.Wake(l.t.Context(), l.session("eve"), false); err != nil || wake.Number != 1 {
			l.t.Errorf("the next wake is %v, %v, want the first", wake, err)
		}
	})
}

// "each wait carries when its watcher started; one that is older than the newest seen is
// replaced"
func TestSessions_open(t *testing.T) {
	began := time.Now()
	on := store.Session{Machine: 1, Tool: "claude", ID: "eve"}
	for name, b := range map[string]struct {
		before  func(*sessions)
		refused errcode.Code
	}{
		"the first":                     {func(*sessions) {}, ""},
		"the same one asks again":       {func(s *sessions) { s.open(on, began) }, ""},
		"it started later":              {func(s *sessions) { s.open(on, began.Add(-1)) }, ""},
		"a later one waits":             {func(s *sessions) { s.open(on, began.Add(1)) }, codeReplaced},
		"a later one is about to again": {func(s *sessions) { w, _ := s.open(on, began.Add(1)); w.close() }, codeReplaced},
		"a later one is gone": {func(s *sessions) {
			w, _ := s.open(on, began.Add(1))
			w.close()
			s.settled(on, store.Wake{})
		}, ""},
		"the session has ended": {func(s *sessions) { s.end(on) }, codeEnded},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSessions(time.Now)
			b.before(s)
			w, refused := s.open(on, began)
			if refused != b.refused || (w == nil) != (refused != "") {
				t.Errorf("open() = %v, %q, want %q", w, refused, b.refused)
			}
			if w != nil && s.outlook(on, w).replaced {
				t.Error("it does not serve the session")
			}
		})
	}
}

// A wait that was about to begin when the end of its session was reported leaves nobody
// watched.
func TestWait_endedMeanwhile(t *testing.T) {
	minutes(t, "eve is idle", func(l *lab) {
		code := make(chan int, 1)
		go func() {
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, l.request("eve", "POST", "/api/events/wait", l.asks(time.Second)))
			code <- w.Code
		}()
		synctest.Wait()
		l.sessions.end(l.session("eve"))
		if got := <-code; got != http.StatusGone || !l.idle("eve") {
			l.t.Errorf("it ended with %d, and eve is idle: %t", got, l.idle("eve"))
		}
	})
}
