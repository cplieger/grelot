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

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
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
		field errcode.Code
		ttl   int64
	}{
		{name: "whole minutes", ttl: 5 * 60_000},
		{name: "not whole minutes", ttl: 90_000, code: string(CodeNotWholeMinutes), field: CodeNotWholeMinutes},
		{name: "below a minute", ttl: 59_000, code: "invalid_body", field: errcode.FieldRange},
		{name: "a day", ttl: 24 * 60 * 60_000},
		{name: "past a day", ttl: 24*60*60_000 + 60_000, code: "invalid_body", field: errcode.FieldRange},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", reserveBody(tc.ttl)))
			if tc.code == "" {
				got := decode[ReservationRow](t, rec)
				want := time.Unix(1000, 0).UTC().Add(time.Duration(tc.ttl) * time.Millisecond)
				if rec.Code != http.StatusCreated || got.Holder != (IdentityRef{ID: 2, Name: "ada", Registered: true}) || !got.Expires.Equal(want) {
					t.Errorf("answer %d %+v, want 201 held by ada until %v", rec.Code, got, want)
				}
				return
			}
			if env := envelope(t, rec); env.Code != errcode.Code(tc.code) || !hasField(env, "ttl_ms", tc.field) {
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
	rec := h.serve(req(t, http.MethodPost, "/api/reservations", "session s1", "", reserveBody(60_000)))
	if env := envelope(t, rec); env.Code != "auth_key_required" {
		t.Errorf("answer %d %s, want auth_key_required", rec.Code, env.Code)
	}
}

func TestReservationLifecycle(t *testing.T) {
	h := newHarness(t)
	got := decode[ReservationRow](t, h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", reserveBody(60_000))))
	at := "/api/reservations/" + "1"
	if got.ID != 1 {
		t.Fatalf("reservation %+v", got)
	}
	renewed := decode[ReservationRow](t, h.serve(req(t, http.MethodPost, at+"/renew", "key k1", "test:s-ada", map[string]any{"ttl_ms": 120_000})))
	if !renewed.Expires.Equal(time.Unix(1120, 0)) {
		t.Errorf("renewed until %v, want 1120 s", renewed.Expires)
	}
	if rec := h.serve(req(t, http.MethodPost, at+"/renew", "key k2", "test:s-bob", map[string]any{"ttl_ms": 120_000})); rec.Code != http.StatusNotFound {
		t.Errorf("another identity's renew answered %d, want 404", rec.Code)
	}
	l := decode[httpwire.List[ReservationRow]](t, h.serve(req(t, http.MethodGet, "/api/reservations", "key k1", "test:s-ada", nil)))
	if len(l.Items) != 1 || l.Total != 1 {
		t.Errorf("list %+v", l)
	}
	if rec := h.serve(req(t, http.MethodPost, at+"/release", "key k1", "test:s-ada", nil)); rec.Code != http.StatusNoContent || len(h.res.rows) != 0 {
		t.Errorf("release answered %d %s, %d left", rec.Code, rec.Body, len(h.res.rows))
	}
}

func TestHoldersPathBound(t *testing.T) {
	query := func(n int) string {
		v := url.Values{}
		for i := range n {
			v.Add("path", "/workspace/x/"+strings.Repeat("a", i%5+1))
		}
		return "/api/holders?" + v.Encode()
	}
	h := newHarness(t)
	h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", reserveBody(60_000)))
	t.Run("256 paths", func(t *testing.T) {
		got := decode[HoldersAnswer](t, h.serve(req(t, http.MethodGet, query(256), "key k2", "test:s-bob", nil)))
		if len(got.Holders) != 1 || got.Holders[0].Holder.Name != "ada" {
			t.Errorf("holders %+v, want ada's reservation", got.Holders)
		}
	})
	t.Run("257 paths", func(t *testing.T) {
		rec := h.serve(req(t, http.MethodGet, query(257), "key k2", "test:s-bob", nil))
		if env := envelope(t, rec); env.Code != "bad_query" || !hasField(env, "path[256]", errcode.FieldRange) {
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
	h.ids.acts[binding{"k1", "test:s-sub"}] = 6
	for _, c := range []struct {
		name, key, session string
		want               []wire.ReservationID
	}{
		{"ada", "k1", "test:s-ada", []wire.ReservationID{2}},
		{"bob", "k2", "test:s-bob", []wire.ReservationID{1}},
		{"ada's delegate", "k1", "test:s-sub", []wire.ReservationID{2}},
	} {
		got := decode[HoldersAnswer](t, h.serve(req(t, http.MethodGet, "/api/holders?path=/workspace/x/a.go", "key "+c.key, c.session, nil)))
		var ids []wire.ReservationID
		for _, r := range got.Holders {
			ids = append(ids, r.ID)
		}
		if !slices.Equal(ids, c.want) {
			t.Errorf("%s: holders %v, want %v", c.name, ids, c.want)
		}
	}
}

// GET /api/reservations?path= answers every identity's held rows on the
// path and its released rows apart, the last holder with its presence; a
// new reservation overlapping a released row deletes it. Without a path
// it lists the caller's own.
func TestReservations_aPathAnswersItsReleasedRows(t *testing.T) {
	h := newHarness(t)
	body := map[string]any{"path": "/workspace/lib/retry.go", "reason": "r", "ttl_ms": 600_000}
	ada := decode[ReservationRow](t, h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", body)))
	if rec := h.serve(req(t, http.MethodPost, "/api/reservations/"+strconv.FormatUint(uint64(ada.ID), 10)+"/release", "key k1", "test:s-ada", nil)); rec.Code >= 300 {
		t.Fatalf("release answered %d %s", rec.Code, rec.Body)
	}
	read := func(path string) ReservationsAnswer {
		t.Helper()
		rec := h.serve(req(t, http.MethodGet, "/api/reservations?path="+url.QueryEscape(path), "key k2", "test:s-bob", nil))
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
	h.ids.dormant = map[ids.Identity]time.Time{2: time.Unix(4500, 0).UTC()}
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
	bob := decode[ReservationRow](t, h.serve(req(t, http.MethodPost, "/api/reservations", "key k2", "test:s-bob", map[string]any{"path": "/workspace/lib", "reason": "r", "ttl_ms": 600_000})))
	if got := read("/workspace/lib/retry.go"); len(got.Released) != 0 || len(got.Items) != 1 || got.Items[0].ID != bob.ID {
		t.Errorf("after an overlapping reserve answered %+v, want bob's row and no released one", got)
	}
	mine := decode[ReservationsAnswer](t, h.serve(req(t, http.MethodGet, "/api/reservations", "key k1", "test:s-ada", nil)))
	if len(mine.Items) != 0 || mine.Released == nil || len(mine.Released) != 0 {
		t.Errorf("ada's own answered %+v, want none and an empty released list", mine)
	}
}

// A work path is taken only in its canonical form, so two spellings of one
// place never hold two reservations: a body path answers invalid_body and
// a query path bad_query, each naming the path.
func TestWorkPathsAreCanonical(t *testing.T) {
	h := newHarness(t)
	for p, code := range map[string]errcode.Code{
		"/workspace/x/":     errcode.FieldMalformed,
		"/workspace//x":     errcode.FieldMalformed,
		"/workspace/./x":    errcode.FieldMalformed,
		"/workspace/y/../x": errcode.FieldMalformed,
		"workspace/x":       errcode.FieldMalformed,
		"":                  errcode.FieldRange,
	} {
		body := map[string]any{"path": p, "reason": "refactor", "ttl_ms": 60_000}
		rec := h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", body))
		if env := envelope(t, rec); env.Code != codeInvalidBody || !hasField(env, "path", code) {
			t.Errorf("reserve %q answered %d %+v, want invalid_body naming path %s", p, rec.Code, env, code)
		}
		q := "/api/holders?" + url.Values{"path": {p}}.Encode()
		rec = h.serve(req(t, http.MethodGet, q, "key k2", "test:s-bob", nil))
		if env := envelope(t, rec); env.Code != codeBadQuery || !hasField(env, "path[0]", code) {
			t.Errorf("holders of %q answered %d %+v, want bad_query naming path[0] %s", p, rec.Code, env, code)
		}
	}
	if rec := h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", reserveBody(60_000))); rec.Code != http.StatusCreated {
		t.Errorf("the canonical path answered %d %s, want 201", rec.Code, rec.Body)
	}
	project := map[string]any{"name": "p", "paths": []string{"/workspace/a", "/workspace/b/"}}
	if env := envelope(t, h.serve(req(t, http.MethodPost, "/api/projects", "key k1", "test:s-ada", project))); env.Code != codeInvalidBody || !hasField(env, "paths[1]", errcode.FieldMalformed) {
		t.Errorf("a project's second path not canonical answered %+v, want invalid_body naming paths[1]", env)
	}
}
