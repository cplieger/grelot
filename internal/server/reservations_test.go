package server

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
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
		{name: "not whole minutes", ttl: 90_000, code: string(CodeNotWholeMinutes), field: FieldNotWholeMinutes},
		{name: "below a minute", ttl: 59_000, code: "bad_body", field: FieldRange},
		{name: "a day", ttl: 24 * 60 * 60_000},
		{name: "past a day", ttl: 24*60*60_000 + 60_000, code: "bad_body", field: FieldRange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k1", "s-ada", reserveBody(tc.ttl)), "r1"))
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
	rec := h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "session s1", "", reserveBody(60_000)), "r1"))
	if env := envelope(t, rec); env.Code != "auth_key_required" {
		t.Errorf("answer %d %s, want auth_key_required", rec.Code, env.Code)
	}
}

func TestReservationLifecycle(t *testing.T) {
	h := newHarness(t)
	got := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k1", "s-ada", reserveBody(60_000)), "r1")))
	at := "/api/v1/reservations/" + "1"
	if got.ID != 1 {
		t.Fatalf("reservation %+v", got)
	}
	renewed := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPost, at+"/renew", "key k1", "s-ada", map[string]any{"ttl_ms": 120_000}), "r2")))
	if !renewed.Expires.Equal(time.Unix(1120, 0)) {
		t.Errorf("renewed until %v, want 1120 s", renewed.Expires)
	}
	if rec := h.serve(keyed(req(t, http.MethodPost, at+"/renew", "key k2", "s-bob", map[string]any{"ttl_ms": 120_000}), "r3")); rec.Code != http.StatusNotFound {
		t.Errorf("another identity's renew answered %d, want 404", rec.Code)
	}
	l := decode[httpwire.List[ReservationRow]](t, h.serve(req(t, http.MethodGet, "/api/v1/reservations", "key k1", "s-ada", nil)))
	if len(l.Items) != 1 || l.Total != 1 {
		t.Errorf("list %+v", l)
	}
	if rec := h.serve(keyed(req(t, http.MethodPost, at+"/release", "key k1", "s-ada", nil), "r4")); rec.Code != http.StatusNoContent || len(h.res.rows) != 0 {
		t.Errorf("release answered %d %s, %d left", rec.Code, rec.Body, len(h.res.rows))
	}
}

func TestHoldersPathBound(t *testing.T) {
	query := func(n int) string {
		v := url.Values{}
		for i := range n {
			v.Add("path", "/workspace/x/"+strings.Repeat("a", i%5+1))
		}
		return "/api/v1/holders?" + v.Encode()
	}
	h := newHarness(t)
	h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k1", "s-ada", reserveBody(60_000)), "r1"))
	t.Run("256 paths", func(t *testing.T) {
		got := decode[HoldersAnswer](t, h.serve(req(t, http.MethodGet, query(256), "key k2", "s-bob", nil)))
		if len(got.Holders) != 1 || got.Holders[0].Holder.Name != "ada" {
			t.Errorf("holders %+v, want ada's reservation", got.Holders)
		}
	})
	t.Run("257 paths", func(t *testing.T) {
		rec := h.serve(req(t, http.MethodGet, query(257), "key k2", "s-bob", nil))
		if env := envelope(t, rec); env.Code != "bad_query" || !hasField(env, "path[256]", FieldRange) {
			t.Errorf("answer %d %s %+v, want bad_query with a path[256] range field", rec.Code, env.Code, env.Fields)
		}
	})
}

// The guard's read names other agents' reservations only: never the
// caller's own, nor its delegate parent's.
func TestHolders_skipTheCallerAndItsParent(t *testing.T) {
	h := newHarness(t)
	h.res.rows = []store.Reservation{
		{ID: 1, Path: "/workspace/x", Holder: 2, Expires: fakeNow.Add(time.Hour)},
		{ID: 2, Path: "/workspace/x/a.go", Holder: 3, Expires: fakeNow.Add(time.Hour)},
	}
	h.ids.acts[binding{"k1", "s-sub"}] = 6
	for _, c := range []struct {
		name, key, session string
		want               []wire.ReservationID
	}{
		{"ada", "k1", "s-ada", []wire.ReservationID{2}},
		{"bob", "k2", "s-bob", []wire.ReservationID{1}},
		{"ada's delegate", "k1", "s-sub", []wire.ReservationID{2}},
	} {
		got := decode[HoldersAnswer](t, h.serve(req(t, http.MethodGet, "/api/v1/holders?path=/workspace/x/a.go", "key "+c.key, c.session, nil)))
		var ids []wire.ReservationID
		for _, r := range got.Holders {
			ids = append(ids, r.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("%s: holders %v, want %v", c.name, ids, c.want)
		}
	}
}

// GET /api/v1/reservations?path= answers every identity's held rows on the
// path and its released rows apart, the last holder with its presence; a
// new reservation overlapping a released row deletes it. Without a path
// it lists the caller's own.
func TestReservations_aPathAnswersItsReleasedRows(t *testing.T) {
	h := newHarness(t)
	body := map[string]any{"path": "/workspace/lib/retry.go", "reason": "r", "ttl_ms": 600_000}
	ada := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k1", "s-ada", body), "r1")))
	if rec := h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations/"+strconv.FormatUint(uint64(ada.ID), 10)+"/release", "key k1", "s-ada", nil), "r2")); rec.Code >= 300 {
		t.Fatalf("release answered %d %s", rec.Code, rec.Body)
	}
	read := func(path string) ReservationsAnswer {
		t.Helper()
		rec := h.serve(req(t, http.MethodGet, "/api/v1/reservations?path="+url.QueryEscape(path), "key k2", "s-bob", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("answered %d %s", rec.Code, rec.Body)
		}
		return decode[ReservationsAnswer](t, rec)
	}
	got := read("/workspace/lib")
	want := ReleasedRow{FreedSince: freedAt, LastHolder: PreviousHolder{ID: 2, Name: "ada", Registered: true, Presence: PresenceLive}, Path: "/workspace/lib/retry.go", Reason: store.FreedReleased, ID: ada.ID}
	if len(got.Items) != 0 || len(got.Released) != 1 || !reflect.DeepEqual(got.Released[0], want) {
		t.Fatalf("answered %+v, want no held row and %+v", got, want)
	}
	h.ids.dormant = map[wire.IdentityID]time.Time{2: time.Unix(4500, 0).UTC()}
	if p := read("/workspace/lib/retry.go").Released[0].LastHolder; p.Presence != PresenceDormant || p.DormantSince == nil || !p.DormantSince.Equal(time.Unix(4500, 0)) {
		t.Errorf("a dormant holder read %+v", p)
	}
	h.ids.retired[2] = true
	if p := read("/workspace/lib/retry.go").Released[0].LastHolder; p.Presence != PresenceRetired || p.Registered {
		t.Errorf("a retired holder read %+v", p)
	}
	if got := read("/workspace/other"); len(got.Items) != 0 || len(got.Released) != 0 {
		t.Errorf("another path answered %+v", got)
	}
	bob := decode[ReservationRow](t, h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k2", "s-bob", map[string]any{"path": "/workspace/lib", "reason": "r", "ttl_ms": 600_000}), "r3")))
	if got := read("/workspace/lib/retry.go"); len(got.Released) != 0 || len(got.Items) != 1 || got.Items[0].ID != bob.ID {
		t.Errorf("after an overlapping reserve answered %+v, want bob's row and no released one", got)
	}
	mine := decode[ReservationsAnswer](t, h.serve(req(t, http.MethodGet, "/api/v1/reservations", "key k1", "s-ada", nil)))
	if len(mine.Items) != 0 || mine.Released == nil || len(mine.Released) != 0 {
		t.Errorf("ada's own answered %+v, want none and an empty released list", mine)
	}
}
