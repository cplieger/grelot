package server

import (
	"encoding/json"
	"net/http"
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

func TestRemovalRowsAccess(t *testing.T) {
	for _, tc := range []struct {
		method, target string
		admitted       string
		refused        string
		refusal        string
		acting         string
		remove         *store.Remove
		want           int
	}{
		{
			method: http.MethodDelete, target: "/api/v1/posts/1", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalDeleted, Ref: wire.MessageRef{Kind: wire.MessagePost, ID: 1}, By: 1},
		},
		{
			method: http.MethodDelete, target: "/api/v1/announcements/1", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalDeleted, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 1}, By: 1},
		},
		{method: http.MethodDelete, target: "/api/v1/threads/7", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusNoContent},
		{
			method: http.MethodPost, target: "/api/v1/posts/1/retract", admitted: "key k1", acting: "s-ada", refused: "session s1", refusal: "auth_key_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalRetracted, Ref: wire.MessageRef{Kind: wire.MessagePost, ID: 1}, By: 2},
		},
		{
			method: http.MethodPost, target: "/api/v1/announcements/1/retract", admitted: "key k1", acting: "s-ada", refused: "session s1", refusal: "auth_key_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalRetracted, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 1}, By: 2},
		},
	} {
		t.Run(tc.method+" "+strings.ReplaceAll(tc.target, "/", " "), func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, tc.method, tc.target, tc.refused, "s-ada", nil))
			if env := envelope(t, rec); rec.Code != http.StatusForbidden || env.Code != httpwireCode(tc.refusal) {
				t.Errorf("%s: answer %d %s, want 403 %s", tc.refused, rec.Code, env.Code, tc.refusal)
			}
			if len(h.msg.removed)+len(h.msg.deleted) != 0 {
				t.Fatalf("a refused call removed %v %v", h.msg.removed, h.msg.deleted)
			}
			rec = h.serve(req(t, tc.method, tc.target, tc.admitted, tc.acting, nil))
			if rec.Code != tc.want {
				t.Errorf("%s: answer %d %s, want %d", tc.admitted, rec.Code, rec.Body, tc.want)
			}
			if tc.remove == nil {
				return
			}
			if !slices.Equal(h.msg.removes, []store.Remove{*tc.remove}) {
				t.Errorf("store removes %+v, want %+v", h.msg.removes, *tc.remove)
			}
			if got := decode[MessageRow](t, rec); got.Ref != tc.remove.Ref || got.Removed == nil {
				t.Errorf("answer %s, want the tombstone of %s", rec.Body, tc.remove.Ref)
			}
		})
	}
}

func TestOwnerDeleteLeavesATombstone(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodDelete, "/api/v1/posts/2", "session s1", "", nil))
	got := decode[MessageRow](t, rec)
	if rec.Code != http.StatusOK || got.Removed == nil || got.Removed.Kind != store.RemovalDeleted ||
		got.Removed.By != (IdentityRef{ID: 1, Name: "user", Registered: true}) || !got.Removed.At.Equal(fakeNow) {
		t.Fatalf("answer %d %s, want the tombstone deleted by @user", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"subject"`) || strings.Contains(rec.Body.String(), `"body"`) {
		t.Errorf("tombstone %s carries a subject or body", rec.Body)
	}
	again := h.serve(req(t, http.MethodDelete, "/api/v1/posts/2", "session s1", "", nil))
	if again.Code != http.StatusOK || again.Body.String() != rec.Body.String() {
		t.Errorf("repeat answered %d %s, want the tombstone unchanged", again.Code, again.Body)
	}
	if rec := h.serve(req(t, http.MethodDelete, "/api/v1/posts/9", "session s1", "", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("a missing message answered %d, want 404", rec.Code)
	}
	l := h.serve(req(t, http.MethodGet, "/api/v1/history", "key k1", "s-ada", nil))
	var page struct{ Items []map[string]json.RawMessage }
	if err := json.Unmarshal(l.Body.Bytes(), &page); err != nil || len(page.Items) != 5 {
		t.Fatalf("history %d %s: %v", l.Code, l.Body, err)
	}
	for i, m := range page.Items {
		_, removed := m["removed"]
		_, subject := m["subject"]
		if removed != (i == 1) || subject == removed {
			t.Errorf("history row %d: removed %v subject %v, want only message 2 as a tombstone", i+1, removed, subject)
		}
	}
}

func TestRetract(t *testing.T) {
	t.Run("the sender within the hour", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/v1/posts/1/retract", "key k1", "s-ada", nil))
		got := decode[MessageRow](t, rec)
		if rec.Code != http.StatusOK || got.Removed == nil || got.Removed.Kind != store.RemovalRetracted || got.Removed.By.ID != 2 || got.Subject != nil {
			t.Fatalf("answer %d %s, want the tombstone retracted by ada", rec.Code, rec.Body)
		}
		if again := h.serve(req(t, http.MethodPost, "/api/v1/posts/1/retract", "key k1", "s-ada", nil)); again.Body.String() != rec.Body.String() {
			t.Errorf("repeat answered %s, want the tombstone unchanged", again.Body)
		}
	})
	t.Run("another identity", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/v1/posts/1/retract", "key k2", "s-bob", nil))
		if env := envelope(t, rec); rec.Code != http.StatusForbidden || env.Code != httpwireCode(string(store.CodeNotSender)) {
			t.Errorf("answer %d %s, want 403 post_not_sender", rec.Code, env.Code)
		}
		if len(h.msg.removed) != 0 {
			t.Errorf("a refused retract removed %v", h.msg.removed)
		}
	})
	t.Run("past the hour", func(t *testing.T) {
		s, h := newServer(nil, time.Unix(4, 0).UTC().Add(store.RetractWindow+time.Second))
		h.serving(t, s)
		rec := h.serve(req(t, http.MethodPost, "/api/v1/announcements/5/retract", "key k1", "s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != httpwireCode(string(store.CodeRetractClosed)) {
			t.Errorf("answer %d %s, want 409 retract_window_closed", rec.Code, env.Code)
		}
	})
}

func TestDeleteThread(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodDelete, "/api/v1/threads/9", "session s1", "", nil))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != httpwireCode(string(store.CodeTaskThread)) {
		t.Errorf("a task's thread answered %d %s, want 409 task_thread", rec.Code, env.Code)
	}
	if rec := h.serve(req(t, http.MethodDelete, "/api/v1/threads/7", "session s1", "", nil)); rec.Code != http.StatusNoContent || !slices.Equal(h.msg.deleted, []wire.ThreadID{7}) {
		t.Errorf("answer %d, deleted %v, want 204 and thread 7", rec.Code, h.msg.deleted)
	}
	rec = h.serve(req(t, http.MethodDelete, "/api/v1/threads/7", "session s1", "", nil))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
		t.Errorf("a repeat answered %d %s, want 404 not_found", rec.Code, env.Code)
	}
}

func TestInboxNotices(t *testing.T) {
	h := newHarness(t)
	h.msg.notices = []store.Notice{
		{ID: 1, Kind: store.RemovalDeleted, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 3}, Thread: 7, By: 1, At: fakeNow},
		{ID: 2, Kind: store.RemovalRetracted, Thread: 8, By: 4, At: fakeNow},
	}
	in := decode[InboxPage](t, h.serve(req(t, http.MethodGet, "/api/v1/inbox", "key k1", "s-ada", nil)))
	if len(in.Notices) != 2 || in.Notices[0].Ref == nil || *in.Notices[0].Ref != (wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 3}) || in.Notices[1].Ref != nil {
		t.Fatalf("notices %+v, want announcement:3's then thread 8's", in.Notices)
	}
	if in.Notices[1].By != (IdentityRef{ID: 4, Name: "zed"}) {
		t.Errorf("a retired actor renders %+v, want zed unregistered", in.Notices[1].By)
	}
	if rec := h.serve(req(t, http.MethodPost, "/api/v1/inbox/ack", "key k1", "s-ada", map[string]any{"token": in.Token})); rec.Code != http.StatusNoContent {
		t.Fatalf("ack: %d %s", rec.Code, rec.Body)
	}
	if again := decode[InboxPage](t, h.serve(req(t, http.MethodGet, "/api/v1/inbox", "key k1", "s-ada", nil))); len(again.Notices) != 0 {
		t.Errorf("a read after the ack answered %+v, want each notice gone", again.Notices)
	}
}

func TestRetractAReturnedRef(t *testing.T) {
	h := newHarness(t)
	posted := decode[PostAnswer](t, h.serve(keyed(req(t, http.MethodPost, "/api/v1/posts", "key k2", "s-bob", postBody(rule.WakeNone)), "p1")))
	rec := h.serve(req(t, http.MethodPost, "/api/v1/posts/"+strconv.FormatUint(uint64(posted.Ref.ID), 10)+"/retract", "key k2", "s-bob", nil))
	got := decode[MessageRow](t, rec)
	if rec.Code != http.StatusOK || got.Ref != posted.Ref || got.Removed == nil || got.Removed.By.ID != 3 {
		t.Fatalf("retracting %s answered %d %s, want bob's tombstone of it", posted.Ref, rec.Code, rec.Body)
	}
	l := h.serve(req(t, http.MethodGet, "/api/v1/history", "key k1", "s-ada", nil))
	var page struct{ Items []MessageRow }
	if err := json.Unmarshal(l.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Items {
		if (m.Ref == posted.Ref) != (m.Removed != nil) {
			t.Errorf("history row %s removed %v, want only %s removed", m.Ref, m.Removed != nil, posted.Ref)
		}
	}
}

func TestRetractRepeatChecksTheSender(t *testing.T) {
	h := newHarness(t)
	if rec := h.serve(req(t, http.MethodPost, "/api/v1/posts/1/retract", "key k1", "s-ada", nil)); rec.Code != http.StatusOK {
		t.Fatalf("ada's retract answered %d %s", rec.Code, rec.Body)
	}
	rec := h.serve(req(t, http.MethodPost, "/api/v1/posts/1/retract", "key k2", "s-bob", nil))
	if env := envelope(t, rec); rec.Code != http.StatusForbidden || env.Code != httpwireCode(string(store.CodeNotSender)) {
		t.Errorf("bob's repeat answered %d %s, want 403 post_not_sender", rec.Code, env.Code)
	}
}

func TestConversationPreviewIsRedacted(t *testing.T) {
	h := newHarness(t)
	if rec := h.serve(req(t, http.MethodDelete, "/api/v1/posts/5", "session s1", "", nil)); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	got := decode[httpwire.List[ConversationRow]](t, h.serve(req(t, http.MethodGet, "/api/v1/conversations", "key k1", "s-ada", nil)))
	if len(got.Items) != 1 || got.Items[0].Last.Removed == nil || got.Items[0].Last.Subject != nil || got.Items[0].Last.Body != nil {
		t.Errorf("conversations %+v, want thread 7's preview as post:5's tombstone", got.Items)
	}
}
