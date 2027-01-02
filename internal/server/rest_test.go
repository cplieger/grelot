//go:build linux

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// A server where nothing happens writes nothing into its log, however many watchers wait and minutes pass.
func TestLog_atRest(t *testing.T) {
	minutes(t, "an hour", func(l *lab) {
		l.watch()
		l.log.Reset()
		time.Sleep(time.Hour)
		synctest.Wait()
		for line := range strings.Lines(l.log.String()) {
			if !strings.Contains(line, `"msg":"access.sweep.`) { // access tells of each, once an hour
				l.t.Errorf("it says\n%s", line)
			}
		}
	})
	minutes(t, "a stop in the middle of a round", func(l *lab) {
		ctx, stop := context.WithCancel(l.t.Context())
		stop()
		l.log.Reset()
		l.pass(ctx)
		_, _ = l.ends(ctx) // it can also stop after a round has begun
		if code, says := l.health(); faults.MatchString(l.log.String()) || code != http.StatusOK {
			l.t.Errorf("its health is %d %s, and it says\n%s", code, says, l.log)
		}
	})
}

func TestSessions_rest(t *testing.T) {
	now := time.Now()
	on := store.Session{Machine: 1, Tool: "claude", ID: "eve"}
	s := newSessions(func() time.Time { return now })
	t.Run("two calls hold the inbox open, and one ends", func(t *testing.T) {
		one, two := s.holds(on), s.holds(on)
		w, _ := s.open(on, now)
		changed := s.outlook(on, w).changed
		one()
		if l := s.outlook(on, w); l.at.IsZero() {
			t.Error("a wake goes out beside the call that is still open")
		}
		two()
		if l := s.outlook(on, w); !l.at.IsZero() {
			t.Errorf("no call is open, and no wake goes out until %v", l.at)
		}
		select {
		case <-changed:
		default:
			t.Error("the watcher does not hear that it can wake now")
		}
	})
	t.Run("a watcher that ends with its wake, and another one came before", func(t *testing.T) {
		old, _ := s.open(on, now)
		next, _ := s.open(on, now)
		if old.give(store.Wake{Number: 7}, true) != 0 || s.all[on].exited {
			t.Error("the newer one counts as ended")
		}
		if next.give(store.Wake{Number: 7}, true) != 1 || !s.all[on].exited {
			t.Error("the newer one has given the wake, and ends with it")
		}
	})
	t.Run("a watcher comes between the look at a wake and its send", func(t *testing.T) {
		on, wake := store.Session{Machine: 1, Tool: "claude", ID: "pushed"}, store.Wake{Number: 7}
		p := s.pushes(on, 5)
		if !p.tries(wake) {
			t.Fatal("a new wake does not go out")
		}
		p.fails(now, false) // its tool was busy, and is asked once more at once
		w, _ := s.open(on, now)
		if w.give(wake, false) != 1 {
			t.Fatal("the watcher does not get what the tool did not take")
		}
		if p.tries(wake) {
			t.Error("the tool gets the wake that the watcher has")
		}
		if w.again(wakeOf(wake)) {
			t.Error("the watcher has the wake, and it goes out once more")
		}
		if !p.tries(store.Wake{Number: 8}) {
			t.Error("the next wake does not go out")
		}
	})
	t.Run("a session without a sign for a day", func(t *testing.T) {
		gone := store.Session{Machine: 1, Tool: "claude", ID: "gone"}
		s.back(gone, 5)
		now = now.Add(24*time.Hour - time.Second)
		s.due()
		if s.all[gone] == nil {
			t.Error("forgotten within the day")
		}
		now = now.Add(time.Second)
		s.due()
		if s.all[gone] != nil || s.all[on] == nil {
			t.Error("the one is still known, or the one with a watcher is not")
		}
	})
}

// "Sent again with the same key within ten minutes it is there once", and behind them it is a new post.
func TestPost_keyLasts(t *testing.T) {
	minutes(t, "ten minutes", func(l *lab) {
		post := func(n wire.NewItem) (int, string) {
			r := l.request("ann", "POST", "/api/items", n)
			r.Header.Set("Idempotency-Key", `"`+strings.Repeat("sentinel", 4)+`"`)
			w := httptest.NewRecorder()
			l.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusCreated {
				return w.Code, w.Body.String()
			}
			return w.Code, w.Header().Get("Location")
		}
		n := wire.NewItem{To: wire.Names{"late"}, Title: "t"}
		if code, _ := post(n); code != http.StatusNotFound {
			l.t.Fatalf("to nobody: %d", code)
		}
		l.register("late")
		if code, _ := post(n); code != http.StatusNotFound {
			l.t.Errorf("the same call again: %d, want its first answer", code)
		}
		time.Sleep(15 * time.Minute) // the ten, and what a call may take
		code, first := post(n)
		if code != http.StatusCreated {
			l.t.Fatalf("a while behind a refusal: %d %s", code, first)
		}
		time.Sleep(10*time.Minute - time.Second)
		if _, again := post(n); again != first {
			l.t.Errorf("within ten minutes it is %s, want %s", again, first)
		}
		time.Sleep(5 * time.Minute)
		if _, next := post(n); next == first {
			l.t.Error("behind them it is still the first one")
		}
	})
}
