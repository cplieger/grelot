//go:build linux

package server

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/grelot/internal/wire"
)

// A machine that calls too often is refused before any handler runs, and the log says which one it was.
func TestLog_keyRate(t *testing.T) {
	limit, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	log := &output{}
	k := keyRate{limit, &Server{log: slog.New(slog.NewJSONHandler(log, nil))}}
	for i, want := range []bool{true, false} {
		if _, ok := k.Take("machine:one"); ok != want {
			t.Errorf("call %d is taken: %t", i+1, ok)
		}
	}
	if got := log.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, `"msg":"calls.call.refused","code":"rate_limited","key":"machine:one"`) {
		t.Errorf("the log says %q", got)
	}
}

// What only the time brings: a wake that did not arrive goes out again, nobody reacts to it, and another session takes the name.
func TestLog_wakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(time.Millisecond)
		l.register("ann", "eve")
		l.send()
		time.Sleep(2 * time.Second)
		l.wait(false)
		l.got.Store("") // it did not arrive
		l.wait(false)
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		say[wire.Me](l, "another", "POST", "/api/register", wire.Register{Name: "eve", Description: "works"})
		for _, want := range []string{
			`"msg":"agents.agent.woken","agent":"eve","via":"watcher","attempt":"first","new":1,"item_id":1,"delay_seconds":2`,
			`"msg":"agents.agent.woken","agent":"eve","via":"watcher","attempt":"repeat","new":1,"item_id":1,"delay_seconds":2`,
			`"msg":"agents.agent.unanswered","agent":"eve"`,
			`"msg":"agents.name.moved","agent":"eve"`,
		} {
			if n := strings.Count(l.log.String(), want); n != 1 {
				t.Errorf("%s stands %d times in\n%s", want, n, l.log.String())
			}
		}
	})
}

// The clock says by when its next round has to be over, how old what wakes is, and how often it could not do its work.
func TestNumbers_clock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(beat + time.Second)
		synctest.Wait()
		last := time.Now().Add(-time.Second)
		l.counts(fmt.Sprintf("clock_last_success_timestamp_seconds %d", last.Unix()))
		l.counts(fmt.Sprintf("clock_deadline_timestamp_seconds %d", last.Add(2*beat).Unix()))
		l.register("ann", "eve")
		l.send()
		l.counts("unread_oldest_seconds 0")
		time.Sleep(30 * time.Second)
		l.counts("unread_oldest_seconds 30")
		stored(l, "create trigger busy before update on clock begin select raise(abort, 'it fails'); end")
		time.Sleep(2 * beat)
		synctest.Wait()
		l.counts("clock_failures_total 2")
		l.counts(fmt.Sprintf("clock_last_success_timestamp_seconds %d", last.Unix()))
		stored(l, "drop trigger busy")
	})
}

// Two calls that hold the inbox of one agent open are answered by the same item: it was woken once.
func TestLog_twoInboxes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLab(t)
		defer l.end()
		time.Sleep(time.Millisecond)
		l.register("ann", "eve")
		var both sync.WaitGroup
		for range 2 {
			both.Go(func() {
				if in := say[wire.Inbox](l, "eve", "GET", "/api/inbox?wait_ms=50000", nil); len(in.News) != 1 {
					t.Errorf("one of them has %d", len(in.News))
				}
			})
		}
		synctest.Wait()
		l.send()
		both.Wait()
		l.counts(`nudges_total{attempt="first",via="inbox"} 1`)
		if n := strings.Count(l.log.String(), `"via":"inbox"`); n != 1 {
			t.Errorf("the log says it %d times", n)
		}
	})
}
