package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func reserveBody(ttl int64) map[string]any {
	return map[string]any{"path": "/workspace/x", "reason": "refactor", "ttl_ms": ttl}
}

func TestReserveTTL(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  string
		field string
		ttl   int64
	}{
		{name: "whole minutes", ttl: 5 * 60_000},
		{name: "not whole minutes", ttl: 90_000, code: string(wire.CodeNotWholeMinutes), field: wire.FieldNotWholeMinutes},
		{name: "below a minute", ttl: 59_000, code: "bad_body", field: wire.FieldRange},
		{name: "a day", ttl: 24 * 60 * 60_000},
		{name: "past a day", ttl: 24*60*60_000 + 60_000, code: "bad_body", field: wire.FieldRange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "key k1", "s-ada", reserveBody(tc.ttl)), "r1"))
			if tc.code == "" {
				got := decode[ReservationRow](t, rec)
				want := time.Unix(1000, 0).UTC().Add(time.Duration(tc.ttl) * time.Millisecond)
				if rec.Code != http.StatusCreated || got.Holder != (IdentityRef{ID: 2, Name: "ada", Registered: true}) || !got.Expires.Equal(want) {
					t.Errorf("answer %d %+v, want 201 held by ada until %v", rec.Code, got, want)
				}
				return
			}
			if env := envelope(t, rec); env.Code != httpwireCode(tc.code) || !hasField(env, "ttl_ms", tc.field) {
				t.Errorf("answer %d %s %+v, want %s with a ttl_ms %s field", rec.Code, env.Code, env.Fields, tc.code, tc.field)
			}
			if len(h.res.rows) != 0 {
				t.Errorf("%d reservations stored, want none", len(h.res.rows))
			}
		})
	}
}

func TestReserveNeedsAKey(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "session s1", "", reserveBody(60_000)), "r1"))
	if env := envelope(t, rec); env.Code != "auth_key_required" {
		t.Errorf("answer %d %s, want auth_key_required", rec.Code, env.Code)
	}
}

func TestReservationLifecycle(t *testing.T) {
	h := newHarness(t)
	got := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "key k1", "s-ada", reserveBody(60_000)), "r1")))
	at := "/v1/reservations/" + "1"
	if got.ID != 1 {
		t.Fatalf("reservation %+v", got)
	}
	renewed := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPatch, at, "key k1", "s-ada", map[string]any{"ttl_ms": 120_000}), "r2")))
	if !renewed.Expires.Equal(time.Unix(1120, 0)) {
		t.Errorf("renewed until %v, want 1120 s", renewed.Expires)
	}
	if rec := h.serve(keyed(req(t, http.MethodPatch, at, "key k2", "s-bob", map[string]any{"ttl_ms": 120_000}), "r3")); rec.Code != http.StatusNotFound {
		t.Errorf("another identity's renew answered %d, want 404", rec.Code)
	}
	l := decode[httpwire.List[ReservationRow]](t, h.serve(req(t, http.MethodGet, "/v1/reservations", "key k1", "s-ada", nil)))
	if len(l.Items) != 1 || l.Total != 1 {
		t.Errorf("list %+v", l)
	}
	if rec := h.serve(keyed(req(t, http.MethodDelete, at, "key k1", "s-ada", nil), "r4")); rec.Code != http.StatusNoContent || len(h.res.rows) != 0 {
		t.Errorf("release answered %d %s, %d left", rec.Code, rec.Body, len(h.res.rows))
	}
}

func TestHoldersPathBound(t *testing.T) {
	query := func(n int) string {
		v := url.Values{}
		for i := range n {
			v.Add("path", "/workspace/x/"+strings.Repeat("a", i%5+1))
		}
		return "/v1/holders?" + v.Encode()
	}
	h := newHarness(t)
	h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "key k1", "s-ada", reserveBody(60_000)), "r1"))
	t.Run("256 paths", func(t *testing.T) {
		got := decode[HoldersAnswer](t, h.serve(req(t, http.MethodGet, query(256), "key k2", "s-bob", nil)))
		if len(got.Holders) != 1 || got.Holders[0].Holder.Name != "ada" {
			t.Errorf("holders %+v, want ada's reservation", got.Holders)
		}
	})
	t.Run("257 paths", func(t *testing.T) {
		rec := h.serve(req(t, http.MethodGet, query(257), "key k2", "s-bob", nil))
		if env := envelope(t, rec); env.Code != "bad_query" || !hasField(env, "path[256]", wire.FieldRange) {
			t.Errorf("answer %d %s %+v, want bad_query with a path[256] range field", rec.Code, env.Code, env.Fields)
		}
	})
}
