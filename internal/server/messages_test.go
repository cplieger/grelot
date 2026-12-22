package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func postBody(wake rule.Wake, names ...wire.Name) map[string]any {
	b := map[string]any{
		"about":   map[string]any{"kind": "none"},
		"target":  map[string]any{"kind": "path", "path": "/workspace/x"},
		"subject": "s", "body": "b", "wake": wake,
	}
	if names != nil {
		b["names"] = names
	}
	return b
}

func hasField(env httpwire.Envelope, path string, code errcode.Code) bool {
	return slices.ContainsFunc(env.Fields, func(f httpwire.EnvelopeField) bool { return f.Path == path && f.Code == code })
}

// onlyField reports whether env names exactly one field, path with code.
func onlyField(env httpwire.Envelope, path string, code errcode.Code) bool {
	return len(env.Fields) == 1 && hasField(env, path, code)
}

func TestPostUnmatchedNames(t *testing.T) {
	for _, tc := range []struct {
		name      string
		names     []wire.Name
		resolved  []ids.Identity
		unmatched []wire.Name
	}{
		{name: "unknown only", names: []wire.Name{"zed"}, resolved: nil, unmatched: []wire.Name{"zed"}},
		{name: "known and unknown", names: []wire.Name{"bob", "zed"}, resolved: []ids.Identity{3}, unmatched: []wire.Name{"zed"}},
		{name: "known only", names: []wire.Name{"bob"}, resolved: []ids.Identity{3}, unmatched: []wire.Name{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", postBody(rule.WakeNames, tc.names...)))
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
	rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", postBody(rule.WakeNames, []wire.Name{}...)))
	env := envelope(t, rec)
	if rec.Code != http.StatusBadRequest || env.Code != "invalid_body" || !hasField(env, "names", errcode.FieldRange) {
		t.Errorf("answer %d %s %+v, want 400 invalid_body with a names range field", rec.Code, env.Code, env.Fields)
	}
	if len(h.msg.posts) != 0 {
		t.Errorf("%d posts stored, want none", len(h.msg.posts))
	}
}

// A subject is one line: a line break in it is refused at decode.
func TestPostSubjectIsOneLine(t *testing.T) {
	h := newHarness(t)
	for _, s := range []string{"first\nsecond", "first\rsecond"} {
		b := postBody(rule.WakeNone)
		b["subject"] = s
		if env := envelope(t, h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", b))); env.Code != codeInvalidBody || !hasField(env, "subject", errcode.FieldMalformed) {
			t.Errorf("subject %q answered %+v, want invalid_body naming subject malformed", s, env)
		}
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
		{name: "names wake with no names", body: postBody(rule.WakeNames), code: "invalid_body", field: "names"},
		{name: "names without a names wake", body: postBody(rule.WakeAll, "bob"), code: "invalid_body", field: "names"},
		{name: "path kind naming a name", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["target"] = map[string]any{"kind": "path", "path": "/workspace/x", "name": "bob"}
			return b
		}(), code: "invalid_body", field: "target.name"},
		{name: "notify_read without by_ms", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["notify_read"] = []string{"bob"}
			return b
		}(), code: "invalid_body", field: "by_ms"},
		{name: "by_ms past its bound", body: func() map[string]any {
			b := postBody(rule.WakeNone)
			b["notify_read"], b["by_ms"] = []string{"bob"}, wire.MaxByMS+1
			return b
		}(), code: "invalid_body", field: "by_ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", tc.body))
			env := envelope(t, rec)
			if env.Code != errcode.Code(tc.code) || !slices.ContainsFunc(env.Fields, func(f httpwire.EnvelopeField) bool { return f.Path == tc.field }) {
				t.Errorf("answer %d %s %+v, want %s naming %s", rec.Code, env.Code, env.Fields, tc.code, tc.field)
			}
			if len(h.msg.posts) != 0 {
				t.Errorf("%d posts stored, want none", len(h.msg.posts))
			}
		})
	}
}

// A reply to an announcement goes to its sender: a post to announce that
// names anyone but @all, by its wake or its opening names, is refused
// before any name resolves and posts nothing.
func TestAReplyToAnAnnouncement(t *testing.T) {
	announcement := func(body string, wake rule.Wake, names ...wire.Name) map[string]any {
		b := postBody(wake, names...)
		b["target"], b["body"] = map[string]any{"kind": "announce"}, body
		return b
	}
	for _, tc := range []struct {
		body map[string]any
		name string
	}{
		{name: "a body opening with a name", body: announcement("@ada thanks, works here", rule.WakeNone)},
		{name: "a names wake", body: announcement("thanks, works here", rule.WakeNames, "ada")},
		{name: "a name that matches nobody", body: announcement("@zed thanks", rule.WakeNone)},
		{name: "a name after @all", body: announcement("@all @ada: thanks", rule.WakeAll)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", tc.body))
			env := envelope(t, rec)
			if rec.Code != http.StatusBadRequest || env.Code != CodeAnnounceAddressed || !strings.Contains(env.Remediation, "grelot post '@<name>' --about=none") {
				t.Errorf("answer %d %s %q, want 400 announce_addressed naming grelot post '@<name>' --about=none", rec.Code, env.Code, env.Remediation)
			}
			if len(h.msg.posts) != 0 {
				t.Errorf("%d posts stored, want none", len(h.msg.posts))
			}
		})
	}
	for _, tc := range []struct {
		body map[string]any
		name string
		wake rule.Wake
	}{
		{name: "an announcement naming nobody", body: announcement("release v2.1 is out", rule.WakeNone), wake: rule.WakeNone},
		{name: "a correction opening with @all", body: announcement("@all: v2.1 is withdrawn", rule.WakeAll), wake: rule.WakeAll},
		{name: "a name after the opening run", body: announcement("release notes: thanks @ada", rule.WakeNone), wake: rule.WakeNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", tc.body))
			if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Target.Kind != rule.ThreadAnnounce || h.msg.posts[0].Wake != tc.wake {
				t.Errorf("answer %d %s, posts %+v; want 201 and one announcement waking %s", rec.Code, rec.Body, h.msg.posts, tc.wake)
			}
		})
	}
	t.Run("the reply sent to the sender", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNames, "ada")
		b["target"], b["body"] = map[string]any{"kind": "direct", "name": "ada"}, "@ada thanks, works here"
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", b))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Target.Direct != 2 || !slices.Equal(h.msg.posts[0].Routed, []ids.Identity{2}) {
			t.Errorf("answer %d %s, posts %+v; want 201 and a direct post waking ada (2)", rec.Code, rec.Body, h.msg.posts)
		}
	})
}

func TestPostDirect(t *testing.T) {
	direct := func(name string) map[string]any {
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": name}
		return b
	}
	t.Run("known name", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", direct("bob")))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Target != (store.Target{Kind: rule.ThreadDirect, Direct: 3}) {
			t.Errorf("answer %d %s, posts %+v; want 201 and a direct post to id 3", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("unknown name", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", direct("zed")))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
			t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
		}
	})
}

func TestCallerResolution(t *testing.T) {
	t.Run("key acting for no identity", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-nobody", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
			t.Errorf("answer %d %s, want 404 not_found", rec.Code, env.Code)
		}
	})
	t.Run("session posts as @user", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "session s1", "", postBody(rule.WakeNone)))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Sender != 1 {
			t.Errorf("answer %d %s, posts %+v; want 201 sent by id 1", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("another key presenting ada's session", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/posts/1/retract", "key k2", "test:s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" || len(h.msg.removes) != 0 {
			t.Errorf("answer %d %s with removes %v, want 404 not_found and none", rec.Code, env.Code, h.msg.removes)
		}
	})
	t.Run("a session presenting ada's session posts as @user", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "session s1", "test:s-ada", postBody(rule.WakeNone)))
		if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || h.msg.posts[0].Sender != 1 {
			t.Errorf("answer %d %s, posts %+v; want 201 sent by id 1", rec.Code, rec.Body, h.msg.posts)
		}
	})
	t.Run("a transfer moves the binding", func(t *testing.T) {
		h := newHarness(t)
		r := req(t, http.MethodPost, "/api/identities/ada/transfer", "session s1", "", map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"})
		r.Header.Set("If-Match", `"`+testTag(1)+`"`)
		if rec := h.serve(r); rec.Code != http.StatusOK {
			t.Fatalf("transfer: %d %s", rec.Code, rec.Body)
		}
		if rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k9", "test:s-ada", nil)); rec.Code != http.StatusOK {
			t.Errorf("the new key answered %d %s, want 200", rec.Code, rec.Body)
		}
		if rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil)); rec.Code != http.StatusNotFound {
			t.Errorf("the old key answered %d %s, want 404", rec.Code, rec.Body)
		}
	})
	t.Run("an unregistered key reads shared rows", func(t *testing.T) {
		h := newHarness(t)
		for _, target := range []string{"/api/identities", "/api/stats", "/api/history"} {
			if rec := h.serve(req(t, http.MethodGet, target, "key k1", "test:s-nobody", nil)); rec.Code != http.StatusOK {
				t.Errorf("%s answered %d %s, want 200", target, rec.Code, rec.Body)
			}
		}
	})
	t.Run("anonymous", func(t *testing.T) {
		h := newHarness(t)
		if env := envelope(t, h.serve(req(t, http.MethodGet, "/api/inbox", "", "", nil))); env.Code != "auth_required" {
			t.Errorf("code %s, want auth_required", env.Code)
		}
	})
}

func TestHistoryPages(t *testing.T) {
	h := newHarness(t)
	var got []ids.Message
	target := "/api/history?limit=2"
	for range 4 {
		rec := h.serve(req(t, http.MethodGet, target, "key k1", "test:s-ada", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		l := decode[httpwire.List[MessageRow]](t, rec)
		if l.Total != 5 {
			t.Errorf("total %d, want 5", l.Total)
		}
		for _, m := range l.Items {
			got = append(got, m.Ref.ID)
			if m.Sender == nil || *m.Sender != (IdentityRef{ID: 2, Name: "ada", Registered: true}) {
				t.Errorf("sender %+v, want ada", m.Sender)
			}
		}
		if l.NextCursor == "" {
			break
		}
		target = "/api/history?limit=2&cursor=" + l.NextCursor
	}
	if !slices.Equal(got, []ids.Message{1, 2, 3, 4, 5}) {
		t.Errorf("ids %v, want 1 to 5 once each", got)
	}
}

func TestReceiptsRenderCurrentNames(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/api/posts/1/receipts", "session s1", "", nil))
	got := decode[ReceiptsAnswer](t, rec)
	if len(got.Receipts) != 2 || got.Receipts[0].Who != (IdentityRef{ID: 3, Name: "bob", Registered: true}) || got.Receipts[0].Read == nil || got.Receipts[1].Read != nil {
		t.Fatalf("receipts %+v", got.Receipts)
	}
	h.ids.names[3] = "rob"
	got = decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/api/posts/1/receipts", "session s1", "", nil)))
	if got.Receipts[0].Who.Name != "rob" {
		t.Errorf("after a rename the receipt names %q, want rob", got.Receipts[0].Who.Name)
	}
}

// TestReceiptsNameOneSequence: post:1 and announcement:1 both exist, and
// each receipts row reaches only the message its path names.
func TestReceiptsNameOneSequence(t *testing.T) {
	h := newHarness(t)
	post := decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/api/posts/1/receipts", "key k1", "test:s-ada", nil)))
	ann := decode[ReceiptsAnswer](t, h.serve(req(t, http.MethodGet, "/api/announcements/1/receipts", "key k1", "test:s-ada", nil)))
	if len(post.Receipts) != 2 || post.Receipts[0].Who.Name != "bob" {
		t.Errorf("post:1 receipts %+v, want bob's then ada's", post.Receipts)
	}
	if len(ann.Receipts) != 1 || ann.Receipts[0].Who.Name != "ada" || ann.Receipts[0].Read == nil {
		t.Errorf("announcement:1 receipts %+v, want ada's read alone", ann.Receipts)
	}
	if rec := h.serve(req(t, http.MethodGet, "/api/messages/1/receipts", "key k1", "test:s-ada", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("the untyped receipts path answered %d, want 404", rec.Code)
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
			body := map[string]any{"target": map[string]any{"kind": "thread", "id": tc.id}, "level": "all"}
			rec := h.serve(req(t, http.MethodPost, "/api/subscriptions/follow", "key k1", "test:s-ada", body))
			if tc.ok {
				if rec.Code != http.StatusNoContent || len(h.msg.follows) != 1 || h.msg.follows[0].Target.Key != strconv.FormatUint(tc.id, 10) {
					t.Errorf("answer %d %s, follows %+v", rec.Code, rec.Body, h.msg.follows)
				}
				return
			}
			if env := envelope(t, rec); env.Code != "invalid_body" || !hasField(env, "target.id", errcode.FieldRange) {
				t.Errorf("answer %d %s %+v, want invalid_body with a target.id range field", rec.Code, env.Code, env.Fields)
			}
		})
	}
	t.Run("path id past the bound", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodGet, "/api/posts/"+strconv.FormatUint(wire.MaxID+1, 10)+"/receipts", "key k1", "test:s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "invalid_path" {
			t.Errorf("answer %d %s, want 404 invalid_path", rec.Code, env.Code)
		}
	})
}

func TestSubscriptions(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/api/subscriptions/follow", "key k1", "test:s-ada", map[string]any{"target": map[string]any{"kind": "thread", "id": 9}, "level": "all"}))
	want := store.Follow{Target: rule.Target{Kind: rule.TargetThread, Key: "9"}, Level: rule.LevelAll, Who: 2}
	if rec.Code != http.StatusNoContent || !slices.Equal(h.msg.follows, []store.Follow{want}) {
		t.Fatalf("answer %d %s, follows %+v", rec.Code, rec.Body, h.msg.follows)
	}
	rec = h.serve(req(t, http.MethodDelete, "/api/subscriptions?kind=thread&id=9", "key k1", "test:s-ada", nil))
	if rec.Code != http.StatusNoContent || len(h.msg.follows) != 0 {
		t.Errorf("answer %d %s, follows %+v", rec.Code, rec.Body, h.msg.follows)
	}
	for _, tc := range []struct {
		name   string
		target map[string]any
	}{{name: "none", target: map[string]any{"kind": "thread"}}, {name: "two", target: map[string]any{"kind": "thread", "id": 9, "path": "/workspace/x"}}} {
		t.Run(tc.name, func(t *testing.T) {
			rec := h.serve(req(t, http.MethodPost, "/api/subscriptions/follow", "key k1", "test:s-ada", map[string]any{"target": tc.target, "level": "all"}))
			if env := envelope(t, rec); env.Code != codeInvalidBody {
				t.Errorf("answer %d %s, want invalid_body", rec.Code, env.Code)
			}
		})
	}
}

// readInbox answers the inbox page target names, read as ada.
func readInbox(t *testing.T, h *harness, target string) InboxPage {
	t.Helper()
	rec := h.serve(req(t, http.MethodGet, target, "key k1", "test:s-ada", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body)
	}
	return decode[InboxPage](t, rec)
}

// ackAs acks token's page as the key and session given.
func ackAs(t *testing.T, h *harness, key, session string, token wire.PageToken) *httptest.ResponseRecorder {
	t.Helper()
	return h.serve(req(t, http.MethodPost, "/api/inbox/ack", key, session, map[string]any{"token": token}))
}

// seqs answers the message ids a page lists, which the fake numbers as
// their seqs.
func seqs(p *InboxPage) []ids.Message {
	out := make([]ids.Message, len(p.Items))
	for i := range p.Items {
		out[i] = p.Items[i].Ref.ID
	}
	return out
}

func TestInboxPage(t *testing.T) {
	t.Run("a page and its token", func(t *testing.T) {
		h := newHarness(t)
		in := readInbox(t, h, "/api/inbox")
		if !slices.Equal(seqs(&in), []ids.Message{4, 5}) || in.Total != 2 || in.Offset != 0 || in.NextCursor != "" || in.PrevCursor != "" || in.Token == "" {
			t.Errorf("inbox %+v, want messages 4 and 5 of 2, no cursor and a token", in)
		}
		one := readInbox(t, h, "/api/inbox?limit=1")
		if !slices.Equal(seqs(&one), []ids.Message{4}) || one.Total != 2 || one.NextCursor == "" || one.Token == "" {
			t.Errorf("inbox with limit 1 answered %+v, want message 4 of 2 and a next cursor", one)
		}
	})
	t.Run("limit bounds", func(t *testing.T) {
		h := newHarness(t)
		for _, q := range []string{"limit=0", "limit=201"} {
			if env := envelope(t, h.serve(req(t, http.MethodGet, "/api/inbox?"+q, "key k1", "test:s-ada", nil))); env.Code != "bad_query" || !hasField(env, "limit", "range") {
				t.Errorf("%s: %s %+v, want bad_query with a limit range field", q, env.Code, env.Fields)
			}
		}
	})
	t.Run("a cursor the store refuses", func(t *testing.T) {
		h := newHarness(t)
		h.msg.inboxErr = fmt.Errorf("wrapped: %w", store.ErrCursorMismatch)
		rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != store.CodeCursorMismatch {
			t.Errorf("answered %d %s, want 400 cursor_reader_mismatch", rec.Code, env.Code)
		}
	})
	t.Run("a read writes nothing", func(t *testing.T) {
		h := newHarness(t)
		h.msg.notices = []store.Notice{{ID: 1, Kind: store.RemovalRetracted, Thread: 8, By: 3, At: fakeNow}}
		for range 3 {
			if in := readInbox(t, h, "/api/inbox"); len(in.Items) != 2 || len(in.Notices) != 1 {
				t.Fatalf("a repeated read answered %+v, want both messages and the notice again", in)
			}
		}
		me := decode[MeAnswer](t, h.serve(req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil)))
		if len(h.msg.acks) != 0 || me.LastRead != nil {
			t.Errorf("reads left acks %+v and last read %v, want none", h.msg.acks, me.LastRead)
		}
	})
	t.Run("nothing unread has no token", func(t *testing.T) {
		h := newHarness(t)
		h.msg.read = map[uint64]bool{4: true, 5: true}
		if in := readInbox(t, h, "/api/inbox"); len(in.Items) != 0 || in.Total != 0 || in.Token != "" {
			t.Errorf("an empty inbox answered %+v, want no message and no token", in)
		}
	})
}

func TestInboxAck(t *testing.T) {
	t.Run("marks the page read and records the last read", func(t *testing.T) {
		h := newHarness(t)
		in := readInbox(t, h, "/api/inbox?limit=1")
		if rec := ackAs(t, h, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack answered %d %s", rec.Code, rec.Body)
		}
		if want := []store.Ack{{At: fakeNow, Head: fakeHead, Lo: 4, Hi: 4}}; !slices.Equal(h.msg.acks, want) {
			t.Errorf("acks %+v, want %+v", h.msg.acks, want)
		}
		if next := readInbox(t, h, "/api/inbox"); !slices.Equal(seqs(&next), []ids.Message{5}) {
			t.Errorf("after the ack the inbox lists %v, want 5 alone", seqs(&next))
		}
		me := decode[MeAnswer](t, h.serve(req(t, http.MethodGet, "/api/me", "key k1", "test:s-ada", nil)))
		if me.LastRead == nil || !me.LastRead.Equal(fakeNow) {
			t.Errorf("last read %v, want the ack's time %v", me.LastRead, fakeNow)
		}
	})
	t.Run("a page of notices alone", func(t *testing.T) {
		h := newHarness(t)
		h.msg.read = map[uint64]bool{4: true, 5: true}
		h.msg.notices = []store.Notice{{ID: 3, Kind: store.RemovalDeleted, Thread: 7, By: 1, At: fakeNow}, {ID: 7, Kind: store.RemovalRetracted, Thread: 8, By: 3, At: fakeNow}}
		in := readInbox(t, h, "/api/inbox")
		if in.Token == "" || len(in.Notices) != 2 || in.Notices[1].ID != 7 {
			t.Fatalf("inbox %+v, want both notices and a token", in)
		}
		if rec := ackAs(t, h, "key k1", "test:s-ada", in.Token); rec.Code != http.StatusNoContent || !slices.Equal(h.msg.acks, []store.Ack{{At: fakeNow, Head: fakeHead, NoticeThrough: 7}}) {
			t.Fatalf("ack answered %d %s with acks %+v, want the notices through 7", rec.Code, rec.Body, h.msg.acks)
		}
		if again := readInbox(t, h, "/api/inbox"); len(again.Notices) != 0 || again.Token != "" {
			t.Errorf("after the ack the inbox answered %+v, want no notice and no token", again)
		}
	})
	for _, tc := range []struct {
		name, key, session string
		token              func(wire.PageToken) wire.PageToken
	}{
		{name: "another identity's token on this credential", key: "key k1", session: "test:s-bob", token: func(v wire.PageToken) wire.PageToken { return v }},
		{name: "a token sealed for another credential", key: "key k2", session: "test:s-bob", token: func(v wire.PageToken) wire.PageToken { return v }},
		{name: "a token that does not open", key: "key k1", session: "test:s-ada", token: func(v wire.PageToken) wire.PageToken { return v[:len(v)-2] + "AA" }},
		{name: "an empty token", key: "key k1", session: "test:s-ada", token: func(wire.PageToken) wire.PageToken { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.ids.acts[binding{"k1", "test:s-bob"}] = 3
			in := readInbox(t, h, "/api/inbox")
			rec := ackAs(t, h, tc.key, tc.session, tc.token(in.Token))
			if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != CodeInboxToken || !strings.Contains(env.Remediation, "grelot inbox") || len(h.msg.acks) != 0 {
				t.Errorf("answer %d %s %q, acks %+v; want 409 inbox_token_invalid naming grelot inbox and no ack", rec.Code, env.Code, env.Remediation, h.msg.acks)
			}
		})
	}
	t.Run("an empty page's token never covers nothing", func(t *testing.T) {
		if (pageToken{who: 2}).covers() {
			t.Error("a token with no seq and no notice covers something")
		}
	})
}

// TestInboxPagesAckApart: with 120 unread and pages of 50, an ack marks
// only the seqs its page listed, and the counts are taken at each read.
func TestInboxPagesAckApart(t *testing.T) {
	unread120 := func(t *testing.T) *harness {
		h := newHarness(t)
		for i := range 118 {
			m := msgs()[0]
			m.ID = ids.Message(6 + i)
			h.msg.extra = append(h.msg.extra, m)
		}
		return h
	}
	t.Run("an ack of page 2 leaves page 1 unread", func(t *testing.T) {
		h := unread120(t)
		p1 := readInbox(t, h, "/api/inbox?limit=50")
		p2 := readInbox(t, h, "/api/inbox?limit=50&cursor="+p1.NextCursor)
		if p1.Total != 120 || p2.Offset != 50 || p2.Total != 120 || p2.PrevCursor == "" {
			t.Fatalf("pages offset %d total %d, then offset %d total %d prev %q; want 0 of 120 then 50 of 120 with a prev cursor", p1.Offset, p1.Total, p2.Offset, p2.Total, p2.PrevCursor)
		}
		if rec := ackAs(t, h, "key k1", "test:s-ada", p2.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack: %d %s", rec.Code, rec.Body)
		}
		if want := []store.Ack{{At: fakeNow, Head: fakeHead, Lo: 54, Hi: 103}}; !slices.Equal(h.msg.acks, want) {
			t.Errorf("acks %+v, want %+v", h.msg.acks, want)
		}
		again := readInbox(t, h, "/api/inbox?limit=50")
		if !slices.Equal(seqs(&again), seqs(&p1)) || again.Total != 70 {
			t.Errorf("after page 2's ack the first page lists %v of %d, want page 1's %v of 70", seqs(&again), again.Total, seqs(&p1))
		}
	})
	t.Run("after page 1's ack its next cursor starts the inbox", func(t *testing.T) {
		h := unread120(t)
		p1 := readInbox(t, h, "/api/inbox?limit=50")
		if rec := ackAs(t, h, "key k1", "test:s-ada", p1.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("ack: %d %s", rec.Code, rec.Body)
		}
		p2 := readInbox(t, h, "/api/inbox?limit=50&cursor="+p1.NextCursor)
		if p2.Offset != 0 || p2.Total != 70 || p2.PrevCursor != "" || len(p2.Items) != 50 || p2.Items[0].Ref.ID != 54 {
			t.Errorf("page 2 offset %d total %d prev %q first %v, want offset 0 of 70, no prev cursor, from message 54", p2.Offset, p2.Total, p2.PrevCursor, seqs(&p2)[:1])
		}
	})
}

func TestConversations(t *testing.T) {
	h := newHarness(t)
	cs := decode[httpwire.List[ConversationRow]](t, h.serve(req(t, http.MethodGet, "/api/conversations", "key k1", "test:s-ada", nil)))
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
		got := decode[PostAnswer](t, h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", postBody(rule.WakeNames, "amy", "zed"))))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) || !slices.Equal(got.Unmatched, []wire.Name{"zed"}) {
			t.Errorf("renamed %v unmatched %v, want amy now ada and zed unmatched", got.Renamed, got.Unmatched)
		}
		if len(h.msg.posts) != 1 || !slices.Equal(h.msg.posts[0].Routed, []ids.Identity{2}) {
			t.Errorf("stored %+v, want the post naming ada's id", h.msg.posts)
		}
	})
	t.Run("direct", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": "amy"}
		got := decode[PostAnswer](t, h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", b)))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) || len(h.msg.posts) != 1 || h.msg.posts[0].Target.Direct != 2 {
			t.Errorf("renamed %v posts %+v, want a direct post to ada answering amy now ada", got.Renamed, h.msg.posts)
		}
	})
	t.Run("an old name twice answers it once", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNames, "amy")
		b["notify_read"], b["by_ms"] = []wire.Name{"amy"}, 60000
		got := decode[PostAnswer](t, h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", b)))
		if !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) {
			t.Errorf("renamed %v, want amy now ada once", got.Renamed)
		}
	})
	t.Run("a retired name is no target", func(t *testing.T) {
		h := newHarness(t)
		b := postBody(rule.WakeNone)
		b["target"] = map[string]any{"kind": "direct", "name": "zed"}
		if rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", b)); rec.Code != http.StatusNotFound || len(h.msg.posts) != 0 {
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
	rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", b))
	got := decode[PostAnswer](t, rec)
	if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 || !slices.Equal(h.msg.posts[0].Routed, []ids.Identity{3, 3}) {
		t.Fatalf("answer %d %s, posts %+v; want both names routed to id 3", rec.Code, rec.Body, h.msg.posts)
	}
	want := []RenamedName{{Name: "bob", Now: IdentityRef{ID: 3, Name: "bea", Registered: true}}}
	if !slices.Equal(got.Renamed, want) || len(got.Unmatched) != 0 {
		t.Errorf("renamed %v unmatched %v, want bob now bea and nothing unmatched", got.Renamed, got.Unmatched)
	}
}

func TestTransferTakesACurrentNameOnly(t *testing.T) {
	h := newHarness(t)
	r := req(t, http.MethodPost, "/api/identities/amy/transfer", "session s1", "", map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"})
	r.Header.Set("If-Match", `"`+testTag(1)+`"`)
	if rec := h.serve(r); rec.Code != http.StatusNotFound || h.agt.rows[0].KeyID != "k1" {
		t.Errorf("answer %d, key %s, want 404 with ada still on k1", rec.Code, h.agt.rows[0].KeyID)
	}
}

func TestRenameChangesEveryHistorySender(t *testing.T) {
	h := newHarness(t)
	h.ids.rename(2, "ava")
	l := decode[httpwire.List[MessageRow]](t, h.serve(req(t, http.MethodGet, "/api/history", "session s1", "", nil)))
	for _, m := range l.Items {
		if m.Sender == nil || *m.Sender != (IdentityRef{ID: 2, Name: "ava", Registered: true}) {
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
		{name: "path", hint: &store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"}, want: &SubscriptionTarget{Kind: rule.TargetPath, Path: new(wire.WorkPath("/workspace/x"))}},
		{name: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.msg.hint = tc.hint
			rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", postBody(rule.WakeNone)))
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
// owner's), and every read of it carries a generic warning naming no rule.
func TestPostSecretWarning(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	h := newHarness(t)
	warned := postBody(rule.WakeNone)
	warned["body"] = secretBody
	rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", warned))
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
	owner := h.serve(req(t, http.MethodPost, "/api/posts", "session s1", "", subject))
	if o := decode[PostAnswer](t, owner); o.SecretWarning == nil || o.SecretWarning.Rule != "github-pat" || o.SecretWarning.Ref != o.Ref || strings.Contains(owner.Body.String(), "retract_by") {
		t.Errorf("the owner's post answered %s, want a warning on its subject with no retract_by", owner.Body)
	}
	if rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k1", "test:s-ada", postBody(rule.WakeNone))); strings.Contains(rec.Body.String(), "secret_warning") || h.msg.posts[2].SecretWarned {
		t.Errorf("a clean post answered %s, want no secret_warning", rec.Body)
	}
	read := h.serve(req(t, http.MethodGet, "/api/history?limit=50", "key k2", "test:s-bob", nil))
	l := decode[httpwire.List[MessageRow]](t, read)
	var flagged []ids.MessageRef
	for _, m := range l.Items {
		if m.SecretWarning != nil && m.SecretWarning.Generic {
			flagged = append(flagged, m.Ref)
		}
	}
	if len(flagged) != 2 || strings.Contains(read.Body.String(), "github-pat") || strings.Contains(read.Body.String(), `"rule"`) {
		t.Errorf("history flagged %v, body %s; want the two warned posts flagged generic and no rule", flagged, read.Body)
	}
	inbox := h.serve(req(t, http.MethodGet, "/api/inbox", "key k2", "test:s-bob", nil))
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
	if err := json.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	sc := doc.Components.Schemas
	for schema, fields := range map[string][]string{
		"PostAnswer":    {"ref", "secret_warning", "follow_hint", "renamed", "unmatched"},
		"SecretFlag":    {"generic"},
		"SecretWarning": {"rule", "ref", "retract_by"},
		"MessageRef":    {"kind", "id"},
		"RenamedName":   {"name", "now"},
		"NoticeRow":     {"id", "ref", "thread", "kind", "by", "at"},
		"MessageRow":    {"ref", "removed", "subject", "body", "secret_warning"},
		"RemovalRow":    {"kind", "by", "at"},
		"IdentityRef":   {"id", "name", "registered"},
		"InboxPage":     {"items", "total", "offset", "notices", "token"},
		"StatsAnswer":   {"posts"},
	} {
		for _, f := range fields {
			if _, ok := sc[schema].Properties[f]; !ok {
				t.Errorf("%s has no %s", schema, f)
			}
		}
	}
	var name struct {
		MaxLength int `json:"maxLength"`
	}
	if err := json.Unmarshal(sc["IdentityRow"].Properties["name"], &name); err != nil || name.MaxLength != wire.MaxHandleBytes {
		t.Errorf("IdentityRow.name takes %d bytes (%v), want a handle's %d", name.MaxLength, err, wire.MaxHandleBytes)
	}
	if got := sc["Reason"].Enum; !slices.Equal(got, []string{"work", "follow", "owner", "wait", "hold"}) {
		t.Errorf("subscription reasons %v, want work, follow, owner, wait and hold", got)
	}
	if p := sc["NoticeRow"].Properties; p["message"] != nil {
		t.Error("NoticeRow names its message by a bare id; a notice names it by ref")
	}
	if got := sc["MessageKind"].Enum; !slices.Equal(got, []string{"post", "announcement", "poll"}) {
		t.Errorf("message kinds %v, want post, announcement and poll", got)
	}
	if got := sc["RemovalKind"].Enum; !slices.Equal(got, []string{"deleted", "retracted"}) {
		t.Errorf("removal kinds %v, want deleted and retracted", got)
	}
}

// TestWritesAnswerWithoutReadingNames runs the handlers over fakes whose
// Identities.Names fails: each write below and an inbox page still answer
// with the names their results carry.
func TestWritesAnswerWithoutReadingNames(t *testing.T) {
	closed := errors.New("store: request ended")
	t.Run("post", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		rec := h.serve(req(t, http.MethodPost, "/api/posts", "key k2", "test:s-bob", postBody(rule.WakeNames, "amy")))
		got := decode[PostAnswer](t, rec)
		if rec.Code != http.StatusCreated || !slices.Equal(got.Renamed, []RenamedName{{Name: "amy", Now: IdentityRef{ID: 2, Name: "ada", Registered: true}}}) {
			t.Errorf("answer %d %s, want 201 with amy now ada", rec.Code, rec.Body)
		}
	})
	t.Run("reserve and renew", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		ada := IdentityRef{ID: 2, Name: "ada", Registered: true}
		rec := h.serve(req(t, http.MethodPost, "/api/reservations", "key k1", "test:s-ada", reserveBody(60_000)))
		if got := decode[ReservationRow](t, rec); rec.Code != http.StatusCreated || got.Holder != ada {
			t.Fatalf("reserve answered %d %s, want 201 held by ada", rec.Code, rec.Body)
		}
		rec = h.serve(req(t, http.MethodPost, "/api/reservations/1/renew", "key k1", "test:s-ada", map[string]any{"ttl_ms": 120_000}))
		if got := decode[ReservationRow](t, rec); rec.Code != http.StatusOK || got.Holder != ada {
			t.Errorf("renew answered %d %s, want 200 held by ada", rec.Code, rec.Body)
		}
	})
	transfer := req(t, http.MethodPost, "/api/identities/ada/transfer", "session s1", "", map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"})
	transfer.Header.Set("If-Match", `"`+testTag(1)+`"`)
	for _, w := range []struct {
		r    *http.Request
		name string
		want string
		code int
	}{
		{name: "register", r: req(t, http.MethodPost, "/api/register", "key k2", "test:s-new", registerBody("fay", "")), code: http.StatusCreated, want: `"fay"`},
		{name: "revive", r: req(t, http.MethodPost, "/api/revive", "key k1", "test:s-cyd", map[string]any{"ttl_ms": 3_600_000}), code: http.StatusOK, want: `"cyd"`},
		{name: "transfer", r: transfer, code: http.StatusOK, want: `"k9"`},
		{name: "set", r: req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"description": "contract"}), code: http.StatusOK, want: `"contract"`},
		{name: "revoke", r: req(t, http.MethodPost, "/api/delegates/review/revoke", "key k1", "test:s-ada", nil), code: http.StatusOK, want: `"ada/review"`},
		{name: "retract", r: req(t, http.MethodPost, "/api/posts/1/retract", "key k1", "test:s-ada", nil), code: http.StatusOK, want: `"name":"ada","id":2,"registered":true`},
		{name: "delete", r: req(t, http.MethodDelete, "/api/posts/2", "session u1", "", nil), code: http.StatusOK, want: `"registered":true`},
		{name: "replace", r: req(t, http.MethodPost, "/api/posts/1/replace", "key k1", "test:s-ada", map[string]any{"subject": "fixed", "body": "the right hash"}), code: http.StatusOK, want: `"name":"ada","id":2,"registered":true`},
	} {
		t.Run(w.name, func(t *testing.T) {
			h := newHarness(t)
			h.ids.namesErr = closed
			if rec := h.serve(w.r); rec.Code != w.code || !strings.Contains(rec.Body.String(), w.want) {
				t.Errorf("answered %d %s, want %d naming %s", rec.Code, rec.Body, w.code, w.want)
			}
		})
	}
	t.Run("inbox", func(t *testing.T) {
		h := newHarness(t)
		h.ids.namesErr = closed
		h.msg.notices = []store.Notice{{ID: 1, Kind: store.RemovalRetracted, Thread: 8, By: 3, At: fakeNow}}
		rec := h.serve(req(t, http.MethodGet, "/api/inbox", "key k1", "test:s-ada", nil))
		in := decode[InboxPage](t, rec)
		if rec.Code != http.StatusOK || len(in.Notices) != 1 || in.Notices[0].By.Name != "bob" || len(in.Items) != 2 || in.Items[0].Sender.Name != "ada" {
			t.Errorf("inbox answered %d %s, want both messages from ada and bob's notice", rec.Code, rec.Body)
		}
	})
}
