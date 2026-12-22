package server

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The identity and hook rows admit an agent key and refuse a session;
// me.get admits both.
func TestIdentityAndHookRowsAdmitTheirPrincipals(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]httpwire.Access{
		"identities.revive": accessAgent, "me.update": accessAgent, "me.delete": accessAgent,
		"delegates.revoke": accessAgent, "lifecycle.report": accessAgent, "events.hold": accessAgent,
		"me.get": accessAgentOrOwner,
	}
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		if a, ok := want[ep.Name]; ok {
			if !reflect.DeepEqual(ep.Access, a) {
				t.Errorf("%s: access %+v, want %+v", ep.Name, ep.Access, a)
			}
			delete(want, ep.Name)
		}
	}
	for name := range want {
		t.Errorf("no row %s", name)
	}
	h := newHarness(t)
	for _, r := range []*http.Request{
		req(t, http.MethodPost, "/api/me/update", "session s1", "", map[string]any{"description": "x"}),
		req(t, http.MethodPost, "/api/lifecycle/report", "session s1", "", map[string]any{"event": "turn_start"}),
		req(t, http.MethodPost, "/api/events/hold", "session s1", "", map[string]any{"for": "stop"}),
	} {
		if rec := h.serve(r); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s as a session answered %d, want 403", r.Method, r.URL.Path, rec.Code)
		}
	}
}

func TestMe_answersWhoActsForTheCaller(t *testing.T) {
	h := newHarness(t)
	t.Run("a session reads @user", func(t *testing.T) {
		rec := h.serve(req(t, http.MethodGet, "/api/me", "session s1", "", nil))
		got := decode[MeAnswer](t, rec)
		if rec.Code != http.StatusOK || got.State != store.StateLive || got.Identity == nil || got.Identity.Name != "user" {
			t.Errorf("answered %d %+v, want @user live", rec.Code, got)
		}
	})
	t.Run("a bound key reads its identity", func(t *testing.T) {
		got := decode[MeAnswer](t, h.serve(req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil)))
		if got.State != store.StateLive || got.Identity == nil || got.Identity.Name != "ada" || len(got.Delegates) != 1 || len(got.Links) != 1 {
			t.Errorf("answered %+v, want ada with its delegate and its link", got)
		}
		if got.Unread != (UnreadCounts{Wake: 1, Quiet: 2}) || got.LeaseEnd == nil {
			t.Errorf("unread %+v lease %v", got.Unread, got.LeaseEnd)
		}
	})
	t.Run("a key acting for no identity reads state none", func(t *testing.T) {
		got := decode[MeAnswer](t, h.serve(req(t, http.MethodGet, "/api/me", "key k1", "test:s-new", nil)))
		if got.State != store.StateNone || got.Identity != nil || got.Hint != "" {
			t.Errorf("answered %+v, want state none and no hint", got)
		}
		got = decode[MeAnswer](t, h.serve(req(t, http.MethodGet, "/api/me?proc="+meProc, "key k1", "test:s-new", nil)))
		if got.State != store.StateNone || got.Hint == "" {
			t.Errorf("answered %+v, want the take-over hint", got)
		}
	})
	t.Run("a key naming its delegate reads the delegate", func(t *testing.T) {
		h.ids.names[6] = "ada/review"
		as := req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil)
		as.Header.Set(wire.HeaderAs, "ada/review")
		if got := decode[MeAnswer](t, h.serve(as)); got.Identity == nil || got.Identity.Name != "ada/review" || got.Identity.ID != 6 {
			t.Errorf("answered %+v, want ada/review", got)
		}
		want := []store.Acting{{Query: store.ActQuery{KeyID: "k1", Session: "test:s-ada", As: "ada/review", Key: true}, ID: 6}}
		if got := h.agt.me.acting; !slices.Equal(got, want) {
			t.Errorf("the reads of Me ran bound to %+v, want %+v", got, want)
		}
		other := req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil)
		other.Header.Set(wire.HeaderAs, "bob/review")
		if rec := h.serve(other); rec.Code != http.StatusNotFound || envelope(t, rec).Code != codeNotFound {
			t.Errorf("another's delegate answered %d, want 404 not_found", rec.Code)
		}
	})
	if len(h.hooks.events) != 0 || len(h.agt.me.sets) != 0 {
		t.Errorf("reads of GET /api/me wrote %v %v, want nothing", h.hooks.events, h.agt.me.sets)
	}
}

// A key acting for no identity gets 404 not_found from every write on
// its own identity, and nothing changes.
func TestMe_writesWithNoIdentityAreNotFound(t *testing.T) {
	h := newHarness(t)
	for _, r := range []*http.Request{
		req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-new", map[string]any{"description": "x"}),
		req(t, http.MethodDelete, "/api/me", "key k1", "test:s-new", nil),
		req(t, http.MethodPost, "/api/lifecycle/report", "key k1", "test:s-new", map[string]any{"event": "turn_start"}),
		req(t, http.MethodPost, "/api/events/hold", "key k1", "test:s-new", map[string]any{"for": "stop"}),
		req(t, http.MethodPost, "/api/delegates/review/revoke", "key k1", "test:s-new", nil),
	} {
		rec := h.serve(r)
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
			t.Errorf("%s %s answered %d %s, want 404 not_found", r.Method, r.URL.Path, rec.Code, env.Code)
		}
	}
	if len(h.hooks.events)+len(h.hooks.holds)+len(h.agt.me.sets)+len(h.agt.me.retired) != 0 {
		t.Error("a write with no identity reached the store")
	}
}

func TestRevive(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/api/revive", "key k1", "test:s-cyd", map[string]any{"ttl_ms": 3_600_000}))
	got := decode[ReviveAnswer](t, rec)
	if rec.Code != http.StatusOK || got.Identity.Name != "cyd" || got.Moved || got.Unread != (UnreadCounts{Wake: 2, Quiet: 1}) {
		t.Errorf("answered %d %+v, want cyd revived in place with its unread", rec.Code, got)
	}
	if r := h.agt.me.revived[0]; r.TTL.Minutes() != 60 || r.KeyID != "k1" || r.Session != "test:s-cyd" {
		t.Errorf("revival %+v, want 60 minutes for k1 and s-cyd", r)
	}
	if again := decode[ReviveAnswer](t, h.serve(req(t, http.MethodPost, "/api/revive", "key k1", "test:s-cyd", map[string]any{}))); again.Identity.Name != "cyd" {
		t.Errorf("a revive of the live identity answered %+v, want it unchanged", again)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/revive", "key k1", "test:s-none", map[string]any{}))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
		t.Errorf("a revive with nothing bound answered %d %s, want 404", rec.Code, env.Code)
	}
	as := req(t, http.MethodPost, "/api/revive", "key k1", "test:s-ada", map[string]any{})
	as.Header.Set(wire.HeaderAs, "ada/review")
	before := len(h.agt.me.revived)
	if rec := h.serve(as); rec.Code != http.StatusBadRequest || !hasField(envelope(t, rec), fieldAs, errcode.FieldEnum) || len(h.agt.me.revived) != before {
		t.Errorf("a revive as a delegate answered %d, want 400 naming grelot_as and nothing revived", rec.Code)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/revive", "key k1", "test:s-x", map[string]any{"ttl_ms": 90_000}))
	if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != CodeNotWholeMinutes {
		t.Errorf("a ttl of 90 s answered %d %s, want duration_not_whole_minutes", rec.Code, env.Code)
	}
}

func TestRevive_aHeldNameIsRefusedWithItsReason(t *testing.T) {
	h := newHarness(t)
	h.agt.held["cyd"] = reasonLive
	rec := h.serve(req(t, http.MethodPost, "/api/revive", "key k1", "test:s-other", map[string]any{"name": "cyd"}))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != store.CodeNameHeld || env.Reason != reasonLive {
		t.Errorf("answered %d %+v, want 409 name_held live", rec.Code, env)
	}
}

func TestUpdateMe(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"description": "reviewing", "paths": []string{"/workspace/a"}, "ttl_ms": 7_200_000}))
	got := decode[IdentityRow](t, rec)
	if rec.Code != http.StatusOK || got.Description != "reviewing" || !slices.Equal(got.Paths, []wire.WorkPath{"/workspace/a"}) {
		t.Errorf("answered %d %+v", rec.Code, got)
	}
	if p := h.agt.me.sets[0]; !p.Lease.Equal(fakeNow.Add(2 * 60 * 60 * 1e9)) {
		t.Errorf("lease %v, want two hours from now", p.Lease)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"name": "bob"}))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != store.CodeNameHeld || env.Reason != reasonLive {
		t.Errorf("a held name answered %d %+v, want 409 name_held live", rec.Code, env)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"name": "ann"}))
	if got := decode[IdentityRow](t, rec); got.Name != "ann" || h.ids.old["ada"] != 2 {
		t.Errorf("a rename answered %+v, want ann with ada kept in its window", got)
	}
}

func TestRetire(t *testing.T) {
	h := newHarness(t)
	h.agt.me.holds[6] = true
	rec := h.serve(req(t, http.MethodDelete, "/api/me", "key k1", "test:s-ada", nil))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != store.CodeHoldsWork || env.Remediation == "" {
		t.Errorf("a retire while a delegate holds work answered %d %+v, want 409 identity_holds_work", rec.Code, env)
	}
	if len(h.agt.me.retired) != 0 {
		t.Fatal("a refused retire retired the identity")
	}
	delete(h.agt.me.holds, 6)
	if rec := h.serve(req(t, http.MethodDelete, "/api/me", "key k1", "test:s-ada", nil)); rec.Code/100 != 2 {
		t.Fatalf("retire answered %d %s", rec.Code, rec.Body)
	}
	rec = h.serve(req(t, http.MethodDelete, "/api/me", "key k1", "test:s-ada", nil))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
		t.Errorf("a repeat answered %d %s, want 404 not_found", rec.Code, env.Code)
	}
}

// sameRef reports whether a and b name the same identity in the same state.
func sameRef(a, b IdentityRef) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Registered == b.Registered && (a.Retired == nil) == (b.Retired == nil) && (a.Retired == nil || *a.Retired == *b.Retired)
}

func TestRevokeDelegate(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		label string
		want  RevokeAnswer
	}{
		{"review", RevokeAnswer{Ended: []IdentityRef{{ID: 6, Name: "ada/review", Retired: new(store.FreedDelegateRevoked)}}}},
		{"spare", RevokeAnswer{Ended: []IdentityRef{}, Link: true}},
		{"none", RevokeAnswer{Ended: []IdentityRef{}}},
	} {
		got := decode[RevokeAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates/"+c.label+"/revoke", "key k1", "test:s-ada", nil)))
		if !slices.EqualFunc(got.Ended, c.want.Ended, sameRef) || got.Link != c.want.Link {
			t.Errorf("%s: answered %+v, want %+v", c.label, got, c.want)
		}
	}
}

func TestLifecycle(t *testing.T) {
	h := newHarness(t)
	for _, b := range []map[string]any{
		{"event": "turn_start"}, {"event": "turn_end", "agent_id": "sub-1"}, {"event": "subagent_stop", "agent_id": "sub-1"},
	} {
		rec := h.serve(req(t, http.MethodPost, "/api/lifecycle/report", "key k1", "test:s-ada", b))
		if got := decode[LifecycleAnswer](t, rec); rec.Code != http.StatusOK || string(got.Event) != b["event"] {
			t.Errorf("%v answered %d %+v", b, rec.Code, got)
		}
	}
	want := []lifecycleCall{{event: store.EventTurnStart, id: 2}, {event: store.EventSubagentStop, agent: "sub-1", id: 2}}
	if !slices.Equal(h.hooks.events, want) {
		t.Errorf("events %+v, want %+v: a turn_end from a subagent changes nothing", h.hooks.events, want)
	}
	rec := h.serve(req(t, http.MethodPost, "/api/lifecycle/report", "key k1", "test:s-ada", map[string]any{"event": "nap"}))
	if env := envelope(t, rec); rec.Code != http.StatusBadRequest || len(env.Fields) != 1 || env.Fields[0].Path != "event" {
		t.Errorf("an unknown event answered %d %+v, want 400 naming event", rec.Code, env)
	}
}

func TestHold(t *testing.T) {
	h := newHarness(t)
	h.hooks.held = store.Held{Shown: &ids.MessageRef{Kind: ids.MessagePost, ID: 9}, Wake: "down", Unread: store.Unread{Wake: 2}, Block: true}
	rec := h.serve(req(t, http.MethodPost, "/api/events/hold", "key k1", "test:s-ada", map[string]any{"for": "stop", "last": true}))
	got := decode[HoldAnswer](t, rec)
	if rec.Code != http.StatusOK || !got.Block || got.Counts.Wake != 2 || got.Shown == nil || got.Shown.ID != 9 || got.Wake != "down" {
		t.Errorf("answered %d %+v", rec.Code, got)
	}
	if !slices.Equal(h.hooks.holds, []bool{true}) {
		t.Errorf("holds %v, want one with last", h.hooks.holds)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/events/hold", "key k1", "test:s-ada", map[string]any{"for": "start"}))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a hold for start answered %d, want 400", rec.Code)
	}
}
