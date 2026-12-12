package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// commentBody is a comment on the root of kind about with id, which names
// no target.
func commentBody(kind string, id int, wake rule.Wake, names ...wire.Name) map[string]any {
	b := postBody(wake, names...)
	delete(b, "target")
	b["about"] = map[string]any{"kind": kind, "id": id}
	if kind == "poll" {
		b["choice"] = "A"
	}
	return b
}

// Every shape refusal of about, target, wake and choice answers its field
// error under body_fields_conflict, or under invalid_body
// where the decoder holds the field's enum; nothing is posted.
func TestPostAboutShape(t *testing.T) {
	edit := func(b map[string]any, f func(map[string]any)) map[string]any { f(b); return b }
	for _, tc := range []struct {
		body        map[string]any
		name, field string
		envelope    errcode.Code
		code        errcode.Code
	}{
		{name: "no about", body: edit(postBody(rule.WakeNone), func(b map[string]any) { delete(b, "about") }), field: "about", code: errcode.FieldRequired},
		{name: "a task with no id", body: edit(commentBody("task", 3, rule.WakeNone), func(b map[string]any) { b["about"] = map[string]any{"kind": "task"} }), field: "about.id", code: errcode.FieldRequired},
		{name: "none with an id", body: edit(postBody(rule.WakeNone), func(b map[string]any) { b["about"] = map[string]any{"kind": "none", "id": 3} }), field: "about.id", code: errcode.FieldUnknown},
		{name: "an unknown kind", body: edit(postBody(rule.WakeNone), func(b map[string]any) { b["about"] = map[string]any{"kind": "x"} }), field: "about.kind", code: errcode.FieldEnum, envelope: "invalid_body"},
		{name: "none with no target", body: edit(postBody(rule.WakeNone), func(b map[string]any) { delete(b, "target") }), field: "target", code: errcode.FieldRequired},
		{name: "a comment with a target", body: edit(commentBody("post", 5, rule.WakeNone), func(b map[string]any) {
			b["target"] = map[string]any{"kind": "path", "path": "/workspace/x"}
		}), field: "target", code: errcode.FieldUnknown},
		{name: "wake all on a post comment", body: commentBody("post", 5, rule.WakeAll), field: "wake", code: errcode.FieldEnum},
		{name: "wake all on a task comment", body: commentBody("task", 3, rule.WakeAll), field: "wake", code: errcode.FieldEnum},
		{name: "wake names on a ballot", body: commentBody("poll", 5, rule.WakeNames, "bob"), field: "wake", code: errcode.FieldEnum},
		{name: "a ballot with no choice", body: edit(commentBody("poll", 5, rule.WakeNone), func(b map[string]any) { delete(b, "choice") }), field: "choice", code: errcode.FieldRequired},
		{name: "a choice off a ballot", body: edit(commentBody("post", 5, rule.WakeNone), func(b map[string]any) { b["choice"] = "A" }), field: "choice", code: errcode.FieldUnknown},
		{name: "a choice on a root", body: edit(postBody(rule.WakeNone), func(b map[string]any) { b["choice"] = "A" }), field: "choice", code: errcode.FieldUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", tc.body))
			want := tc.envelope
			if want == "" {
				want = codeBodyFields
			}
			if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != want || !hasField(env, tc.field, tc.code) {
				t.Errorf("answer %d %s %+v, want 400 %s with {%s, %s}", rec.Code, env.Code, env.Fields, want, tc.field, tc.code)
			}
			if len(h.msg.posts) != 0 {
				t.Errorf("%d posts stored, want none", len(h.msg.posts))
			}
		})
	}
}

// A comment goes to the store with its root and no target; a ballot with
// its choice. Its answer carries the root's count and following, never a
// follow hint.
func TestPostComment(t *testing.T) {
	h := newHarness(t)
	h.msg.hint = &store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"}
	rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", commentBody("poll", 10560, rule.WakeNone)))
	if rec.Code != http.StatusCreated || len(h.msg.posts) != 1 {
		t.Fatalf("answer %d %s, posts %+v", rec.Code, rec.Body, h.msg.posts)
	}
	p := h.msg.posts[0]
	if p.About != (store.About{Kind: rule.AboutPoll, ID: 10560}) || p.Choice != "A" || p.Target.Kind != "" {
		t.Errorf("stored about %+v choice %q target %+v", p.About, p.Choice, p.Target)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if string(got["comments"]) != "1" || string(got["following"]) != "false" || got["follow_hint"] != nil {
		t.Errorf("answer %s, want comments 1, following false and no follow_hint", rec.Body)
	}
	if string(got["about"]) != `{"id":10560,"subject":"s","kind":"poll"}` {
		t.Errorf("about %s, want the poll with its subject", got["about"])
	}
}

// Each state refusal of a root resolves to its code and status with a
// field error on about.id, or on choice for an unknown choice, and the
// codes that tell the caller a fact carry it as their detail.
func TestPostRootRefusals(t *testing.T) {
	closes := time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		err    error
		code   errcode.Code
		field  string
		detail string
		status int
	}{
		{err: store.ErrRootUnknown, code: "root_unknown", status: http.StatusNotFound, field: "about.id"},
		{
			err:  &store.RootError{Err: store.ErrRootKindMismatch, Root: &store.RootRef{Kind: rule.AboutTask, ID: 31}},
			code: "root_kind_mismatch", status: http.StatusBadRequest, field: "about.id", detail: `{"root":{"kind":"task","id":31}}`,
		},
		{err: store.ErrRootElsewhere, code: "root_elsewhere", status: http.StatusBadRequest, field: "about.id"},
		{
			err:  &store.RootError{Err: store.ErrPollClosed, ClosesAt: closes},
			code: "poll_closed", status: http.StatusConflict, field: "about.id", detail: `{"closes_at":"2026-12-11T14:00:00Z"}`,
		},
		{err: store.ErrPollUnreached, code: "poll_unreached", status: http.StatusForbidden, field: "about.id"},
		{
			err:  &store.RootError{Err: store.ErrPollChoiceUnknown, Options: []string{"A", "B"}},
			code: "poll_choice_unknown", status: http.StatusBadRequest, field: "choice", detail: `{"options":["A","B"]}`,
		},
		{
			err:  &store.RootError{Err: store.ErrPollVoted, Ballot: &wire.MessageRef{Kind: wire.MessagePost, ID: 10561}},
			code: "poll_voted", status: http.StatusConflict, field: "about.id", detail: `{"ballot":{"kind":"post","id":10561}}`,
		},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			h := newHarness(t)
			h.msg.postErr = tc.err
			rec := h.serve(req(t, http.MethodPost, "/api/v1/posts", "key k1", "s-ada", commentBody("poll", 10560, rule.WakeNone)))
			env := envelope(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || !hasField(env, tc.field, tc.code) {
				t.Errorf("answer %d %s %+v, want %d %s with {%s, %s}", rec.Code, env.Code, env.Fields, tc.status, tc.code, tc.field, tc.code)
			}
			if string(env.Detail) != tc.detail {
				t.Errorf("detail %s, want %q", env.Detail, tc.detail)
			}
		})
	}
}

// A server post's row carries its status, its actor and its fact, with no
// subject and no body; a comment's row carries its root's subject, and a
// removed root's row says removed instead.
func TestRowsOfServerPostsAndComments(t *testing.T) {
	h := newHarness(t)
	h.msg.extra = []store.Message{
		{
			ID: 6, Thread: 7, At: time.Unix(6, 0).UTC(), Wake: rule.WakeNone, Target: store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"},
			About: store.About{Kind: rule.AboutTask, ID: 31, Subject: "retry loops"}, Status: rule.StatusReady, Actor: 3, Task: 31, Subject: "ready", Body: "x",
		},
		{
			ID: 7, Thread: 7, At: time.Unix(7, 0).UTC(), Wake: rule.WakeNone, Sender: 3, Target: store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"},
			About: store.About{Kind: rule.AboutPost, ID: 1, Subject: "s"}, Subject: "agreed", Body: "b",
		},
		{
			ID: 8, Thread: 7, At: time.Unix(8, 0).UTC(), Wake: rule.WakeNone, Sender: 3, Target: store.Target{Kind: rule.ThreadPath, Path: "/workspace/x"},
			About: store.About{Kind: rule.AboutPost, ID: 4, Removed: true}, Subject: "late", Body: "b",
		},
	}
	rec := h.serve(req(t, http.MethodGet, "/api/v1/history?limit=10", "key k1", "s-ada", nil))
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 8 {
		t.Fatalf("answer %d %s: %v", rec.Code, rec.Body, err)
	}
	byRef := map[string]map[string]json.RawMessage{}
	for _, m := range page.Items {
		byRef[string(m["ref"])] = m
	}
	status := byRef[`{"kind":"post","id":6}`]
	if string(status["status"]) != `"ready"` || string(status["task"]) != "31" || !strings.Contains(string(status["actor"]), `"id":3`) {
		t.Errorf("status row %v, want status ready, task 31 and actor 3", status)
	}
	if status["subject"] != nil || status["body"] != nil {
		t.Errorf("status row carries subject %s body %s, want neither", status["subject"], status["body"])
	}
	if got := string(byRef[`{"kind":"post","id":7}`]["about"]); got != `{"id":1,"subject":"s","kind":"post"}` {
		t.Errorf("comment about %s, want its root's subject", got)
	}
	if got := string(byRef[`{"kind":"post","id":8}`]["about"]); got != `{"id":4,"removed":true,"kind":"post"}` {
		t.Errorf("comment on a removed root: about %s, want removed", got)
	}
}
