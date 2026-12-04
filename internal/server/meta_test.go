package server

import (
	"bytes"
	"net/http"
	"testing"
	"time"
)

func TestIncarnation(t *testing.T) {
	h := newHarness(t)
	var bodies [][]byte
	for _, p := range []string{"key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/v1/incarnation", p, "s-ada", nil))
		got := decode[IncarnationAnswer](t, rec)
		if rec.Code != http.StatusOK || got.Incarnation != testIncarnation {
			t.Errorf("%s: answer %d %+v, want 200 %q", p, rec.Code, got, testIncarnation)
		}
		bodies = append(bodies, rec.Body.Bytes())
	}
	if !bytes.Equal(bodies[0], bodies[1]) {
		t.Errorf("a key read %s and a session %s, want the same answer", bodies[0], bodies[1])
	}
	if len(h.msg.posts) != 0 || len(h.msg.follows) != 0 || len(h.res.rows) != 0 || len(h.agt.rows) != 1 {
		t.Errorf("an incarnation read changed the stores")
	}
}

func TestIncarnationIsNeverCached(t *testing.T) {
	h := newHarness(t)
	floor := req(t, http.MethodGet, "/v1/incarnation", "key k1", "s-ada", nil)
	floor.Header.Set("Grelot-Version", "1.0.0")
	for name, r := range map[string]*http.Request{
		"read":           req(t, http.MethodGet, "/v1/incarnation", "key k1", "s-ada", nil),
		"head":           req(t, http.MethodHead, "/v1/incarnation", "session s1", "", nil),
		"guard refusal":  req(t, http.MethodGet, "/v1/incarnation", "", "", nil),
		"floor refusal":  floor,
		"unknown caller": req(t, http.MethodGet, "/v1/incarnation", "key k1", "s-nobody", nil),
	} {
		rec := h.serve(r)
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: answer %d with Cache-Control %q, want no-store", name, rec.Code, got)
		}
	}
	if rec := h.serve(req(t, http.MethodGet, "/v1/stats", "key k1", "s-ada", nil)); rec.Header().Get("Cache-Control") != "" {
		t.Errorf("stats answer carries Cache-Control %q, want none", rec.Header().Get("Cache-Control"))
	}
}

func TestStatsFrames(t *testing.T) {
	h := newHarness(t)
	var bodies [][]byte
	for _, p := range []string{"key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/v1/stats?days=3", p, "s-ada", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: answer %d %s, want 200", p, rec.Code, rec.Body)
		}
		bodies = append(bodies, rec.Body.Bytes())
	}
	if !bytes.Equal(bodies[0], bodies[1]) {
		t.Errorf("a key read %s and a session %s, want the same frames", bodies[0], bodies[1])
	}
	got := decode[StatsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/stats?days=3", "key k1", "s-ada", nil))).Posts
	first := float64(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -2).UnixMilli())
	if got.Name != "grelot_posts_daily" || got.Unit != "count" || len(got.X) != 3 || got.X[0] != first {
		t.Fatalf("frame %s %s x %v, want grelot_posts_daily count over 3 days from %v", got.Name, got.Unit, got.X, first)
	}
	if len(got.Series) != 2 || got.Series[0].Key != "direct" || got.Series[1].Key != "path" {
		t.Fatalf("series %+v, want direct then path", got.Series)
	}
	direct := got.Series[0].Values
	if direct[0] == nil || *direct[0] != 1 || direct[1] != nil || direct[2] != nil {
		t.Errorf("direct values %v, want 1 then two gaps", direct)
	}
	if path := got.Series[1].Values; path[2] == nil || *path[2] != 2 {
		t.Errorf("path values %v, want 2 on the third day", path)
	}
	if def := decode[StatsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/stats", "key k1", "s-ada", nil))).Posts; len(def.X) != defaultStatsDays {
		t.Errorf("default span %d days, want %d", len(def.X), defaultStatsDays)
	}
}

func TestStatsSpanBounds(t *testing.T) {
	h := newHarness(t)
	for _, q := range []string{"days=0", "days=91"} {
		rec := h.serve(req(t, http.MethodGet, "/v1/stats?"+q, "key k1", "s-ada", nil))
		if env := envelope(t, rec); env.Code != "bad_query" || !hasField(env, "days", "range") {
			t.Errorf("%s: answer %d %s %+v, want bad_query with a days range field", q, rec.Code, env.Code, env.Fields)
		}
	}
}
