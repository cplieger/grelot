package server

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// A follow's target is {kind, path?, id?}: a path names its path, every
// other kind its id; a task or post follow takes no level, a path or
// thread follow requires one.
func TestFollowTargets(t *testing.T) {
	for _, tc := range []struct {
		body map[string]any
		want store.Follow
		name string
	}{
		{name: "path", body: map[string]any{"target": map[string]any{"kind": "path", "path": "/workspace/lib"}, "level": "tasks"}, want: store.Follow{Target: rule.Target{Kind: rule.TargetPath, Key: "/workspace/lib"}, Level: rule.LevelTasks, Who: 2}},
		{name: "thread", body: map[string]any{"target": map[string]any{"kind": "thread", "id": 9}, "level": "all"}, want: store.Follow{Target: rule.Target{Kind: rule.TargetThread, Key: "9"}, Level: rule.LevelAll, Who: 2}},
		{name: "task", body: map[string]any{"target": map[string]any{"kind": "task", "id": 31}}, want: store.Follow{Target: rule.Target{Kind: rule.TargetTask, Key: "31"}, Who: 2}},
		{name: "post", body: map[string]any{"target": map[string]any{"kind": "post", "id": 10552}}, want: store.Follow{Target: rule.Target{Kind: rule.TargetPost, Key: "10552"}, Who: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/v1/subscriptions/follow", "key k1", "s-ada", tc.body))
			if rec.Code != http.StatusNoContent || !slices.Equal(h.msg.follows, []store.Follow{tc.want}) {
				t.Errorf("answer %d %s, follows %+v, want %+v", rec.Code, rec.Body, h.msg.follows, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		body        map[string]any
		name, field string
		code        errcode.Code
	}{
		{name: "a post follow with a level", body: map[string]any{"target": map[string]any{"kind": "post", "id": 10552}, "level": "all"}, field: "level", code: errcode.FieldUnknown},
		{name: "a task follow with a level", body: map[string]any{"target": map[string]any{"kind": "task", "id": 31}, "level": "mentions"}, field: "level", code: errcode.FieldUnknown},
		{name: "a path follow with no level", body: map[string]any{"target": map[string]any{"kind": "path", "path": "/workspace/lib"}}, field: "level", code: errcode.FieldRequired},
		{name: "a path with no path", body: map[string]any{"target": map[string]any{"kind": "path"}, "level": "all"}, field: "target.path", code: errcode.FieldRequired},
		{name: "a path with an id", body: map[string]any{"target": map[string]any{"kind": "path", "path": "/workspace/lib", "id": 3}, "level": "all"}, field: "target.id", code: errcode.FieldUnknown},
		{name: "a thread with no id", body: map[string]any{"target": map[string]any{"kind": "thread"}, "level": "all"}, field: "target.id", code: errcode.FieldRequired},
		{name: "a post with a path", body: map[string]any{"target": map[string]any{"kind": "post", "id": 4, "path": "/workspace/lib"}}, field: "target.path", code: errcode.FieldUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/v1/subscriptions/follow", "key k1", "s-ada", tc.body))
			if env := envelope(t, rec); env.Code != codeBodyFields || !hasField(env, tc.field, tc.code) {
				t.Errorf("answer %d %s %+v, want body_fields_conflict with {%s, %s}", rec.Code, env.Code, env.Fields, tc.field, tc.code)
			}
			if len(h.msg.follows) != 0 {
				t.Errorf("follows %+v, want none", h.msg.follows)
			}
		})
	}
	t.Run("an unknown kind", func(t *testing.T) {
		h := newHarness(t)
		rec := h.serve(req(t, http.MethodPost, "/api/v1/subscriptions/follow", "key k1", "s-ada", map[string]any{"target": map[string]any{"kind": "card", "id": 3}}))
		if env := envelope(t, rec); env.Code != "invalid_body" || !hasField(env, "target.kind", errcode.FieldEnum) {
			t.Errorf("answer %d %s %+v, want invalid_body with {target.kind, enum}", rec.Code, env.Code, env.Fields)
		}
	})
}

// A task or post target resolves to its root in the store, whose
// refusals answer their code with a field error on the target's id, and
// on a delete on the query's id.
func TestFollowRootRefusals(t *testing.T) {
	for _, tc := range []struct {
		err    error
		code   errcode.Code
		detail string
		status int
	}{
		{err: store.ErrRootUnknown, code: "root_unknown", status: http.StatusNotFound},
		{err: &store.RootError{Err: store.ErrRootKindMismatch, Root: &store.RootRef{Kind: rule.AboutTask, ID: 31}}, code: "root_kind_mismatch", status: http.StatusBadRequest, detail: `{"root":{"kind":"task","id":31}}`},
		{err: store.ErrRootElsewhere, code: "root_elsewhere", status: http.StatusBadRequest},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			h := newHarness(t)
			h.msg.followErr = tc.err
			rec := h.serve(req(t, http.MethodPost, "/api/v1/subscriptions/follow", "key k1", "s-ada", map[string]any{"target": map[string]any{"kind": "post", "id": 10552}}))
			env := envelope(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || !hasField(env, "target.id", tc.code) || string(env.Detail) != tc.detail {
				t.Errorf("follow answer %d %s %+v %s, want %d %s with {target.id, %s} and detail %q", rec.Code, env.Code, env.Fields, env.Detail, tc.status, tc.code, tc.code, tc.detail)
			}
			rec = h.serve(req(t, http.MethodDelete, "/api/v1/subscriptions?kind=post&id=10552", "key k1", "s-ada", nil))
			if env := envelope(t, rec); rec.Code != tc.status || env.Code != tc.code || !hasField(env, "id", tc.code) {
				t.Errorf("unfollow answer %d %s %+v, want %d %s with {id, %s}", rec.Code, env.Code, env.Fields, tc.status, tc.code, tc.code)
			}
		})
	}
}

// history.list's about reads one root's comments and answers the root
// beside the page; an about that does not parse, one sent with a thread
// and a choice off a poll's list are refused; a valid ref naming nothing
// answers an empty page.
func TestHistoryAbout(t *testing.T) {
	root := msgs()[0]
	poll := msgs()[1]
	poll.Poll = &store.Poll{Options: []rule.OptionCount{{Option: "A"}, {Option: "B"}}}
	for _, tc := range []struct {
		root     *store.HistoryRoot
		name     string
		target   string
		wantKind rule.AboutKind
		wantRef  wire.MessageRef
		want     store.HistoryQuery
	}{
		{name: "a post", target: "/api/v1/history?about=post:1", root: &store.HistoryRoot{Message: &root}, wantKind: rule.AboutPost, wantRef: wire.MessageRef{Kind: wire.MessagePost, ID: 1}, want: store.HistoryQuery{About: store.About{Kind: rule.AboutPost, ID: 1}}},
		{name: "a poll by choice", target: "/api/v1/history?about=poll:2&choice=A", root: &store.HistoryRoot{Message: &poll}, wantKind: rule.AboutPoll, wantRef: wire.MessageRef{Kind: wire.MessagePoll, ID: 2}, want: store.HistoryQuery{About: store.About{Kind: rule.AboutPoll, ID: 2}, Choice: "A"}},
		{name: "a ref naming nothing", target: "/api/v1/history?about=post:999", want: store.HistoryQuery{About: store.About{Kind: rule.AboutPost, ID: 999}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.msg.root = tc.root
			rec := h.serve(req(t, http.MethodGet, tc.target, "key k1", "s-ada", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("answer %d %s", rec.Code, rec.Body)
			}
			got := decode[HistoryPage](t, rec)
			if q := h.msg.queries; len(q) != 1 || q[0].About != tc.want.About || q[0].Choice != tc.want.Choice || q[0].Thread != 0 || q[0].Reader != 2 {
				t.Errorf("store queries %+v, want about %+v choice %q read by @ada (2)", q, tc.want.About, tc.want.Choice)
			}
			if len(got.Items) != 0 {
				t.Errorf("items %+v, want none", got.Items)
			}
			switch {
			case tc.root == nil && got.Root != nil:
				t.Errorf("root %+v, want none", got.Root)
			case tc.root == nil:
			case got.Root == nil || got.Root.Kind != tc.wantKind || got.Root.Message == nil || got.Root.Message.Ref != tc.wantRef || got.Root.Task != nil:
				t.Errorf("root %+v, want kind %s with the message row %s", got.Root, tc.wantKind, tc.wantRef)
			case got.Root.Message.Comments == nil || got.Root.Message.Following == nil:
				t.Errorf("root row %+v, want its comments and following", got.Root.Message)
			}
		})
	}
	for _, tc := range []struct {
		name, target, field string
		code                errcode.Code
	}{
		{name: "about with a thread", target: "/api/v1/history?about=post:1&thread=7", field: "about", code: errcode.FieldDuplicate},
		{name: "a non-numeric id", target: "/api/v1/history?about=post:abc", field: "about", code: errcode.FieldMalformed},
		{name: "a task as the CLI names it", target: "/api/v1/history?about=task:T31", field: "about", code: errcode.FieldMalformed},
		{name: "an unknown kind", target: "/api/v1/history?about=note:1", field: "about", code: errcode.FieldMalformed},
		{name: "no id", target: "/api/v1/history?about=post", field: "about", code: errcode.FieldMalformed},
		{name: "a zero id", target: "/api/v1/history?about=post:0", field: "about", code: errcode.FieldMalformed},
		{name: "a signed id", target: "/api/v1/history?about=post:%2B1", field: "about", code: errcode.FieldMalformed},
		{name: "a choice on a post's list", target: "/api/v1/history?about=post:1&choice=A", field: "choice", code: errcode.FieldUnknown},
		{name: "a choice with no about", target: "/api/v1/history?choice=A", field: "choice", code: errcode.FieldUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodGet, tc.target, "key k1", "s-ada", nil))
			if env := envelope(t, rec); env.Code != codeBadQuery || !hasField(env, tc.field, tc.code) {
				t.Errorf("answer %d %s %+v, want bad_query with {%s, %s}", rec.Code, env.Code, env.Fields, tc.field, tc.code)
			}
			if len(h.msg.queries) != 0 {
				t.Errorf("store queries %+v, want none", h.msg.queries)
			}
		})
	}
}
