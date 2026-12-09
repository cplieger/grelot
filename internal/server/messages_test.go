package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func postBody(wake rule.Wake, names ...wire.Name) map[string]any {
	b := map[string]any{
		"target":  map[string]any{"kind": "path", "path": "/workspace/x"},
		"subject": "s", "body": "b", "wake": wake,
	}
	if names != nil {
		b["names"] = names
	}
	return b
}

func hasField(env httpwire.Envelope, path, code string) bool {
	return slices.ContainsFunc(env.Fields, func(f httpwire.FieldError) bool { return f.Path == path && f.Code == code })
}

func TestPostUnmatchedNames(t *testing.T) {
	for _, tc := range []struct {
		name      string
		names     []wire.Name
		resolved  []wire.IdentityID
		unmatched []wire.Name
	}{
		{name: "unknown only", names: []wire.Name{"zed"}, resolved: nil, unmatched: []wire.Name{"zed"}},
		{name: "known and unknown", names: []wire.Name{"bob", "zed"}, resolved: []wire.IdentityID{3}, unmatched: []wire.Name{"zed"}},
		{name: "known only", names: []wire.Name{"bob"}, resolved: []wire.IdentityID{3}, unmatched: []wire.Name{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", postBody(rule.WakeNames, tc.names...)), "p1"))
			if rec.Code != http.StatusCreated {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			got := decode[PostAnswer](t, rec)
			if !slices.Equal(got.Unmatched, tc.unmatched) {
				t.Errorf("unmatched %v, want %v", got.Unmatched, tc.unmatched)
			}
			if len(h.msg.posts) != 1 {
				t.Fatalf("%d posts stored, want 1", len(h.msg.posts))
			}
			p := h.msg.posts[0]
			if !slices.Equal(p.Routed, tc.resolved) || p.Sender != 2 {
				t.Errorf("routed to %v sender %d, want %v and 2", p.Routed, p.Sender, tc.resolved)
			}
		})
	}
}

func TestPostEmptyNamesRefusedAtDecode(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", postBody(rule.WakeNames, []wire.Name{}...)), "p1"))
	env := envelope(t, rec)
	if rec.Code != http.StatusBadRequest || env.Code != "bad_body" || !hasField(env, "names", wire.FieldRange) {
		t.Errorf("answer %d %s %+v, want 400 bad_body with a names range field", rec.Code, env.Code, env.Fields)
	}
	if len(h.msg.posts) != 0 {
		t.Errorf("%d posts stored, want none", len(h.msg.posts))
	}
}

func TestPostChecks(t *testing.T) {
	for _, tc := range []struct {
		body  map[string]any
		name  string
		code  string
		field string
	}{
		{name: "names wake with no names", body: postBody(rule.WakeNames), code: "bad_body", field: "names"},
		{name: "names without a names wake", body: postBody(rule.WakeAll, "bob"), code: "bad_body", field: "names"},
		{name: "path kind naming a task", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["target"] = map[string]any{"kind": "path", "path": "/workspace/x", "task": 4}
			return b
		}(), code: "bad_body", field: "target.task"},
		{name: "notify_read without by_ms", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["notify_read"] = []string{"bob"}
			return b
		}(), code: "bad_body", field: "by_ms"},
		{name: "by_ms past its bound", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["notify_read"], b["by_ms"] = []string{"bob"}, wire.MaxByMS+1
			return b
		}(), code: "bad_body", field: "by_ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", tc.body), "p1"))
			env := envelope(t, rec)
			if env.Code != httpwireCode(tc.code) || !slices.ContainsFunc(env.Fields, func(f httpwire.FieldError) bool { return f.Path == tc.field }) {
				t.Errorf("answer %d %s %+v, want %s naming %s", rec.Code, env.Code, env.Fields, tc.code, tc.field)
			}
			if len(h.msg.posts) != 0 {
				t.Errorf("%d posts stored, want none", len(h.msg.posts))
			}
		})
	}
}

func TestPostDirect(t *testing.T) {
	direct := func(name string) map[string]any {
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": name}
		return b
	}
	t.Run("known name", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", direct("bob")), "p1"))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Target != (store.Target{Kind: rule.ThreadDirect, Direct: 3}) {
			t.Errorf("answer %d %s, posts %+v; want 201 and a direct post to id 3", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("unknown name", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", direct("zed")), "p1"))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
			t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
		}
	})
}

func TestCallerResolution(t *testing.T) {
	t.Run("key acting for no identity", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-nobody", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
			t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
		}
	})
	t.Run("session posts as @user", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "session s1", "", postBody(rule.WakeNone)), "p1"))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Sender != 1 {
			t.Errorf("answer %d %s, posts %+v; want 201 sent by id 1", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("another key presenting ada's session", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/v1/posts/1/retract", "key k2", "s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" || len(h.msg.removes) != 0 {
			t.Errorf("answer %d %s with removes %v, want 404 not_found and none", rec.Code, env.Code, h.msg.removes)
		}
	})
	t.Run("a session presenting ada's session posts as @user", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "session s1", "s-ada", postBody(rule.WakeNone)), "p1"))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Sender != 1 {
			t.Errorf("answer %d %s, posts %+v; want 201 sent by id 1", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("a transfer moves the binding", func(t *testing.T) {
		h := newHarness(t)
		r := req(t, http.MethodPost, "/v1/identities/ada/transfer", "session s1", "", map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"})
		r.Header.Set("If-Match", `"`+httpwire.Tag{Open: testOpen, Rev: 1}.String()+`"`)
		if rec := h.serve(r); rec.Code != http.StatusOK {
			t.Fatalf("transfer: %d %s", rec.Code, rec.Body)
		}
		if rec := h.serve(req(t, http.MethodGet, "/v1/inbox", "key k9", "s-ada", nil)); rec.Code != http.StatusOK {
			t.Errorf("the new key answered %d %s, want 200", rec.Code, rec.Body)
		}
		if rec := h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-ada", nil)); rec.Code != http.StatusNotFound {
			t.Errorf("the old key answered %d %s, want 404", rec.Code, rec.Body)
		}
	})
	t.Run("an unregistered key reads shared rows", func(t *testing.T) {
		h := newHarness(t)
		for _, target := range []string{"/v1/identities", "/v1/stats", "/v1/history"} {
			if rec := h.serve(req(t, http.MethodGet, target, "key k1", "s-nobody", nil)); rec.Code != http.StatusOK {
				t.Errorf("%s answered %d %s, want 200", target, rec.Code, rec.Body)
			}
		}
	})
	t.Run("anonymous", func(t *testing.T) {
		h := newHarness(t)
		if env := envelope(t, h.serve(req(t, http.MethodGet, "/v1/inbox", "", "", nil))); env.Code != "auth_required" {
			t.Errorf("code %s, want auth_required", env.Code)
		}
	})
}

func TestHistoryPages(t *testing.T) {
	h := newHarness(t)
	var ids []wire.MessageID
	target := "/v1/history?limit=2"
	for range 4 {
		rec := h.serve(req(t, http.MethodGet, target, "key k1", "s-ada", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		l := decode[httpwire.List[MessageRow]](t, rec)
		if l.Total != 5 {
			t.Errorf("total %d, want 5", l.Total)
		}
		for _, m := range l.Items {
			ids = append(ids, m.Ref.ID)
			if m.Sender != (IdentityRef{ID: 2, Name: "ada", Registered: true}) {
				t.Errorf("sender %+v, want ada", m.Sender)
			}
		}
		if l.NextCursor == "" {
			break
		}
		target = "/v1/history?limit=2&cursor=" + l.NextCursor
	}
	if !slices.Equal(ids, []wire.MessageID{1, 2, 3, 4, 5}) {
		t.Errorf("ids %v, want 1 to 5 once each", ids)
	}
}

func TestReceiptsRenderCurrentNames(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/v1/posts/1/receipts", "session s1", "", nil))
	got := decode[ReceiptsAnswer](t, rec)
	if len(got.Receipts) != 2 || got.Receipts[0].Who != (IdentityRef{ID: 3, Name: "bob", Registered: true}) || got.Receipts[0].Read == nil || got.Receipts[1].Read != nil {
		t.Fatalf("receipts %+v", got.Receipts)
	}
	h.ids.names[3] = "rob"
	got = decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/posts/1/receipts", "session s1", "", nil)))
	if got.Receipts[0].Who.Name != "rob" {
		t.Errorf("after a rename the receipt names %q, want rob", got.Receipts[0].Who.Name)
	}
}

// TestReceiptsNameOneSequence: post:1 and announcement:1 both exist, and
// each receipts row reaches only the message its path names.
func TestReceiptsNameOneSequence(t *testing.T) {
	h := newHarness(t)
	post := decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/posts/1/receipts", "key k1", "s-ada", nil)))
	ann := decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/announcements/1/receipts", "key k1", "s-ada", nil)))
	if len(post.Receipts) != 2 || post.Receipts[0].Who.Name != "bob" {
		t.Errorf("post:1 receipts %+v, want bob's then ada's", post.Receipts)
	}
	if len(ann.Receipts) != 1 || ann.Receipts[0].Who.Name != "ada" || ann.Receipts[0].Read == nil {
		t.Errorf("announcement:1 receipts %+v, want ada's read alone", ann.Receipts)
	}
	if rec := h.serve(req(t, http.MethodGet, "/v1/messages/1/receipts", "key k1", "s-ada", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("the untyped receipts path answered %d, want 404", rec.Code)
	}
}

// TestAckNamesOneSequence: an ack names its message by kind and id, and a
// bare id or an unknown kind is refused at decode.
func TestAckNamesOneSequence(t *testing.T) {
	for _, kind := range []wire.MessageKind{wire.MessagePost, wire.MessageAnnouncement} {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/v1/inbox/ack", "key k1", "s-ada", map[string]any{"through": map[string]any{"kind": kind, "id": 1}}))
		if want := (wire.MessageRef{Kind: kind, ID: 1}); rec.Code != http.StatusNoContent || h.msg.acked != want {
			t.Errorf("%s: answer %d %s, acked %+v, want %+v", kind, rec.Code, rec.Body, h.msg.acked, want)
		}
	}
	for name, through := range map[string]any{
		"bare id":      1,
		"unknown kind": map[string]any{"kind": "message", "id": 1},
		"no kind":      map[string]any{"id": 1},
	} {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/v1/inbox/ack", "key k1", "s-ada", map[string]any{"through": through}))
		if env := envelope(t, rec); env.Code != "bad_body" || h.msg.acked != (wire.MessageRef{}) {
			t.Errorf("%s: answer %d %s, acked %+v, want bad_body and no ack", name, rec.Code, env.Code, h.msg.acked)
		}
	}
}

func TestIDBound(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   uint64
		ok   bool
	}{{name: "largest", id: wire.MaxID, ok: true}, {name: "past the bound", id: wire.MaxID + 1}, {name: "zero", id: 0}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/v1/inbox/ack", "key k1", "s-ada", map[string]any{"through": map[string]any{"kind": "post", "id": tc.id}}))
			if tc.ok {
				if rec.Code != http.StatusNoContent || h.msg.acked != (wire.MessageRef{Kind: wire.MessagePost, ID: wire.MessageID(tc.id)}) {
					t.Errorf("answer %d %s, acked %+v", rec.Code, rec.Body, h.msg.acked)
				}
				return
			}
			if env := envelope(t, rec); env.Code != "bad_body" || !hasField(env, "through.id", wire.FieldRange) {
				t.Errorf("answer %d %s %+v, want bad_body with a through.id range field", rec.Code, env.Code, env.Fields)
			}
		})
	}
	t.Run("path id past the bound", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodGet, "/v1/posts/"+strconv.FormatUint(wire.MaxID+1, 10)+"/receipts", "key k1", "s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
			t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
		}
	})
}

func TestSubscriptions(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPut, "/v1/subscriptions", "key k1", "s-ada", map[string]any{"target": map[string]any{"task": 9}, "level": "all"}))
	want := store.Follow{Target: rule.Target{Kind: rule.TargetTask, Key: "9"}, Level: rule.LevelAll, Who: 2}
	if rec.Code != http.StatusNoContent || !slices.Equal(h.msg.follows, []store.Follow{want}) {
		t.Fatalf("answer %d %s, follows %+v", rec.Code, rec.Body, h.msg.follows)
	}
	rec = h.serve(req(t, http.MethodDelete, "/v1/subscriptions?task=9", "key k1", "s-ada", nil))
	if rec.Code != http.StatusNoContent || len(h.msg.follows) != 0 {
		t.Errorf("answer %d %s, follows %+v", rec.Code, rec.Body, h.msg.follows)
	}
	for _, tc := range []struct {
		name   string
		target map[string]any
	}{{name: "none", target: map[string]any{}}, {name: "two", target: map[string]any{"task": 9, "path": "/workspace/x"}}} {
		t.Run(tc.name, func(t *testing.T) {
			rec := h.serve(req(t, http.MethodPut, "/v1/subscriptions", "key k1", "s-ada", map[string]any{"target": tc.target, "level": "all"}))
			if env := envelope(t, rec); env.Code != "bad_body" {
				t.Errorf("answer %d %s, want bad_body", rec.Code, env.Code)
			}
		})
	}
}

func TestInboxAndConversations(t *testing.T) {
	h := newHarness(t)
	in := decode[InboxAnswer](t, h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-ada", nil)))
	if len(in.Messages) != 2 || in.Messages[0].Ref != (wire.MessageRef{Kind: wire.MessagePost, ID: 4}) {
		t.Errorf("inbox %+v, want messages 4 and 5", in.Messages)
	}
	if one := decode[InboxAnswer](t, h.serve(req(t, http.MethodGet, "/v1/inbox?limit=1", "key k1", "s-ada", nil))); len(one.Messages) != 1 {
		t.Errorf("inbox with limit 1 answered %d messages, want 1", len(one.Messages))
	}
	for _, q := range []string{"limit=0", "limit=201"} {
		if env := envelope(t, h.serve(req(t, http.MethodGet, "/v1/inbox?"+q, "key k1", "s-ada", nil))); env.Code != "bad_query" || !hasField(env, "limit", "range") {
			t.Errorf("%s: %s %+v, want bad_query with a limit range field", q, env.Code, env.Fields)
		}
	}
	cs := decode[httpwire.List[ConversationRow]](t, h.serve(req(t, http.MethodGet, "/v1/conversations", "key k1", "s-ada", nil)))
	if len(cs.Items) != 1 || cs.Items[0].Unread != 2 || cs.Items[0].Thread.Path == nil || *cs.Items[0].Thread.Path != "/workspace/x" {
		t.Errorf("conversations %+v", cs.Items)
	}
}

func TestCredentialIsKindQualified(t *testing.T) {
	k, s := Principal{ID: "7", Key: true}, Principal{ID: "7"}
	if k.Credential() == s.Credential() || k.Credential() != "key:7" || s.Credential() != "session:7" {
		t.Errorf("credentials %q and %q, want key:7 and session:7", k.Credential(), s.Credential())
	}
}

func TestPostToAnOldNameAnswersRenamed(t *testing.T) {
	t.Run("names", func(t *testing.T) {
		h := newHarness(t)
		got := decode[PostAnswer](t, h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k2", "s-bob", postBody(rule.WakeNames, "amy", "zed")), "p1")))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) || !slices.Equal(got.Unmatched, []wire.Name{"zed"}) {
			t.Errorf("renamed %v unmatched %v, want amy now ada and zed unmatched", got.Renamed, got.Unmatched)
		}
		if len(h.msg.posts) != 1 || !slices.Equal(h.msg.posts[0].Routed, []wire.IdentityID{2}) {
			t.Errorf("stored %+v, want the post naming ada's id", h.msg.posts)
		}
	})
	t.Run("direct", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": "amy"}
		got := decode[PostAnswer](t, h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k2", "s-bob", b), "p1")))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) || len(h.msg.posts) != 1 || h.msg.posts[0].Target.Direct != 2 {
			t.Errorf("renamed %v posts %+v, want a direct post to ada answering amy now ada", got.Renamed, h.msg.posts)
		}
	})
	t.Run("an old name twice answers it once", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNames, "amy")
		b["notify_read"], b["by_ms"] = []wire.Name{"amy"}, 60000
		got := decode[PostAnswer](t, h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k2", "s-bob", b), "p1")))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) {
			t.Errorf("renamed %v, want amy now ada once", got.Renamed)
		}
	})
	t.Run("a retired name is no target", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": "zed"}
		if rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k2", "s-bob", b), "p1")); rec.Code != http.StatusNotFound || len(h.msg.posts) != 0 {
			t.Errorf("answer %d with %d posts, want 404 and none", rec.Code, len(h.msg.posts))
		}
	})
}

// TestPostResolvesAtTheWrite commits a rename between the request and the
// post's write: the post routes, and answers renamed, on the names as
// they stand when it commits.
func TestPostResolvesAtTheWrite(t *testing.T) {
	h := newHarness(t)
	h.msg.beforeWrite = func() { h.ids.rename(3, "bea") }
	b := postBody(rule.WakeNames, "bob", "bea")
	rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", b), "p1"))
	got := decode[PostAnswer](t, rec)
	if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || !slices.Equal(h.msg.posts[0].Routed, []wire.IdentityID{3, 3}) {
		t.Fatalf("answer %d %s, posts %+v; want both names routed to id 3", rec.Code, rec.Body, h.msg.posts)
	}
	want := []RenamedName{{Name: "bob", Now: IdentityRef{ID: 3, Name: "bea", Registered: true}}}
	if !slices.Equal(got.Renamed, want) || len(got.Unmatched) != 0 {
		t.Errorf("renamed %v unmatched %v, want bob now bea and nothing unmatched", got.Renamed, got.Unmatched)
	}
}

func TestTransferTakesACurrentNameOnly(t *testing.T) {
	h := newHarness(t)
	r := req(t, http.MethodPost, "/v1/identities/amy/transfer", "session s1", "", map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"})
	r.Header.Set("If-Match", `"`+httpwire.Tag{Open: testOpen, Rev: 1}.String()+`"`)
	if rec := h.serve(r); rec.Code != http.StatusNotFound || h.agt.rows[0].KeyID != "k1" {
		t.Errorf("answer %d, key %s, want 404 with ada still on k1", rec.Code, h.agt.rows[0].KeyID)
	}
}

func TestRenameChangesEveryHistorySender(t *testing.T) {
	h := newHarness(t)
	h.ids.rename(2, "ava")
	l := decode[httpwire.List[MessageRow]](t, h.serve(req(t, http.MethodGet, "/v1/history", "session s1", "", nil)))
	for _, m := range l.Items {
		if m.Sender != (IdentityRef{ID: 2, Name: "ava", Registered: true}) {
			t.Errorf("message %s sender %+v, want ava", m.Ref, m.Sender)
		}
	}
	if len(l.Items) != 5 {
		t.Errorf("%d rows, want 5", len(l.Items))
	}
}

func TestPostFollowHint(t *testing.T) {
	for _, tc := range []struct {
		hint *store.Target
		want *SubscriptionTarget
		name string
	}{
		{name: "path", hint: &store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"}, want: &SubscriptionTarget{Path: new(wire.WorkPath("/workspace/x"))}},
		{name: "task", hint: &store.Target{Kind: rule.ThreadTask, Task: 31}, want: &SubscriptionTarget{Task: new(wire.TaskID(31))}},
		{name: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.msg.hint = tc.hint
			rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", postBody(rule.WakeNone)), "p1"))
			got := decode[PostAnswer](t, rec)
			if tc.want == nil {
				if strings.Contains(rec.Body.String(), "follow_hint") {
					t.Errorf("answer %s carries follow_hint, want none", rec.Body)
				}
				return
			}
			if got.FollowHint == nil || !reflect.DeepEqual(*got.FollowHint, *tc.want) {
				t.Errorf("follow_hint %+v, want %+v", got.FollowHint, tc.want)
			}
		})
	}
}

// secretBody is a post body gitleaks' github-pat rule matches.
const secretBody = "here is the token: ghp_" + "0123456789abcdefghijABCDEFGHIJ012345" // gitleaks:allow

// A post matching a secret pattern is accepted and delivered; its answer
// names the rule to its author with the retract deadline (none for the
// owner's), and every read of it carries a generic warning naming no rule
// (SS-4).
func TestPostSecretWarning(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	h := newHarness(t)
	warned := postBody(rule.WakeNone)
	warned["body"] = secretBody
	rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", warned), "p1"))
	got := decode[PostAnswer](t, rec)
	if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || !h.msg.posts[0].SecretWarned {
		t.Fatalf("answer %d with %d posts, want 201 and the post kept, marked warned", rec.Code, len(h.msg.posts))
	}
	if w := got.SecretWarning; w == nil || w.Rule != "github-pat" || w.Ref != got.Ref ||
		w.RetractBy == nil || !w.RetractBy.Equal(time.Unix(0, 0).Add(time.Hour)) {
		t.Errorf("answer %+v, want github-pat on the post until an hour after it", got)
	}
	subject := postBody(rule.WakeNone)
	subject["subject"] = secretBody
	owner := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "session s1", "", subject), "p3"))
	if o := decode[PostAnswer](t, owner); o.SecretWarning == nil || o.SecretWarning.Rule != "github-pat" || o.SecretWarning.Ref != o.Ref || strings.Contains(owner.Body.String(), "retract_by") {
		t.Errorf("the owner's post answered %s, want a warning on its subject with no retract_by", owner.Body)
	}
	if rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k1", "s-ada", postBody(rule.WakeNone)), "p2")); strings.Contains(rec.Body.String(), "secret_warning") || h.msg.posts[2].SecretWarned {
		t.Errorf("a clean post answered %s, want no secret_warning", rec.Body)
	}
	read := h.serve(req(t, http.MethodGet, "/v1/history?limit=50", "key k2", "s-bob", nil))
	l := decode[httpwire.List[MessageRow]](t, read)
	var flagged []wire.MessageRef
	for _, m := range l.Items {
		if m.SecretWarning != nil && m.SecretWarning.Generic {
			flagged = append(flagged, m.Ref)
		}
	}
	if len(flagged) != 2 || strings.Contains(read.Body.String(), "github-pat") || strings.Contains(read.Body.String(), `"rule"`) {
		t.Errorf("history flagged %v, body %s; want the two warned posts flagged generic and no rule", flagged, read.Body)
	}
	inbox := h.serve(req(t, http.MethodGet, "/v1/inbox", "key k2", "s-bob", nil))
	if b := inbox.Body.String(); strings.Count(b, `"secret_warning":{"generic":true}`) != 2 || strings.Contains(b, "github-pat") || strings.Contains(b, `"rule"`) {
		t.Errorf("inbox %s, want the two warned posts flagged generic and no rule", b)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	var warnings []string
	for _, l := range lines {
		if strings.Contains(l, "post matched a secret pattern") {
			warnings = append(warnings, l)
		}
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "ref="+got.Ref.String()) {
		t.Fatalf("log %q, want one line per warned post naming its ref", logged.String())
	}
	for _, l := range warnings {
		if strings.Contains(l, "github-pat") || strings.Contains(l, "rule") || strings.Contains(l, secretBody) {
			t.Errorf("log line %q names the rule or the secret", l)
		}
	}
}

// TestDocumentCarriesTheWireFields reads the committed document for the
// removal, identity and follow fields a client relies on.
func TestDocumentCarriesTheWireFields(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Enum       []string                   `json:"enum"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(wire.Document, &doc); err != nil {
		t.Fatal(err)
	}
	sc := doc.Components.Schemas
	for schema, fields := range map[string][]string{
		"PostAnswer":    {"ref", "secret_warning", "follow_hint", "renamed", "unmatched"},
		"SecretFlag":    {"generic"},
		"SecretWarning": {"rule", "ref", "retract_by"},
		"MessageRef":    {"kind", "id"},
		"RenamedName":   {"name", "now"},
		"NoticeRow":     {"ref", "thread", "kind", "by", "at"},
		"MessageRow":    {"ref", "removed", "subject", "body", "secret_warning"},
		"RemovalRow":    {"kind", "by", "at"},
		"IdentityRef":   {"id", "name", "registered"},
		"InboxAnswer":   {"notices"},
		"StatsAnswer":   {"posts"},
	} {
		for _, f := range fields {
			if _, ok := sc[schema].Properties[f]; !ok {
				t.Errorf("%s has no %s", schema, f)
			}
		}
	}
	if got := sc["Reason"].Enum; !slices.Equal(got, []string{"work", "follow", "owner", "wait", "hold"}) {
		t.Errorf("subscription reasons %v, want work, follow, owner, wait and hold", got)
	}
	if p := sc["NoticeRow"].Properties; p["message"] != nil {
		t.Error("NoticeRow names its message by a bare id; a notice names it by ref")
	}
	if got := sc["MessageKind"].Enum; !slices.Equal(got, []string{"post", "announcement"}) {
		t.Errorf("message kinds %v, want post and announcement", got)
	}
	if got := sc["RemovalKind"].Enum; !slices.Equal(got, []string{"deleted", "retracted"}) {
		t.Errorf("removal kinds %v, want deleted and retracted", got)
	}
}

// TestWritesReadNoNamesAfterTheCommit fails every Names read: a keyed
// write that committed, and an inbox read that consumed its notices,
// still answer, so a resend never repeats the write.
func TestWritesReadNoNamesAfterTheCommit(t *testing.T) {
	closed := errors.New("store: request ended")
	t.Run("post", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/posts", "key k2", "s-bob", postBody(rule.WakeNames, "amy")), "p1"))
		got := decode[PostAnswer](t, rec)
		if rec.Code != http.StatusCreated || !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) {
			t.Errorf("answer %d %s, want 201 with amy now ada", rec.Code, rec.Body)
		}
	})
	t.Run("reserve and renew", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		ada := IdentityRef{ID: 2, Name: "ada", Registered: true}
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "key k1", "s-ada", reserveBody(60_000)), "r1"))
		if got := decode[ReservationRow](t, rec); rec.Code != http.StatusCreated || got.Holder != ada {
			t.Fatalf("reserve answered %d %s, want 201 held by ada", rec.Code, rec.Body)
		}
		rec = h.serve(keyed(req(t, http.MethodPatch, "/v1/reservations/1", "key k1", "s-ada", map[string]any{"ttl_ms": 120_000}), "r2"))
		if got := decode[ReservationRow](t, rec); rec.Code != http.StatusOK || got.Holder != ada {
			t.Errorf("renew answered %d %s, want 200 held by ada", rec.Code, rec.Body)
		}
	})
	t.Run("inbox", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		h.msg.notices = []store.Notice{{Kind: store.RemovalRetracted, Thread: 8, By: 3, At: fakeNow}}
		rec := h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-ada", nil))
		in := decode[InboxAnswer](t, rec)
		if rec.Code != http.StatusOK || len(in.Notices) != 1 || in.Notices[0].By.Name != "bob" || len(in.Messages) != 2 || in.Messages[0].Sender.Name != "ada" {
			t.Errorf("inbox answered %d %s, want both messages from ada and bob's notice", rec.Code, rec.Body)
		}
	})
}
