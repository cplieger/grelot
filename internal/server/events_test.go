package server

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

func TestEventsStreamWithNoFeed(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/v1/events", p, "s-ada", nil))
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
	for _, session := range []string{"s-ada", "s-nobody"} {
		rec := h.serve(req(t, http.MethodGet, "/v1/events", "key k1", session, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/event-stream" {
			t.Errorf("%s: answer %d %q, want 200 text/event-stream", session, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	rec := h.serve(req(t, http.MethodGet, "/v1/events", "", "", nil))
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
			if !ep.Held || ep.Keyed {
				t.Errorf("events.wait: held %v keyed %v, want a held unkeyed row", ep.Held, ep.Keyed)
			}
		}
	}
}

func TestEventsWait(t *testing.T) {
	for _, tc := range []struct {
		name   string
		code   string
		waitMS int64
		rung   bool
	}{
		{name: "rung", waitMS: 30_000, rung: true},
		{name: "unrung", waitMS: 1_000},
		{name: "below a second", waitMS: 999, code: "bad_body"},
		{name: "past ten minutes", waitMS: 10*60_000 + 1, code: "bad_body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.bel.rung = tc.rung
			rec := h.serve(req(t, http.MethodPost, "/v1/events/wait", "key k2", "s-bob", map[string]any{"wait_ms": tc.waitMS}))
			if tc.code != "" {
				if env := envelope(t, rec); env.Code != httpwireCode(tc.code) || !hasField(env, "wait_ms", "range") {
					t.Errorf("answer %d %s %+v, want %s with a wait_ms range field", rec.Code, env.Code, env.Fields, tc.code)
				}
				if len(h.bel.holds) != 0 {
					t.Errorf("doorbell waited %d times, want none", len(h.bel.holds))
				}
				return
			}
			got := decode[WaitAnswer](t, rec)
			if rec.Code != http.StatusOK || got.Rung != tc.rung {
				t.Errorf("answer %d %+v, want 200 rung %v", rec.Code, got, tc.rung)
			}
			if len(h.bel.holds) != 1 || h.bel.holds[0] != time.Duration(tc.waitMS)*time.Millisecond || h.bel.who[0] != 3 {
				t.Errorf("doorbell holds %v for %v, want one of %d ms for bob (3)", h.bel.holds, h.bel.who, tc.waitMS)
			}
		})
	}
}
