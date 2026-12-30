//go:build linux

package main_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/wire"
)

// waited is how a wait ended.
type waited struct {
	wire.Waited
	err    error
	code   string
	status int
}

// watch opens a wait and gives the end of it. It returns once the server counts the agent
// as watched.
func (a agent) watch(ctx context.Context, w wire.Wait) <-chan waited {
	a.r.t.Helper()
	end := make(chan waited, 1)
	go func() {
		got, err := a.send(ctx, "POST", "/api/events/wait", w)
		out := waited{err: err}
		if err == nil {
			out.status = got.status
			if got.status == http.StatusOK {
				out.Waited = read[wire.Waited](a.r.t, got.body)
			} else if e, err := httpwire.DecodeEnvelope(got.body); err == nil {
				out.code = string(e.Code)
			}
		}
		end <- out
	}()
	return end
}

// until asks again and again until something is so, for what a call before it does while
// it is held open.
func until(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !is(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("it does not come to this: %s", what)
		}
	}
}

func (a agent) watched(name string) bool {
	a.r.t.Helper()
	l := ask[page[wire.Agent]](a, "GET", "/api/agents?name="+name, nil)
	return len(l.Items) == 1 && l.Items[0].IdleSince == nil
}

func (a agent) ends(end <-chan waited, code string) {
	a.r.t.Helper()
	select {
	case got := <-end:
		if got.err != nil || got.code != code || (code == "") != (got.status == http.StatusOK) {
			a.r.t.Errorf("the wait of %s ended with %+v, want %q", a.session, got, code)
		}
	case <-time.After(20 * time.Second):
		a.r.t.Fatalf("the wait of %s is still open", a.session)
	}
}

var long = wire.Wait{WaitMS: 55_000}

// A watcher waits, something is sent to its agent, and that wakes it: once.
func TestWatcher(t *testing.T) {
	c := newCast(t)
	end := c.eve.watch(t.Context(), long)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	p := c.ann.post(wire.NewItem{To: wire.Names{"eve", "joe"}})
	if !slices.Equal(p.Woken, []string{"eve"}) || len(p.CannotBeWoken) != 1 || p.CannotBeWoken[0].Name != "joe" {
		t.Errorf("heard by %+v", p)
	}
	got := <-end
	if got.err != nil || got.Wake == "" || got.Status.Waking != 1 || got.Status.IdleSince != nil {
		t.Fatalf("the wait ended with %+v, %+v", got, got.Status)
	}
	if again := <-c.eve.watch(t.Context(), long); again.Wake != got.Wake { // it names none, so it never got this one
		t.Fatalf("the wake was lost, and the next is %+v", again)
	}
	has := long
	has.Got = wire.Mark(got.Wake)
	next := c.eve.watch(t.Context(), has)
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	if page := c.eve.inbox(); len(page.News) != 2 {
		t.Errorf("the inbox holds %v", newsOf(page))
	}
	select {
	case got := <-next:
		if got.Wake != "" {
			t.Errorf("a second wake before the inbox was confirmed: %+v", got)
		}
		next = c.eve.watch(t.Context(), has) // its time had run out
	default:
	}
	c.eve.reads()
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	if got := <-next; got.Wake == "" {
		t.Errorf("after its inbox nothing wakes eve: %+v", got)
	}
}

// "the newest watcher of a session serves it ... who ends says so"
func TestWatcher_ends(t *testing.T) {
	c := newCast(t)
	first := c.eve.watch(t.Context(), long)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	newer := long
	newer.StartedAt = time.Now()
	second := c.eve.watch(t.Context(), newer)
	c.eve.ends(first, "replaced")
	c.eve.ends(c.eve.watch(t.Context(), long), "replaced") // the older one asks again
	if !c.ann.watched("eve") {
		t.Error("the newer watcher runs, and nothing can wake eve")
	}

	ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", wire.Report{Event: wire.SessionEnded})
	c.eve.ends(second, "ended")
	if c.ann.watched("eve") {
		t.Error("the session has ended, and eve can be woken")
	}
	c.eve.ends(c.eve.watch(t.Context(), newer), "ended")
	if c.ann.watched("eve") {
		t.Error("a watcher that is left of it brought the session back")
	}
	c.eve.inbox() // a command does
	third := c.eve.watch(t.Context(), newer)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	ask[wire.Me](c.eve, "POST", "/api/me/change", wire.ChangeMe{Name: "eva"})
	c.ann.post(wire.NewItem{To: wire.Names{"eva"}})
	c.eve.ends(third, "")
}

// Whoever hangs up while it waits gets no wake, and the next one does.
func TestWatcher_hangsUp(t *testing.T) {
	c := newCast(t)
	ctx, hangUp := context.WithCancel(t.Context())
	end := c.eve.watch(ctx, long)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	hangUp()
	if got := <-end; got.err == nil {
		t.Fatalf("it did not hang up: %+v", got)
	}
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	if got := <-c.eve.watch(t.Context(), long); got.Wake == "" {
		t.Errorf("the next watcher gets %+v", got)
	}
}

// An agent whose watcher ends with each wake hears that from the hook at the end of its
// turn, one time. For all, itself too, it can be woken until the watcher had its time.
func TestWatcher_exits(t *testing.T) {
	c := newCast(t)
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	once := wire.Wait{WaitMS: 55_000, Exits: true}
	if got := <-c.eve.watch(t.Context(), once); got.Wake == "" {
		t.Fatalf("no wake: %+v", got)
	}
	if got := ask[wire.Me](c.eve, "GET", "/api/me", nil); got.Status.IdleSince != nil || !c.ann.watched("eve") {
		t.Errorf("eve is about to start it again. It hears %+v, and others that it can be woken: %t", got.Status, c.ann.watched("eve"))
	}
	c.eve.reads()
	for i, want := range []bool{true, false} {
		if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{}); got.WatcherGone != want || got.Hold {
			t.Errorf("end of turn %d: %+v, want that the watcher is gone: %t", i+1, got, want)
		}
	}
	end := c.eve.watch(t.Context(), once)
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	<-end
	if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{}); !got.WatcherGone {
		t.Errorf("gone once more: %+v", got)
	}
}

// "While a turn runs no wake goes out: the hook at its end says what is new."
func TestTurn(t *testing.T) {
	c := newCast(t)
	end := c.eve.watch(t.Context(), long)
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	for _, e := range []wire.Event{wire.TurnEnded, wire.TurnStarted} {
		ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", wire.Report{Event: e})
	}
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{}); !got.Hold {
		t.Errorf("something is new at the end of the turn: %+v", got)
	}
	select {
	case got := <-end:
		t.Errorf("a wake in the turn: %+v", got)
	default:
	}
	ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{Last: true})
	if got := <-end; got.Wake == "" {
		t.Errorf("the turn is over, and the wait ends with %+v", got)
	}
}

// "`inbox --wait`": it stays open until something is new that wakes.
func TestInbox_waits(t *testing.T) {
	c := newCast(t)
	got := make(chan wire.Inbox, 1)
	var wg sync.WaitGroup
	wg.Go(func() { got <- ask[wire.Inbox](c.eve, "GET", "/api/inbox?wait_ms=55000", nil) })
	c.ann.post(wire.NewItem{Path: "/workspace/x"}) // quiet: it does not end the wait
	id := c.ann.post(wire.NewItem{To: wire.Names{"eve"}}).Item.ID
	in := <-got
	wg.Wait()
	if len(in.News) != 2 || in.News[0].Item.ID != id {
		t.Errorf("the inbox holds %v, want %d first", newsOf(in), id)
	}
	ask[wire.Said](c.eve, "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)})
	if empty := ask[wire.Inbox](c.eve, "GET", "/api/inbox?wait_ms=1", nil); len(empty.News) != 0 || empty.Page != "" {
		t.Errorf("nothing is new: %+v", empty)
	}
}

// "a stop of the server ends every wait at once", and what was not read is there after
// the next start.
func TestStop_andStart(t *testing.T) {
	c := newCast(t)
	watcher := c.eve.watch(t.Context(), long)
	reader := make(chan answer, 1)
	go func() {
		got, _ := c.joe.send(t.Context(), "GET", "/api/inbox?wait_ms=55000", nil)
		reader <- got
	}()
	until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
	id := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "for later"}).Item.ID
	page := c.eve.inbox().Page
	began := time.Now()
	c.stop()
	if took := time.Since(began); took > 4*time.Second {
		t.Errorf("it took %v to stop", took)
	}
	c.eve.ends(watcher, "stopping")
	if got := <-reader; got.status != http.StatusServiceUnavailable || !strings.Contains(string(got.body), `"stopping"`) || got.header.Get("Retry-After") == "" {
		t.Errorf("the inbox that waited ended with %d %s", got.status, got.body)
	}

	next := start(t, c.dir)
	c.ann.r, c.eve.r = next, next
	if !c.ann.watched("eve") || c.ann.watched("ann") {
		t.Error("right after a start the watcher of eve has some time to ask again, and ann never had one")
	}
	ask[wire.Said](c.eve, "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(page)}) // printed before the stop
	if in := ask[wire.Inbox](c.eve, "GET", "/api/inbox?again=true", nil); !slices.Equal(newsOf(in), []wire.Number{id}) {
		t.Errorf("the page from before the stop holds %v, want %d", newsOf(in), id)
	}
	end := c.eve.watch(t.Context(), long)
	until(t, "its watcher asked again", func() bool { return c.ann.watched("eve") })
	c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
	if got := <-end; got.Wake == "" {
		t.Errorf("after the start nothing wakes eve: %+v", got)
	}
}

// Ten watchers, twenty posts and inboxes that are read when a wake says so, and a stop in
// the middle of a second round: nobody gets anything twice or misses anything, or has
// something to read and is not woken.
func TestTogether_Concurrent(t *testing.T) {
	r := start(t, "")
	names := make(wire.Names, 10)
	agents := make([]agent, len(names))
	for i := range names {
		names[i] = wire.Name(fmt.Sprintf("agent-%d", i))
		agents[i] = r.register(string(names[i]))
	}
	author := r.register("author")
	round := func() (posted []wire.Number, got [][]wire.Number) {
		var mu sync.Mutex
		var writers, readers sync.WaitGroup
		stop := make(chan struct{})
		got = make([][]wire.Number, len(agents))
		for i, a := range agents {
			readers.Go(func() {
				var last wire.Mark
				for late := false; ; {
					w := <-a.watch(t.Context(), wire.Wait{WaitMS: 1000, Got: last})
					switch {
					case w.err != nil || w.status != http.StatusOK:
						return // the server has stopped
					case w.Wake != "":
						last, late = wire.Mark(w.Wake), false
					case w.Status.Waking == 0:
						select {
						case <-stop:
							return
						default:
							continue
						}
					case late:
						t.Errorf("%s has %d to read that wake it, and nothing did for a second", a.session, w.Status.Waking)
						return
					default: // it can have come in this moment
						late = true
						continue
					}
					page, err := a.send(t.Context(), "GET", "/api/inbox", nil)
					if err != nil || page.status != http.StatusOK {
						return
					}
					in := read[wire.Inbox](t, page.body)
					if in.Page != "" {
						if said, err := a.send(t.Context(), "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(in.Page)}); err != nil || said.status != http.StatusOK {
							return
						}
					}
					got[i] = append(got[i], newsOf(in)...)
				}
			})
		}
		for range 4 {
			writers.Go(func() {
				for i := range 5 {
					got, err := author.send(t.Context(), "POST", "/api/items", wire.NewItem{To: names, Title: wire.Line(fmt.Sprint(i, " for all"))})
					if err != nil || got.status != http.StatusCreated {
						return
					}
					mu.Lock()
					posted = append(posted, read[wire.Posted](t, got.body).Item.ID)
					mu.Unlock()
				}
			})
		}
		writers.Wait()
		close(stop)
		readers.Wait()
		slices.Sort(posted)
		return posted, got
	}
	posted, got := round()
	for i := range got {
		slices.Sort(got[i])
		if !slices.Equal(got[i], posted) || len(posted) != 20 {
			t.Errorf("%s got %v, want the 20 of %v", names[i], got[i], posted)
		}
	}
	stopped := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { r.stop(); close(stopped) })
	before, seen := round()
	<-stopped
	if strings.Contains(r.log.String(), "DATA RACE") || strings.Contains(r.log.String(), `"level":"ERROR"`) {
		t.Errorf("the log says\n%s", r.log)
	}
	next := start(t, r.dir)
	for i := range agents {
		agents[i].r = next
		all := append(seen[i], agents[i].reads()...)
		slices.Sort(all)
		for _, id := range before {
			if !slices.Contains(all, id) {
				t.Errorf("%s misses %d: it got %v", names[i], id, all)
			}
		}
		if len(slices.Compact(slices.Clone(all))) != len(all) {
			t.Logf("%s got something twice around the stop: %v", names[i], all)
		}
	}
}

// "At most one wake until their next inbox read", also over a start of the server: only a wake that nobody may have got goes out
// once more, under its number.
func TestWake_overAStart(t *testing.T) {
	for name, b := range map[string]struct {
		does  func(eve agent, wake string) // before the stop
		got   bool                         // its watcher goes on, and says which wake it has
		again bool
	}{
		"its watcher has it":            {func(eve agent, wake string) { <-eve.watch(t.Context(), wire.Wait{WaitMS: 1, Got: wire.Mark(wake)}) }, false, false},
		"its watcher says so behind it": {func(agent, string) {}, true, false},
		"the agent was heard since":     {func(eve agent, _ string) { ask[wire.Me](eve, "GET", "/api/me", nil) }, false, false},
		"nobody knows":                  {func(agent, string) {}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCast(t)
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			wake := (<-c.eve.watch(t.Context(), long)).Wake
			b.does(c.eve, wake)
			c.stop()
			c.eve.r = start(t, c.dir)
			w := wire.Wait{WaitMS: 300}
			if b.got {
				w.Got = wire.Mark(wake)
			}
			want := map[bool]string{true: wake}[b.again]
			if got := (<-c.eve.watch(t.Context(), w)).Wake; wake == "" || got != want {
				t.Errorf("woken by %q, and after the start by %q, want %q", wake, got, want)
			}
			if got := (<-c.eve.watch(t.Context(), wire.Wait{WaitMS: 1, Got: wire.Mark(wake)})).Wake; got != "" {
				t.Errorf("and once more by %q", got)
			}
		})
	}
}
