//go:build linux

package main_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// The README says how much memory the server needs, at rest and with a hundred agents at work. The program of the other tests looks
// for races and needs far more.
func TestMemory(t *testing.T) {
	page, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	says := regexp.MustCompile(`needs about (\d+) MB of memory, and about (\d+) MB while 100 agents`).FindSubmatch(page)
	if says == nil {
		t.Fatal("the README has no sentence about the memory")
	}
	r := start(t, nobody(t), plainly)
	atMost := func(when string, said []byte) {
		t.Helper()
		most, _ := strconv.Atoi(string(said))
		if is := r.memory(); is > most*5/4 {
			t.Errorf("%s it has needed %d MB, and the README says about %d", when, is, most)
		} else {
			t.Logf("%s: %d MB of %d", when, is, most)
		}
	}
	atMost("at rest", says[1])

	b := r.browser()
	b.setUp("")
	var keys []header // one alone may not call as often as all these together
	for i := range 5 {
		keys = append(keys, withKey(b.key(fmt.Sprintf("machine-%d", i))))
	}
	var waits, work sync.WaitGroup
	ctx, stop := context.WithCancel(t.Context())
	for i := range 100 {
		a, key := r.on("", fmt.Sprintf("agent-%d", i)), keys[i%len(keys)]
		place := wire.Path(fmt.Sprintf("/workspace/p%d", i%5))
		ask[wire.Me](a, "POST", "/api/register", wire.Register{Name: wire.Name(a.session[len("claude:"):]), Description: "works", Paths: wire.Places{{Path: place}}}, key)
		waits.Go(func() {
			for ctx.Err() == nil {
				_, _ = a.send(ctx, "GET", "/api/inbox?wait_ms=55000", nil, key)
				select {
				case <-ctx.Done():
				case <-time.After(time.Second): // what it has not read yet answers at once
				}
			}
		})
		work.Go(func() {
			for range 10 {
				if got, err := a.send(t.Context(), "POST", "/api/items", wire.NewItem{Path: place, Title: "a title", Text: wire.Text(strings.Repeat("What came of it. ", 100))}, key); err != nil || got.status > 299 {
					t.Errorf("a post: %v %d", err, got.status)
				}
				_, _ = a.send(t.Context(), "GET", "/api/items?at=/workspace/p1", nil, key)
			}
		})
	}
	work.Wait()
	stop()
	waits.Wait()
	atMost("with 100 agents", says[2])
	r.stop()
}

// memory is the most that the program has needed so far, in MB.
func (r *running) memory() int {
	r.t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", r.cmd.Process.Pid))
	if err != nil {
		r.t.Fatal(err)
	}
	most := regexp.MustCompile(`VmHWM:\s+(\d+) kB`).FindSubmatch(raw)
	if most == nil {
		r.t.Fatalf("no VmHWM in %s", raw)
	}
	kb, _ := strconv.Atoi(string(most[1]))
	return kb / 1000
}
