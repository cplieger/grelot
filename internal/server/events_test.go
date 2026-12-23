package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

func TestEventsStreamWithNoFeed(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/api/events", p, "test:s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != codeUnavailable {
			t.Errorf("%s: answer %d %s, want 503 store_unavailable", p, rec.Code, env.Code)
		}
	}
}

func TestEventsStreamServesTheFeed(t *testing.T) {
	s, h := newServer(nil, time.Unix(1000, 0).UTC())
	s.events = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: changed\ndata: {\"kinds\":[\"tasks\"],\"revision\":1}\n\n"))
	})
	h.serving(t, s)
	for _, session := range []string{"test:s-ada", "test:s-nobody"} {
		rec := h.serve(req(t, http.MethodGet, "/api/events", "key k1", session, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
			t.Errorf("%s: answer %d %q, want 200 text/event-stream", session, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	rec := h.serve(req(t, http.MethodGet, "/api/events", "", "", nil))
	if envelope(t, rec).Code != "auth_required" {
		t.Errorf("anonymous answer %d, want auth_required", rec.Code)
	}
}

func TestEventsTableDeclaresTheFeed(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, k := range tb.Kinds {
		kinds = append(kinds, k.Name)
	}
	if want := []string{"conversations", "tasks", "projects", "agents", "settings"}; !slices.Equal(kinds, want) {
		t.Errorf("kinds %v, want %v", kinds, want)
	}
	for _, k := range tb.Kinds {
		if k.Source != sourceProduct {
			t.Errorf("kind %s reads source %q, want %q", k.Name, k.Source, sourceProduct)
		}
	}
	if len(tb.Sources) != 1 || tb.Sources[0].Name != sourceProduct {
		t.Errorf("sources %+v, want the product source only", tb.Sources)
	}
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		switch ep.Name {
		case "events.stream":
			if ep.Kind != httpwire.Stream || len(ep.Events) != 1 || ep.Events[0].Name != "changed" {
				t.Errorf("events.stream: kind %d events %+v, want a Stream of changed", ep.Kind, ep.Events)
			}
		case "events.wait":
			if !ep.Held {
				t.Error("events.wait is not held")
			}
		}
	}
}

func TestEventsWaitBounds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		waitMS int64
	}{
		{name: "below a second", waitMS: 999},
		{name: "past ten minutes", waitMS: 10*60_000 + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": tc.waitMS}))
			if env := envelope(t, rec); env.Code != "invalid_body" || !hasField(env, "wait_ms", "range") {
				t.Errorf("answer %d %s %+v, want invalid_body with a wait_ms range field", rec.Code, env.Code, env.Fields)
			}
			if len(h.wakes.watched) != 0 {
				t.Error("a refused wait registered a watch")
			}
		})
	}
}

// waitFor starts a wait as ada and returns once its watch is registered,
// with the channel its answer arrives on.
func waitFor(t *testing.T, h *harness, ctx context.Context, waitMS int64) <-chan *httptest.ResponseRecorder {
	t.Helper()
	r := req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": waitMS}).WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.serve(r) }()
	select {
	case who := <-h.wakes.watched:
		watchedAda(t, who)
	case rec := <-done:
		// A wait answering at once has sent its watch already, and select
		// may pick either ready case.
		select {
		case who := <-h.wakes.watched:
			watchedAda(t, who)
		default:
			t.Fatalf("the wait answered %d %s before it watched", rec.Code, rec.Body)
		}
		done <- rec
	}
	return done
}

func watchedAda(t *testing.T, who ids.Identity) {
	t.Helper()
	if who != 2 {
		t.Fatalf("the wait watched %d, want ada (2)", who)
	}
}

// TestEventsWaitWithNoWakes runs events.wait as a store with no change
// feed serves it: only the unread wake deliveries the wait reads wake it.
func TestEventsWaitWithNoWakes(t *testing.T) {
	serve := func(t *testing.T) (*harness, func(hold bool) WaitAnswer) {
		s, h := newServer(nil, fakeNow)
		st := s.stores
		st.Wakes = noWakes{}
		h.serving(t, New(&Config{Stores: st, Now: s.now, Version: testVersion}))
		return h, func(hold bool) WaitAnswer {
			r := req(t, http.MethodPost, "/api/events/wait", "key k1", "test:s-ada", map[string]any{"wait_ms": 1_000})
			var rec *httptest.ResponseRecorder
			if hold {
				rec = held(t, h, r, 1_000)
			} else {
				rec = h.serve(r)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("the wait answered %d %s", rec.Code, rec.Body)
			}
			return decode[WaitAnswer](t, rec)
		}
	}
	t.Run("only quiet deliveries hold to the deadline", func(t *testing.T) {
		_, wait := serve(t)
		if got := wait(true); got.Wake || got.Counts != (UnreadCounts{Quiet: 2}) {
			t.Errorf("answer %+v, want no wake with 2 quiet unread", got)
		}
	})
	t.Run("an unread wake answers", func(t *testing.T) {
		h, wait := serve(t)
		deliver(h)
		if got := wait(false); !got.Wake || got.Counts != (UnreadCounts{Wake: 1, Quiet: 2}) {
			t.Errorf("answer %+v, want a wake with 1 wake and 2 quiet unread", got)
		}
	})
}

// heldSince fails t when less than waitMS has passed since from, taken
// before a wait was sent: a held wait answers at its deadline.
func heldSince(t *testing.T, from time.Time, waitMS int64) {
	t.Helper()
	if took := time.Since(from); took < time.Duration(waitMS)*time.Millisecond {
		t.Errorf("the wait answered after %v, before its %d ms deadline", took, waitMS)
	}
}

// held serves r, a wait of waitMS, and fails t when it answers before
// that deadline.
func held(t *testing.T, h *harness, r *http.Request, waitMS int64) *httptest.ResponseRecorder {
	t.Helper()
	from := time.Now()
	rec := h.serve(r)
	heldSince(t, from, waitMS)
	return rec
}

// woken decodes a wait's answer, failing when none arrives within 10 s.
func woken(t *testing.T, done <-chan *httptest.ResponseRecorder) WaitAnswer {
	t.Helper()
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK {
			t.Fatalf("the wait answered %d %s", rec.Code, rec.Body)
		}
		return decode[WaitAnswer](t, rec)
	case <-time.After(10 * time.Second):
		t.Fatal("the wait was not answered within 10 s")
		return WaitAnswer{}
	}
}

// deliver commits a wake-eligible post to ada and wakes her watches.
func deliver(h *harness) {
	h.msg.mu.Lock()
	h.msg.extra = append(h.msg.extra, store.Message{ID: ids.Message(10 + len(h.msg.extra)), Thread: 7, Sender: 3, Body: "b", Wake: rule.WakeAll, Target: store.Target{Kind: "path", Path: "/workspace/x"}, At: fakeNow})
	h.msg.mu.Unlock()
	h.wakes.wake(2)
}

func TestEventsWait(t *testing.T) {
	t.Run("an unread wake answers at once", func(t *testing.T) {
		h := newHarness(t)
		deliver(h)
		got := woken(t, waitFor(t, h, t.Context(), 30_000))
		if !got.Wake || got.Counts != (UnreadCounts{Wake: 1, Quiet: 2}) {
			t.Errorf("answer %+v, want a wake with 1 wake and 2 quiet unread", got)
		}
	})
	t.Run("only quiet deliveries hold to the deadline", func(t *testing.T) {
		h := newHarness(t)
		from := time.Now()
		if got := woken(t, waitFor(t, h, t.Context(), 1_000)); got.Wake || got.Counts != (UnreadCounts{Quiet: 2}) {
			t.Errorf("answer %+v, want no wake with 2 quiet unread", got)
		}
		heldSince(t, from, 1_000)
	})
	t.Run("a held wait wakes on a delivery", func(t *testing.T) {
		h := newHarness(t)
		done := waitFor(t, h, t.Context(), 30_000)
		deliver(h)
		if got := woken(t, done); !got.Wake || got.Counts.Wake != 1 {
			t.Errorf("answer %+v, want a wake", got)
		}
	})
	t.Run("one wake until the next ack", func(t *testing.T) {
		h := newHarness(t)
		deliver(h)
		if got := woken(t, waitFor(t, h, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		from := time.Now()
		done := waitFor(t, h, t.Context(), 1_000)
		deliver(h)
		if got := woken(t, done); got.Wake || got.Counts.Wake != 2 {
			t.Errorf("a wait before the ack answered %+v, want no wake with 2 wake unread", got)
		}
		heldSince(t, from, 1_000)
		from = time.Now()
		if got := woken(t, waitFor(t, h, t.Context(), 1_000)); got.Wake {
			t.Errorf("a reread with no ack answered %+v, want no wake", got)
		}
		heldSince(t, from, 1_000)
	})
	t.Run("an ack leaving a wake unread wakes a held wait", func(t *testing.T) {
		h := newHarness(t)
		deliver(h)
		deliver(h)
		if got := woken(t, waitFor(t, h, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		done := waitFor(t, h, t.Context(), 30_000)
		in := readInbox(t, h, "/api/inbox?limit=3")
		if rec := ackAs(t, h, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack answered %d %s", rec.Code, rec.Body)
		}
		if got := woken(t, done); !got.Wake || got.Counts != (UnreadCounts{Wake: 1}) {
			t.Errorf("after the ack the wait answered %+v, want a wake with 1 wake unread", got)
		}
	})
	t.Run("an ack reading every wake leaves the wait held", func(t *testing.T) {
		h := newHarness(t)
		deliver(h)
		if got := woken(t, waitFor(t, h, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		from := time.Now()
		done := waitFor(t, h, t.Context(), 1_000)
		in := readInbox(t, h, "/api/inbox")
		if rec := ackAs(t, h, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack answered %d %s", rec.Code, rec.Body)
		}
		if got := woken(t, done); got.Wake || got.Counts != (UnreadCounts{}) {
			t.Errorf("the wait answered %+v, want no wake and nothing unread", got)
		}
		heldSince(t, from, 1_000)
		done = waitFor(t, h, t.Context(), 30_000)
		deliver(h)
		if got := woken(t, done); !got.Wake {
			t.Errorf("a delivery after the ack answered %+v, want a wake", got)
		}
	})
	t.Run("a restart answers the first wait at once", func(t *testing.T) {
		s, h := newServer(nil, fakeNow)
		h.serving(t, s)
		deliver(h)
		if got := woken(t, waitFor(t, h, t.Context(), 30_000)); !got.Wake {
			t.Fatalf("first wait %+v, want a wake", got)
		}
		h.serving(t, New(&Config{Stores: s.stores, Now: s.now, Version: testVersion}))
		if got := woken(t, waitFor(t, h, t.Context(), 30_000)); !got.Wake {
			t.Errorf("the first wait after a restart answered %+v, want a wake", got)
		}
	})
	t.Run("two held waits both answer one wake", func(t *testing.T) {
		h := newHarness(t)
		first := waitFor(t, h, t.Context(), 30_000)
		second := waitFor(t, h, t.Context(), 30_000)
		deliver(h)
		for i, done := range []<-chan *httptest.ResponseRecorder{first, second} {
			if got := woken(t, done); !got.Wake {
				t.Errorf("wait %d answered %+v, want a wake", i+1, got)
			}
		}
	})
	t.Run("a stop answers the held wait", func(t *testing.T) {
		h := newHarness(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := waitFor(t, h, ctx, 30_000)
		cancel()
		select {
		case rec := <-done:
			if rec.Code == http.StatusOK && decode[WaitAnswer](t, rec).Wake {
				t.Errorf("a stopped wait answered %s, want no wake", rec.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the stopped wait was not answered within 10 s")
		}
		h.wakes.mu.Lock()
		defer h.wakes.mu.Unlock()
		if n := len(h.wakes.watches[2]); n != 0 {
			t.Errorf("%d watches left open after the wait ended, want none", n)
		}
	})
}
