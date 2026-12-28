//go:build linux

package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// minutes runs a test in a bubble of its own time.
func minutes(t *testing.T, name string, test func(*lab)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLab(t)
			l.register("ann", "eve")
			test(l)
			l.end()
		})
	})
}

const holds = 55 * time.Second

func (l *lab) wait(exits bool) wire.Waited {
	l.t.Helper()
	return say[wire.Waited](l, "eve", "POST", "/api/events/wait", wire.Wait{WaitMS: wire.HoldMS(holds.Milliseconds()), Exits: exits})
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
		time.Sleep(askAgain + beat)
		if !l.idle("eve") {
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
	minutes(t, "a turn keeps a wake back for five minutes", func(l *lab) {
		began := time.Now()
		woken := l.watch()
		l.report("eve", wire.TurnStarted)
		l.send()
		after(l.t, began, woken, turnLasts)
	})
	minutes(t, "or until it ends", func(l *lab) {
		began := time.Now()
		woken := l.watch()
		l.report("eve", wire.TurnStarted)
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
	})
}

// deaf is a connection that takes what is written and brings nobody anything.
type deaf struct{ *httptest.ResponseRecorder }

func (deaf) FlushError() error { return errors.New("nobody is there") }

// "a wake is given once, and counted lost when it could not be handed over"
func TestWait_neverArrives(t *testing.T) {
	minutes(t, "the next one gets it", func(l *lab) {
		l.send()
		l.Handler().ServeHTTP(deaf{httptest.NewRecorder()}, l.request("eve", "POST", "/api/events/wait", wire.Wait{WaitMS: 1000}))
		if got := l.wait(false); got.Wake == "" {
			l.t.Error("the wake got lost, and there is no other")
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
	t.Run("its health hangs on it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l := newLab(t)
			healthy := func() int {
				w := httptest.NewRecorder()
				l.Healthz().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/healthz", nil))
				return w.Code
			}
			time.Sleep(10 * beat)
			if got := healthy(); got != http.StatusOK {
				t.Errorf("while it runs: %d", got)
			}
			l.end()
			time.Sleep(4 * beat)
			if got := healthy(); got != http.StatusServiceUnavailable {
				t.Errorf("minutes after it has stopped: %d", got)
			}
		})
	})
}
