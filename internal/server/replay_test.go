//go:build fixture

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// A key and a session whose raw IDs are equal hold two replay slots and
// two per-credential budgets (PLAN section 8 answer 13): a keyed post under
// each with the same row and idempotency key runs once under each, a
// resend under each replays its own, and the key's budget of one kept
// answer refuses its next key while the session's answer was kept.
func TestCredentialSlots(t *testing.T) {
	s, h := newServer(nil, fakeNow)
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	opts := append(testOptions(t), httpwire.WithIdempotency(httpwire.IdempotencyOptions{MaxPerCredential: 1}))
	if h.api, err = s.API(testGuard{catalog: tb.Catalog}, opts...); err != nil {
		t.Fatal(err)
	}
	h.handler = Handler(h.api)
	post := func(p, session, key string) (int, []byte) {
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", p, session, postBody(rule.WakeNone)), key))
		return rec.Code, rec.Body.Bytes()
	}
	keyCode, keyBody := post("key 7", "s-ada", "same")
	sessionCode, sessionBody := post("session 7", "", "same")
	if keyCode != http.StatusCreated || sessionCode != http.StatusCreated {
		t.Fatalf("first sends answered %d and %d, want 201 each", keyCode, sessionCode)
	}
	if code, body := post("key 7", "s-ada", "same"); code != http.StatusCreated || !bytes.Equal(body, keyBody) {
		t.Errorf("the key's resend answered %d %s, want its kept answer", code, body)
	}
	if code, body := post("session 7", "", "same"); code != http.StatusCreated || !bytes.Equal(body, sessionBody) {
		t.Errorf("the session's resend answered %d %s, want its kept answer", code, body)
	}
	if code, body := post("key 7", "s-ada", "other"); code != http.StatusServiceUnavailable || !strings.Contains(string(body), "idempotency_store_full") {
		t.Errorf("the key's second key answered %d %s, want 503 idempotency_store_full", code, body)
	}
	if len(h.msg.posts) != 2 || h.msg.posts[0].Sender != 2 || h.msg.posts[1].Sender != 1 {
		t.Errorf("%d posts stored (%+v), want one by ada and one by @user", len(h.msg.posts), h.msg.posts)
	}
}

// PR-23: every keyed row publishes its idempotency window, and no other
// row carries one.
func TestKeyedRowsPublishTheirWindow(t *testing.T) {
	h := newHarness(t)
	var doc struct {
		Paths map[string]map[string]struct {
			Idempotency *struct {
				WindowS float64 `json:"window_s"`
			} `json:"x-idempotency"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(Document, &doc); err != nil {
		t.Fatal(err)
	}
	tb := h.api.Table()
	keyed := 0
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		got := doc.Paths[tb.Prefix+ep.Path][strings.ToLower(ep.Method)].Idempotency
		switch {
		case !ep.Keyed && got != nil:
			t.Errorf("%s is not keyed but publishes x-idempotency", ep.Name)
		case !ep.Keyed:
		case got == nil:
			t.Errorf("%s is keyed and publishes no x-idempotency", ep.Name)
		case got.WindowS != ep.Window.Seconds() || got.WindowS <= 0:
			t.Errorf("%s publishes window_s %v, want its window %v", ep.Name, got.WindowS, ep.Window)
		default:
			keyed++
		}
	}
	if keyed != 5 {
		t.Errorf("%d keyed rows publish their window, want the 5 keyed rows", keyed)
	}
}

func TestKeyedWriteWithoutIncarnationRefusedAtDecode(t *testing.T) {
	t.Skip("waits for the first wiregen v3 tag that writes row Headers (plan-gaps W5); until then the guard step answers incarnation_changed")
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "a"})
	rs := []*http.Request{keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", postBody(rule.WakeNone)), "p1")}
	for _, tc := range historyBoundCases {
		rs = append(rs, req(t, tc.method, tc.target, tc.p, tc.session, tc.body))
	}
	rs = append(rs, req(t, http.MethodPost, taskURL(task.ID, "take"), "key k1", "s-ada", map[string]any{}))
	for _, r := range rs {
		r.Header.Del(wire.HeaderIncarnation)
		rec := h.serve(r)
		env := envelope(t, rec)
		if rec.Code != http.StatusBadRequest || env.Code != "bad_header" || !hasField(env, wire.HeaderIncarnation, wire.FieldRequired) {
			t.Errorf("%s %s: answer %d %s %+v, want 400 bad_header with a required %s field", r.Method, r.URL, rec.Code, env.Code, env.Fields, wire.HeaderIncarnation)
		}
	}
	if len(h.msg.posts)+len(h.msg.removed)+len(h.msg.deleted)+len(h.msg.follows) != 0 {
		t.Errorf("a refused call wrote: posts %d, removed %v, deleted %v, follows %v", len(h.msg.posts), h.msg.removed, h.msg.deleted, h.msg.follows)
	}
}

func TestDocumentRowServesTheSchema(t *testing.T) {
	t.Skip("waits for the first wiregen tag pinned to an httpwire tag carrying AL7's document row (plan-gaps W2); httpwire v1.0.0-dev.12 has none")
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/v1/openapi.json", "", "", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), Document) {
		t.Errorf("the document row answered %d with %d bytes, want 200 and the %d bytes passed to WithSchema", rec.Code, rec.Body.Len(), len(Document))
	}
}

func TestTakeNextReplaysItsClaim(t *testing.T) {
	t.Skip("waits for httpwire's train-1 tag (WG1, plan-gaps W1): Keyed's restart-safe replay and IdempotencyStore's Holder and Unconfirmed; until then take-next answers replay_pending (design 3.3)")
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "a"})
	take := func() (int, TaskRow) {
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/tasks/take-next", "key k1", "s-ada", map[string]any{"path": "/workspace/grelot"}), "n1"))
		if rec.Code != http.StatusOK {
			return rec.Code, TaskRow{}
		}
		return rec.Code, decode[TaskRow](t, rec)
	}
	code, first := take()
	if code != http.StatusOK || first.ID != task.ID {
		t.Fatalf("take-next answered %d %+v, want 200 claiming T%d", code, first, task.ID)
	}
	if code, again := take(); code != http.StatusOK || again.ID != first.ID || again.Tag != first.Tag {
		t.Errorf("the resend answered %d %+v, want the kept claim", code, again)
	}
}
