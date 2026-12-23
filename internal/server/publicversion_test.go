//go:build linux

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

// GET /api/version answers any caller, outside the bearer and the floor,
// with the version alone: no path root, nothing of the store.
func TestPublicVersionRoute(t *testing.T) {
	h := newHarness(t)
	for name, headers := range map[string]map[string]string{
		"no header at all":                    {"Authorization": "", headerVersion: ""},
		"a wrong bearer and a client too old": {"Authorization": "Bearer wrong", headerVersion: "v1.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			r := h.request(http.MethodGet, "/api/version", nil, headers)
			if r.status != http.StatusOK || r.header.Get(headerVersion) != testVersion {
				t.Fatalf("status %d, Grelot-Version %q: %s; want 200 naming %s", r.status, r.header.Get(headerVersion), r.raw, testVersion)
			}
			if len(r.body) != 1 || r.str("version") != testVersion {
				t.Errorf("body %s, want only {\"version\":%q}", r.raw, testVersion)
			}
		})
	}
	t.Run("a write is not the route", func(t *testing.T) {
		if r := h.request(http.MethodPost, "/api/version", nil, map[string]string{"Authorization": ""}); r.status != http.StatusMethodNotAllowed {
			t.Errorf("POST answered %d, want 405", r.status)
		}
	})
}

// The route's limit gives each TCP peer's address its own bucket of 10,
// refilled one a second, whatever its source port or X-Forwarded-For, and
// its 429 names no path root.
func TestPublicVersionLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newBubbleHarness(t)
		handler := h.srv.Handler()
		port := 40000
		ask := func(peer, forwarded string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/api/version", http.NoBody)
			port++
			req.RemoteAddr = peer + ":" + strconv.Itoa(port)
			if forwarded != "" {
				req.Header.Set("X-Forwarded-For", forwarded)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}
		for i := range 10 {
			if rec := ask("192.0.2.1", "198.51.100."+strconv.Itoa(i)); rec.Code != http.StatusOK {
				t.Fatalf("answer %d of the burst: %d %s", i+1, rec.Code, rec.Body)
			}
		}
		rec := ask("192.0.2.1", "198.51.100.200")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("429 body %q: %v", rec.Body, err)
		}
		if rec.Code != http.StatusTooManyRequests || body["code"] != "rate_limited" || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("past the burst: %d, Retry-After %q, %v; want 429 rate_limited, Retry-After 1", rec.Code, rec.Header().Get("Retry-After"), body)
		}
		if _, named := body["path_root"]; named {
			t.Errorf("the 429 names the path root: %v", body)
		}
		if rec := ask("192.0.2.2", ""); rec.Code != http.StatusOK {
			t.Errorf("another peer answered %d, want its own bucket's 200", rec.Code)
		}
		time.Sleep(time.Second - time.Millisecond)
		if rec := ask("192.0.2.1", ""); rec.Code != http.StatusTooManyRequests {
			t.Errorf("1 ms before the refill: %d, want 429", rec.Code)
		}
		time.Sleep(time.Millisecond)
		if rec := ask("192.0.2.1", ""); rec.Code != http.StatusOK {
			t.Errorf("one second later: %d, want the refilled token's 200", rec.Code)
		}
		if rec := ask("192.0.2.1", ""); rec.Code != http.StatusTooManyRequests {
			t.Errorf("a second ask in the same interval: %d, want 429", rec.Code)
		}
	})
}
