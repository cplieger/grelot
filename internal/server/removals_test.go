package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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
			method: http.MethodDelete, target: "/v1/posts/1", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalDeleted, Incarnation: testIncarnation, Ref: wire.MessageRef{Kind: wire.MessagePost, ID: 1}, By: 1},
		},
		{
			method: http.MethodDelete, target: "/v1/announcements/1", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalDeleted, Incarnation: testIncarnation, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 1}, By: 1},
		},
		{method: http.MethodDelete, target: "/v1/threads/7", admitted: "session s1", refused: "key k1", refusal: "person_required", want: http.StatusNoContent},
		{
			method: http.MethodPost, target: "/v1/posts/1/retract", admitted: "key k1", acting: "s-ada", refused: "session s1", refusal: "auth_key_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalRetracted, Incarnation: testIncarnation, Ref: wire.MessageRef{Kind: wire.MessagePost, ID: 1}, By: 2},
		},
		{
			method: http.MethodPost, target: "/v1/announcements/1/retract", admitted: "key k1", acting: "s-ada", refused: "session s1", refusal: "auth_key_required", want: http.StatusOK,
			remove: &store.Remove{Kind: store.RemovalRetracted, Incarnation: testIncarnation, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 1}, By: 2},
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
	rec := h.serve(req(t, http.MethodDelete, "/v1/posts/2", "session s1", "", nil))
	got := decode[MessageRow](t, rec)
	if rec.Code != http.StatusOK || got.Removed == nil || got.Removed.Kind != store.RemovalDeleted ||
		got.Removed.By != (IdentityRef{ID: 1, Name: "user", Registered: true}) || !got.Removed.At.Equal(fakeNow) {
		t.Fatalf("answer %d %s, want the tombstone deleted by @user", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"subject"`) || strings.Contains(rec.Body.String(), `"body"`) {
		t.Errorf("tombstone %s carries a subject or body", rec.Body)
	}
	again := h.serve(req(t, http.MethodDelete, "/v1/posts/2", "session s1", "", nil))
	if again.Code != http.StatusOK || again.Body.String() != rec.Body.String() {
		t.Errorf("repeat answered %d %s, want the tombstone unchanged", again.Code, again.Body)
	}
	if rec := h.serve(req(t, http.MethodDelete, "/v1/posts/9", "session s1", "", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("a missing message answered %d, want 404", rec.Code)
	}
	l := h.serve(req(t, http.MethodGet, "/v1/history", "key k1", "s-ada", nil))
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
		rec := h.serve(req(t, http.MethodPost, "/v1/posts/1/retract", "key k1", "s-ada", nil))
		got := decode[MessageRow](t, rec)
		if rec.Code != http.StatusOK || got.Removed == nil || got.Removed.Kind != store.RemovalRetracted || got.Removed.By.ID != 2 || got.Subject != nil {
			t.Fatalf("answer %d %s, want the tombstone retracted by ada", rec.Code, rec.Body)
		}
		if again := h.serve(req(t, http.MethodPost, "/v1/posts/1/retract", "key k1", "s-ada", nil)); again.Body.String() != rec.Body.String() {
			t.Errorf("repeat answered %s, want the tombstone unchanged", again.Body)
		}
	})
	t.Run("another identity", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/v1/posts/1/retract", "key k2", "s-bob", nil))
		if env := envelope(t, rec); rec.Code != http.StatusForbidden || env.Code != httpwireCode(string(wire.CodeNotSender)) {
			t.Errorf("answer %d %s, want 403 not_sender", rec.Code, env.Code)
		}
		if len(h.msg.removed) != 0 {
			t.Errorf("a refused retract removed %v", h.msg.removed)
		}
	})
	t.Run("a clock behind the record", func(t *testing.T) {
		h := newHarness(t)
		h.msg.clock = fakeNow.Add(time.Minute)
		rec := h.serve(req(t, http.MethodPost, "/v1/posts/1/retract", "key k1", "s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != httpwireCode(string(wire.CodeClockUnsettled)) {
			t.Errorf("answer %d %s, want 503 clock_unsettled", rec.Code, env.Code)
		}
		if len(h.msg.removed) != 0 {
			t.Errorf("a refused retract removed %v", h.msg.removed)
		}
		if rec := h.serve(req(t, http.MethodDelete, "/v1/posts/1", "session s1", "", nil)); rec.Code != http.StatusOK {
			t.Errorf("the owner's delete answered %d, want 200: it needs no clock", rec.Code)
		}
	})
	t.Run("past the hour", func(t *testing.T) {
		s, h := newServer(nil, time.Unix(4, 0).UTC().Add(store.RetractWindow+time.Second))
		h.serving(t, s)
		rec := h.serve(req(t, http.MethodPost, "/v1/announcements/5/retract", "key k1", "s-ada", nil))
		if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != httpwireCode(string(wire.CodeRetractClosed)) {
			t.Errorf("answer %d %s, want 409 retract_window_closed", rec.Code, env.Code)
		}
	})
}

func TestRemovalsCounted(t *testing.T) {
	h := newHarness(t)
	for _, r := range []*http.Request{
		req(t, http.MethodDelete, "/v1/posts/2", "session s1", "", nil),
		req(t, http.MethodDelete, "/v1/posts/2", "session s1", "", nil),
		req(t, http.MethodPost, "/v1/posts/1/retract", "key k1", "s-ada", nil),
		req(t, http.MethodPost, "/v1/posts/1/retract", "key k2", "s-bob", nil),
		req(t, http.MethodDelete, "/v1/threads/7", "session s1", "", nil),
		req(t, http.MethodDelete, "/v1/threads/9", "session s1", "", nil),
	} {
		h.serve(r)
	}
	rec := httptest.NewRecorder()
	h.metrics.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	for _, want := range []string{`grelot_removals_total{kind="deleted"} 2`, `grelot_removals_total{kind="retracted"} 1`} {
		if !strings.Contains(rec.Body.String(), want+"\n") {
			t.Errorf("/metrics lacks %s: a removal counts once, a repeat or a refusal never", want)
		}
	}
}

func TestDeleteThread(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodDelete, "/v1/threads/9", "session s1", "", nil))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != httpwireCode(string(wire.CodeTaskThread)) {
		t.Errorf("a task's thread answered %d %s, want 409 task_thread", rec.Code, env.Code)
	}
	if rec := h.serve(req(t, http.MethodDelete, "/v1/threads/7", "session s1", "", nil)); rec.Code != http.StatusNoContent || !slices.Equal(h.msg.deleted, []wire.ThreadID{7}) {
		t.Errorf("answer %d, deleted %v, want 204 and thread 7", rec.Code, h.msg.deleted)
	}
	rec = h.serve(req(t, http.MethodDelete, "/v1/threads/7", "session s1", "", nil))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
		t.Errorf("a repeat answered %d %s, want 404 not_found", rec.Code, env.Code)
	}
	m := httptest.NewRecorder()
	h.metrics.Handler().ServeHTTP(m, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	if want := `grelot_removals_total{kind="deleted"} 1`; !strings.Contains(m.Body.String(), want+"\n") {
		t.Errorf("/metrics lacks %s: a repeated thread delete is never counted", want)
	}
}

// historyBoundCase is one unkeyed row naming an existing object by id.
type historyBoundCase struct {
	name, method, target, p, session string
	body                             any
}

var historyBoundCases = []historyBoundCase{
	{name: "delete", method: http.MethodDelete, target: "/v1/posts/1", p: "session s1"},
	{name: "thread delete", method: http.MethodDelete, target: "/v1/threads/7", p: "session s1"},
	{name: "retract", method: http.MethodPost, target: "/v1/posts/1/retract", p: "key k1", session: "s-ada"},
	{name: "follow", method: http.MethodPut, target: "/v1/subscriptions", p: "key k1", session: "s-ada", body: map[string]any{"target": map[string]any{"task": 9}, "level": "all"}},
	{name: "unfollow", method: http.MethodDelete, target: "/v1/subscriptions?task=9", p: "key k1", session: "s-ada"},
}

// An unkeyed row naming an existing object by id, sent without
// Grelot-Incarnation or with another history's, answers 409
// incarnation_changed and changes nothing (design 5 "History-bound
// targets").
func TestHistoryBoundRowsRefuseAnotherHistory(t *testing.T) {
	for _, tc := range historyBoundCases {
		for _, inc := range []string{"", "inc-0"} {
			t.Run(tc.name+" "+inc, func(t *testing.T) {
				h := newHarness(t)
				h.msg.follows = []store.Follow{{Target: rule.Target{Kind: rule.TargetTask, Key: "9"}, Incarnation: testIncarnation, Level: rule.LevelAll, Who: 2}}
				r := req(t, tc.method, tc.target, tc.p, tc.session, tc.body)
				r.Header.Set(wire.HeaderIncarnation, inc)
				rec := h.serve(r)
				if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != httpwireCode(string(wire.CodeIncarnationChanged)) {
					t.Errorf("answer %d %s, want 409 incarnation_changed", rec.Code, env.Code)
				}
				if len(h.msg.removed)+len(h.msg.deleted) != 0 || len(h.msg.follows) != 1 {
					t.Errorf("a refused call wrote: removed %v, deleted %v, follows %+v", h.msg.removed, h.msg.deleted, h.msg.follows)
				}
			})
		}
	}
}

func TestHistoryBoundRowsDeclareIncarnation(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"posts.delete", "announcements.delete", "threads.delete", "posts.retract", "announcements.retract",
		"subscriptions.put", "subscriptions.delete",
		"tasks.take", "tasks.give", "tasks.release", "tasks.start", "tasks.link", "tasks.unlink",
		"tasks.wait", "tasks.done", "tasks.drop", "tasks.open",
	}
	var got []string
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		if slices.Contains(ep.Owners, historyOwner) {
			got = append(got, ep.Name)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("history-bound rows %v, want %v", got, want)
	}
}

func TestInboxNotices(t *testing.T) {
	h := newHarness(t)
	h.msg.notices = []store.Notice{
		{Kind: store.RemovalDeleted, Ref: wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 3}, Thread: 7, By: 1, At: fakeNow},
		{Kind: store.RemovalRetracted, Thread: 8, By: 4, At: fakeNow},
	}
	in := decode[InboxAnswer](t, h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-ada", nil)))
	if len(in.Notices) != 2 || in.Notices[0].Ref == nil || *in.Notices[0].Ref != (wire.MessageRef{Kind: wire.MessageAnnouncement, ID: 3}) || in.Notices[1].Ref != nil {
		t.Fatalf("notices %+v, want announcement:3's then thread 8's", in.Notices)
	}
	if in.Notices[1].By != (IdentityRef{ID: 4, Name: "zed"}) {
		t.Errorf("a retired actor renders %+v, want zed unregistered", in.Notices[1].By)
	}
	if again := decode[InboxAnswer](t, h.serve(req(t, http.MethodGet, "/v1/inbox", "key k1", "s-ada", nil))); len(again.Notices) != 0 {
		t.Errorf("a second read answered %+v, want each notice once", again.Notices)
	}
}

func TestStatsRemovalsFrame(t *testing.T) {
	h := newHarness(t)
	got := decode[StatsAnswer](t, h.serve(req(t, http.MethodGet, "/v1/stats?days=3", "key k1", "s-ada", nil))).Removals
	if got.Name != "grelot_removals_daily" || len(got.X) != 3 || len(got.Series) != 1 || got.Series[0].Key != string(store.RemovalRetracted) {
		t.Fatalf("frame %s x %v series %+v, want grelot_removals_daily over 3 days by retracted", got.Name, got.X, got.Series)
	}
	if v := got.Series[0].Values; v[2] == nil || *v[2] != 1 || v[0] == nil || *v[0] != 0 {
		t.Errorf("values %v, want 0, 0, 1", v)
	}
}
