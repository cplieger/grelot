//go:build fixture

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/fixture"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

var _ Tasks = (*fixture.Tasks)(nil)

// The callers the task tests act as: ada and bob through their keys, and
// the owner's session as @user.
const (
	asAda  = "key k1|s-ada"
	asBob  = "key k2|s-bob"
	asUser = "session u1|"
)

var testNow = time.Unix(1000, 0).UTC()

type taskHarness struct {
	*harness
	tasks *fixture.Tasks
}

func newTaskHarness(t testing.TB) *taskHarness {
	t.Helper()
	var ids *fakeIdentities
	tasks := fixture.New(func() time.Time { return testNow }, func(n wire.Name, current bool) (wire.IdentityID, bool) {
		id, _, ok := ids.resolve(n, current)
		return id, ok
	})
	s, h := newServer(tasks, testNow)
	ids = h.ids
	return &taskHarness{harness: h.serving(t, s), tasks: tasks}
}

// call serves method target as who (one of the as* callers) with body.
func (h *taskHarness) call(t testing.TB, who, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	return h.serve(req(t, method, target, p, session, body))
}

// update serves a POST to an update row carrying If-Match: tag.
func (h *taskHarness) update(t testing.TB, who, target, tag string, body any) *httptest.ResponseRecorder {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	r := req(t, http.MethodPost, target, p, session, body)
	r.Header.Set("If-Match", `"`+tag+`"`)
	return h.serve(r)
}

// create posts body to /api/tasks as ada and answers the created row.
func (h *taskHarness) create(t testing.TB, body map[string]any) TaskRow {
	t.Helper()
	if body["path"] == nil {
		body["path"] = "/workspace/grelot"
	}
	rec := h.call(t, asAda, http.MethodPost, "/api/tasks", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
	}
	return decode[TaskRow](t, rec)
}

func taskURL(id wire.TaskID, verb string) string {
	if verb == "" {
		return fmt.Sprintf("/api/tasks/%d", id)
	}
	return fmt.Sprintf("/api/tasks/%d/%s", id, verb)
}

// wantCode checks rec is a refusal with status and code.
func wantCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) httpwire.Envelope {
	t.Helper()
	env := envelope(t, rec)
	if rec.Code != status || string(env.Code) != code {
		t.Errorf("answer %d %s (%s), want %d %s", rec.Code, env.Code, env.Message, status, code)
	}
	return env
}

func TestTaskCreateCarriesTag(t *testing.T) {
	h := newTaskHarness(t)
	got := h.create(t, map[string]any{"title": "only a title"})
	if got.State != rule.Open || got.Column != rule.ColumnAvailable || got.Owner != nil || got.Tag == "" {
		t.Errorf("created %+v, want an unowned available open task with a tag", got)
	}
	read := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(got.ID, ""), nil))
	if read.Tag != got.Tag {
		t.Errorf("GET tag %v, create answered %v", read.Tag, got.Tag)
	}
	list := decode[httpwire.List[TaskRow]](t, h.call(t, asAda, http.MethodGet, "/api/tasks", nil))
	if len(list.Items) != 1 || list.Items[0].Tag != got.Tag {
		t.Errorf("list %+v, want the one task with tag %v", list.Items, got.Tag)
	}
	rec := h.call(t, asAda, http.MethodGet, taskURL(got.ID, ""), nil)
	for _, field := range []string{`"refs":[]`, `"needs":[]`, `"needed_by":[]`} {
		if !strings.Contains(rec.Body.String(), field) {
			t.Errorf("task row %s lacks %s", rec.Body, field)
		}
	}
}

func TestTaskCreateChecks(t *testing.T) {
	for _, tc := range []struct {
		body  map[string]any
		name  string
		code  string
		field string
	}{
		{name: "owned draft", body: map[string]any{"title": "d", "state": "draft", "own": true}, code: "task_draft"},
		{name: "revisit on open", body: map[string]any{"title": "o", "revisit": testNow.Format(time.RFC3339)}, code: "invalid_body", field: "revisit"},
		{name: "done at create", body: map[string]any{"title": "o", "state": "done"}, code: "invalid_body", field: "state"},
		{name: "unknown project", body: map[string]any{"title": "o", "project": 9}, code: "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTaskHarness(t)
			tc.body["path"] = "/workspace/grelot"
			rec := h.call(t, asAda, http.MethodPost, "/api/tasks", tc.body)
			env := envelope(t, rec)
			if string(env.Code) != tc.code || (tc.field != "" && !slices.ContainsFunc(env.Fields, func(f httpwire.EnvelopeField) bool { return f.Path == tc.field })) {
				t.Errorf("answer %d %s %+v, want %s on %q", rec.Code, env.Code, env.Fields, tc.code, tc.field)
			}
			list := decode[httpwire.List[TaskRow]](t, h.call(t, asAda, http.MethodGet, "/api/tasks", nil))
			if len(list.Items) != 0 {
				t.Errorf("a refused create stored %d tasks", len(list.Items))
			}
		})
	}
}

func TestDraftNeverOwnedOnEveryWritePath(t *testing.T) {
	h := newTaskHarness(t)
	d := h.create(t, map[string]any{"title": "idea", "state": "draft"})
	for _, tc := range []struct {
		name, verb string
		body       any
	}{
		{"take", "take", map[string]any{}},
		{"take start", "take", map[string]any{"start": true}},
		{"give", "give", map[string]any{"to": "bob"}},
		{"release", "release", nil},
		{"begin", "begin", nil},
		{"done", "done", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, tc.verb), tc.body), http.StatusConflict, "task_draft")
			if !strings.Contains(env.Message, "open") {
				t.Errorf("message %q does not name the promotion action", env.Message)
			}
		})
	}
	t.Run("update owner", func(t *testing.T) {
		wantCode(t, h.update(t, asAda, taskURL(d.ID, "update"), d.Tag, map[string]any{"owner": "ada"}), http.StatusConflict, "task_draft")
	})
	after := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(d.ID, ""), nil))
	if after.Owner != nil || after.Tag != d.Tag || after.State != rule.Draft {
		t.Errorf("after the refused writes the draft is %+v, want it unchanged", after)
	}
}

func TestPromotionKeepsTheRecord(t *testing.T) {
	h := newTaskHarness(t)
	proj := decode[ProjectRow](t, h.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "p", "paths": []string{"/workspace/grelot"}}))
	need := h.create(t, map[string]any{"title": "need"})
	d := h.create(t, map[string]any{"title": "idea", "body": "the body", "state": "draft", "project": proj.ID})
	linked := decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, "link"), map[string]any{"needs": need.ID}))
	rec := h.call(t, asAda, http.MethodPost, taskURL(d.ID, "open"), map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("open: %d %s", rec.Code, rec.Body)
	}
	open := decode[TaskRow](t, rec)
	if open.ID != d.ID || open.Body != "the body" || open.Project == nil || *open.Project != proj.ID ||
		!slices.Equal(open.Needs, linked.Needs) || open.State != rule.Open || open.Owner != nil {
		t.Errorf("promoted %+v, want draft %d's record, open and unowned", open, d.ID)
	}
	again := decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, "open"), map[string]any{}))
	if again.Tag != open.Tag {
		t.Errorf("open on an open task changed it: tag %v, was %v", again.Tag, open.Tag)
	}
	env := wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, "open"), map[string]any{"own": true}), http.StatusConflict, "task_already_open")
	if !strings.Contains(env.Message, "take") {
		t.Errorf("task_already_open message %q does not name take", env.Message)
	}
	if after := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(d.ID, ""), nil)); after.Owner != nil || after.Tag != open.Tag {
		t.Errorf("open with own on an open task changed it: %+v", after)
	}
	d2 := h.create(t, map[string]any{"title": "idea 2", "state": "draft"})
	owned := decode[TaskRow](t, h.call(t, asBob, http.MethodPost, taskURL(d2.ID, "open"), map[string]any{"own": true}))
	if owned.State != rule.Open || owned.Owner == nil || owned.Owner.ID != 3 {
		t.Errorf("open with own = %+v, want open and owned by bob", owned)
	}
}

func TestUpdateTakesIfMatch(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "t"})
	t.Run("missing", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(task.ID, "update"), map[string]any{"title": "x"}), http.StatusPreconditionRequired, "if_match_required")
	})
	t.Run("other open", func(t *testing.T) {
		other := []byte(task.Tag)
		other[0] ^= 1
		wantCode(t, h.update(t, asAda, taskURL(task.ID, "update"), string(other), map[string]any{"title": "x"}), http.StatusPreconditionFailed, "stale_version")
	})
	rec := h.update(t, asAda, taskURL(task.ID, "update"), task.Tag, map[string]any{"title": "renamed"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	got := decode[TaskRow](t, rec)
	if got.Title != "renamed" || got.Tag == task.Tag {
		t.Errorf("updated %+v, want the new title under a new tag", got)
	}
	t.Run("stale", func(t *testing.T) {
		wantCode(t, h.update(t, asAda, taskURL(task.ID, "update"), task.Tag, map[string]any{"title": "x"}), http.StatusPreconditionFailed, "stale_version")
	})
	t.Run("revisit on an open task", func(t *testing.T) {
		env := wantCode(t, h.update(t, asAda, taskURL(task.ID, "update"), got.Tag, map[string]any{"revisit": testNow.Format(time.RFC3339)}), http.StatusBadRequest, "invalid_body")
		if !hasField(env, "revisit", errcode.FieldEnum) {
			t.Errorf("fields %+v, want revisit", env.Fields)
		}
	})
	t.Run("state along the table", func(t *testing.T) {
		wantCode(t, h.update(t, asAda, taskURL(task.ID, "update"), got.Tag, map[string]any{"state": "draft"}), http.StatusConflict, "task_transition")
	})
}

// Design 10 "An edit keeps what it did not send", cases a to d on
// tasks.update and on projects.update; the CLI's reread is work_test's.
func TestAnEditKeepsWhatItDidNotSend(t *testing.T) {
	h := newTaskHarness(t)
	need := h.create(t, map[string]any{"title": "need"})
	revisit := testNow.Add(time.Hour).Format(time.RFC3339)
	t1 := h.create(t, map[string]any{"title": "t1", "body": "the body", "state": "draft", "revisit": revisit})
	t1 = decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(t1.ID, "link"), map[string]any{"needs": need.ID}))
	t1 = decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), t1.Tag, map[string]any{"refs": []string{"PR 7"}}))
	read := func() TaskRow { return decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(t1.ID, ""), nil)) }
	kept := func(t *testing.T, got TaskRow, body string) {
		t.Helper()
		if got.Body != body || len(got.Needs) != 1 || got.Needs[0] != need.ID || got.Revisit == nil || len(got.Refs) != 1 {
			t.Errorf("after the update T1 = %+v, want body %q, the link, revisit and refs kept", got, body)
		}
	}
	t.Run("a: a title update keeps the rest, clear clears the body", func(t *testing.T) {
		got := decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), read().Tag, map[string]any{"title": "t1a"}))
		if got.Title != "t1a" {
			t.Errorf("title = %q, want t1a", got.Title)
		}
		kept(t, got, "the body")
		wantCode(t, h.update(t, asAda, taskURL(t1.ID, "update"), got.Tag, map[string]any{"body": "x", "clear": []string{"body"}}), http.StatusBadRequest, "invalid_body")
		got = decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), got.Tag, map[string]any{"clear": []string{"body"}}))
		kept(t, got, "")
		decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), got.Tag, map[string]any{"body": "the body"}))
	})
	t.Run("b: an update without a field keeps it", func(t *testing.T) {
		got := decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), read().Tag, json.RawMessage(`{"title":"t1b"}`)))
		if got.Title != "t1b" {
			t.Errorf("title = %q, want t1b", got.Title)
		}
		kept(t, got, "the body")
	})
	t.Run("a member sent as null is refused and kept", func(t *testing.T) {
		env := wantCode(t, h.update(t, asAda, taskURL(t1.ID, "update"), read().Tag, json.RawMessage(`{"body":null}`)), http.StatusBadRequest, "invalid_body")
		if !slices.ContainsFunc(env.Fields, func(f httpwire.EnvelopeField) bool { return f.Path == "body" && f.Code == "malformed" }) {
			t.Errorf("fields %+v, want body malformed", env.Fields)
		}
		kept(t, read(), "the body")
	})
	t.Run("c: a second update from one tag on another field writes nothing", func(t *testing.T) {
		from := read()
		decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), from.Tag, map[string]any{"title": "by A"}))
		wantCode(t, h.update(t, asBob, taskURL(t1.ID, "update"), from.Tag, map[string]any{"body": "by B"}), http.StatusPreconditionFailed, "stale_version")
		if got := read(); got.Title != "by A" || got.Body != "the body" {
			t.Errorf("T1 = title %q body %q, want A's title and the body unchanged", got.Title, got.Body)
		}
	})
	t.Run("d: a second update from one tag on the same field writes nothing", func(t *testing.T) {
		from := read()
		decode[TaskRow](t, h.update(t, asAda, taskURL(t1.ID, "update"), from.Tag, map[string]any{"title": "A again"}))
		wantCode(t, h.update(t, asBob, taskURL(t1.ID, "update"), from.Tag, map[string]any{"title": "B again"}), http.StatusPreconditionFailed, "stale_version")
		if got := read(); got.Title != "A again" {
			t.Errorf("T1's title = %q, want A's", got.Title)
		}
	})

	rec := h.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "v2", "paths": []string{"/workspace/grelot"}, "outcome": "ship"})
	p := decode[ProjectRow](t, rec)
	url := fmt.Sprintf("/api/projects/%d/update", p.ID)
	readProject := func() ProjectRow {
		list := decode[httpwire.List[ProjectRow]](t, h.call(t, asAda, http.MethodGet, "/api/projects", nil))
		return list.Items[0]
	}
	t.Run("a on projects", func(t *testing.T) {
		got := decode[ProjectRow](t, h.update(t, asAda, url, p.Tag, map[string]any{"name": "v2a"}))
		if got.Name != "v2a" || got.Outcome != "ship" || len(got.Paths) != 1 {
			t.Errorf("project = %+v, want the new name, the outcome and paths kept", got)
		}
		wantCode(t, h.update(t, asAda, url, got.Tag, map[string]any{"outcome": "x", "clear": []string{"outcome"}}), http.StatusBadRequest, "invalid_body")
		got = decode[ProjectRow](t, h.update(t, asAda, url, got.Tag, map[string]any{"clear": []string{"outcome"}}))
		if got.Outcome != "" || got.Name != "v2a" {
			t.Errorf("project = %+v, want no outcome and the name kept", got)
		}
		decode[ProjectRow](t, h.update(t, asAda, url, got.Tag, map[string]any{"outcome": "ship"}))
	})
	t.Run("b on projects", func(t *testing.T) {
		got := decode[ProjectRow](t, h.update(t, asAda, url, readProject().Tag, json.RawMessage(`{"name":"v2b"}`)))
		if got.Name != "v2b" || got.Outcome != "ship" {
			t.Errorf("project = %+v, want the new name and the outcome kept", got)
		}
	})
	t.Run("null on projects", func(t *testing.T) {
		env := wantCode(t, h.update(t, asAda, url, readProject().Tag, json.RawMessage(`{"outcome":null}`)), http.StatusBadRequest, "invalid_body")
		if !slices.ContainsFunc(env.Fields, func(f httpwire.EnvelopeField) bool { return f.Path == "outcome" && f.Code == "malformed" }) {
			t.Errorf("fields %+v, want outcome malformed", env.Fields)
		}
		if got := readProject(); got.Outcome != "ship" {
			t.Errorf("project = %+v, want the outcome kept", got)
		}
	})
	t.Run("c on projects", func(t *testing.T) {
		from := readProject()
		decode[ProjectRow](t, h.update(t, asAda, url, from.Tag, map[string]any{"name": "by A"}))
		wantCode(t, h.update(t, asBob, url, from.Tag, map[string]any{"outcome": "by B"}), http.StatusPreconditionFailed, "stale_version")
		if got := readProject(); got.Name != "by A" || got.Outcome != "ship" {
			t.Errorf("project = %+v, want A's name and the outcome unchanged", got)
		}
	})
	t.Run("d on projects", func(t *testing.T) {
		from := readProject()
		decode[ProjectRow](t, h.update(t, asAda, url, from.Tag, map[string]any{"name": "A again"}))
		wantCode(t, h.update(t, asBob, url, from.Tag, map[string]any{"name": "B again"}), http.StatusPreconditionFailed, "stale_version")
		if got := readProject(); got.Name != "A again" {
			t.Errorf("project's name = %q, want A's", got.Name)
		}
	})
}

func TestDraftRevisit(t *testing.T) {
	h := newTaskHarness(t)
	past := testNow.Add(-time.Hour).Format(time.RFC3339)
	d := h.create(t, map[string]any{"title": "idea", "state": "draft", "revisit": past})
	if d.Revisit == nil || d.Due == nil || !*d.Due {
		t.Fatalf("draft with a past revisit = %+v, want revisit set and due", d)
	}
	got := decode[TaskRow](t, h.update(t, asAda, taskURL(d.ID, "update"), d.Tag, map[string]any{"clear": []string{"revisit"}}))
	if got.Revisit != nil || got.Due == nil || *got.Due {
		t.Errorf("cleared revisit = %+v, want none and not due", got)
	}
	later := h.create(t, map[string]any{"title": "later", "state": "draft", "revisit": testNow.Add(time.Hour).Format(time.RFC3339)})
	if later.Due == nil || *later.Due {
		t.Errorf("draft with a future revisit = %+v, want not due", later)
	}
}

func TestTaskRefusalsNameTheRule(t *testing.T) {
	h := newTaskHarness(t)
	a := h.create(t, map[string]any{"title": "a"})
	b := h.create(t, map[string]any{"title": "b"})
	if rec := h.call(t, asAda, http.MethodPost, taskURL(a.ID, "take"), map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("take: %d %s", rec.Code, rec.Body)
	}
	t.Run("taken names the owner", func(t *testing.T) {
		env := wantCode(t, h.call(t, asBob, http.MethodPost, taskURL(a.ID, "take"), map[string]any{}), http.StatusConflict, "task_taken")
		if !strings.Contains(env.Message, "@ada") {
			t.Errorf("taken message %q does not name @ada", env.Message)
		}
	})
	t.Run("not owner", func(t *testing.T) {
		wantCode(t, h.call(t, asBob, http.MethodPost, taskURL(a.ID, "release"), nil), http.StatusConflict, "task_not_owner")
	})
	t.Run("cycle", func(t *testing.T) {
		h.call(t, asAda, http.MethodPost, taskURL(a.ID, "link"), map[string]any{"needs": b.ID})
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(b.ID, "link"), map[string]any{"needs": a.ID}), http.StatusConflict, "task_cycle")
	})
	t.Run("give to nobody", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(a.ID, "give"), map[string]any{"to": "zed"}), http.StatusNotFound, "not_found")
	})
	t.Run("missing task", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodGet, taskURL(99, ""), nil), http.StatusNotFound, "not_found")
	})
	t.Run("closed", func(t *testing.T) {
		h.call(t, asAda, http.MethodPost, taskURL(b.ID, "drop"), map[string]any{})
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(b.ID, "wait"), nil), http.StatusConflict, "task_closed")
	})
}

func TestTaskActionsByIdentityID(t *testing.T) {
	h := newTaskHarness(t)
	a := h.create(t, map[string]any{"title": "a"})
	got := decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(a.ID, "take"), map[string]any{"start": true}))
	if got.Owner == nil || got.Owner.ID != 2 || got.Owner.Name != "ada" || !got.Current || got.Column != rule.ColumnInProgress {
		t.Fatalf("take with start = %+v, want ada's current task in progress", got)
	}
	got = decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(a.ID, "give"), map[string]any{"to": "bob"}))
	if got.Owner == nil || got.Owner.ID != 3 || got.Current {
		t.Fatalf("give to bob = %+v, want bob's, not current", got)
	}
	h.ids.names[3] = "robert"
	read := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(a.ID, ""), nil))
	if read.Owner == nil || read.Owner.ID != 3 || read.Owner.Name != "robert" {
		t.Errorf("after a rename the owner reads %+v, want id 3 under its current name robert", read.Owner)
	}
	if got = decode[TaskRow](t, h.call(t, asUser, http.MethodPost, taskURL(a.ID, "wait"), nil)); got.Tag != read.Tag {
		t.Errorf("wait changed the task: %+v", got)
	}
	got = decode[TaskRow](t, h.call(t, asBob, http.MethodPost, taskURL(a.ID, "done"), map[string]any{}))
	if got.State != rule.Done || got.Closed == nil || got.Column != rule.ColumnClosed {
		t.Errorf("done = %+v, want done, closed, in the closed column", got)
	}
}

func TestTaskListFilters(t *testing.T) {
	h := newTaskHarness(t)
	need := h.create(t, map[string]any{"title": "need", "own": true}) // ada's, needed by waiting
	waiting := h.create(t, map[string]any{"title": "waiting"})
	free := h.create(t, map[string]any{"title": "free"})
	draft := h.create(t, map[string]any{"title": "idea", "state": "draft", "revisit": testNow.Add(-time.Minute).Format(time.RFC3339)})
	dropped := h.create(t, map[string]any{"title": "gone"})
	h.call(t, asAda, http.MethodPost, taskURL(waiting.ID, "link"), map[string]any{"needs": need.ID})
	h.call(t, asAda, http.MethodPost, taskURL(dropped.ID, "drop"), map[string]any{})
	for _, tc := range []struct {
		name, query string
		want        []wire.TaskID
	}{
		{"default open and drafts", "", []wire.TaskID{need.ID, waiting.ID, free.ID, draft.ID}},
		{"state open", "state=open", []wire.TaskID{need.ID, waiting.ID, free.ID}},
		{"state draft", "state=draft", []wire.TaskID{draft.ID}},
		{"state closed", "state=closed", []wire.TaskID{dropped.ID}},
		{"state done", "state=done", []wire.TaskID{}},
		{"ready", "ready=true", []wire.TaskID{free.ID}},
		{"waiting", "waiting=true", []wire.TaskID{waiting.ID}},
		{"queued", "queued=true", []wire.TaskID{need.ID}},
		{"ready or queued", "ready=true&queued=true", []wire.TaskID{need.ID, free.ID}},
		{"mine", "mine=true", []wire.TaskID{need.ID}},
		{"unowned open", "unowned=true&state=open", []wire.TaskID{waiting.ID, free.ID}},
		{"due", "due=true", []wire.TaskID{draft.ID}},
		{"blocking ada", "blocking=ada", []wire.TaskID{need.ID}},
		{"path", "path=/workspace/other", []wire.TaskID{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := h.call(t, asAda, http.MethodGet, "/api/tasks?"+tc.query, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			got := []wire.TaskID{}
			for _, r := range decode[httpwire.List[TaskRow]](t, rec).Items {
				got = append(got, r.ID)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("tasks?%s = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
	t.Run("unknown state", func(t *testing.T) {
		env := wantCode(t, h.call(t, asAda, http.MethodGet, "/api/tasks?state=later", nil), http.StatusBadRequest, "bad_query")
		if !hasField(env, "state", errcode.FieldEnum) {
			t.Errorf("fields %+v, want state enum", env.Fields)
		}
	})
	t.Run("blocking nobody", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodGet, "/api/tasks?blocking=zed", nil), http.StatusNotFound, "not_found")
	})
}

func TestUnregisteredTaskList(t *testing.T) {
	h := newTaskHarness(t)
	h.create(t, map[string]any{"title": "a"})
	if rec := h.call(t, "key k1|s-nobody", http.MethodGet, "/api/tasks", nil); rec.Code != http.StatusOK {
		t.Errorf("list: %d %s, want 200", rec.Code, rec.Body)
	}
	rec := h.call(t, "key k1|s-nobody", http.MethodGet, "/api/tasks?mine=true", nil)
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != "not_found" {
		t.Errorf("mine: %d %s, want 404 not_found", rec.Code, env.Code)
	}
}

func TestTaskListPages(t *testing.T) {
	h := newTaskHarness(t)
	var want []wire.TaskID
	for i := range 5 {
		want = append(want, h.create(t, map[string]any{"title": fmt.Sprint("t", i)}).ID)
	}
	var got []wire.TaskID
	target := "/api/tasks?limit=2"
	for range 5 {
		l := decode[httpwire.List[TaskRow]](t, h.call(t, asAda, http.MethodGet, target, nil))
		for _, r := range l.Items {
			got = append(got, r.ID)
		}
		if l.Total != 5 {
			t.Errorf("total %d, want 5", l.Total)
		}
		if l.NextCursor == "" {
			break
		}
		target = "/api/tasks?limit=2&cursor=" + l.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Errorf("paged %v, want %v", got, want)
	}
}

func TestOverview(t *testing.T) {
	h := newTaskHarness(t)
	need := h.create(t, map[string]any{"title": "need"})
	mine := h.create(t, map[string]any{"title": "mine", "own": true})
	free := h.create(t, map[string]any{"title": "free"})
	due := h.create(t, map[string]any{"title": "idea", "state": "draft", "revisit": testNow.Add(-time.Minute).Format(time.RFC3339)})
	finished := h.create(t, map[string]any{"title": "finished", "own": true})
	h.call(t, asAda, http.MethodPost, taskURL(finished.ID, "done"), map[string]any{})
	for _, n := range []wire.TaskID{need.ID, finished.ID} {
		h.call(t, asAda, http.MethodPost, taskURL(mine.ID, "link"), map[string]any{"needs": n})
	}
	rec := h.call(t, asAda, http.MethodGet, "/api/overview?path=/workspace/grelot", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	o := decode[OverviewAnswer](t, rec)
	idsOf := func(rows []TaskRow) []wire.TaskID {
		out := []wire.TaskID{}
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	for _, g := range []struct {
		name string
		got  []TaskRow
		want []wire.TaskID
	}{
		{"mine", o.Mine, []wire.TaskID{mine.ID}},
		{"ready", o.Ready, []wire.TaskID{need.ID, free.ID}},
		{"blockers", o.Blockers, []wire.TaskID{need.ID}},
		{"due", o.Due, []wire.TaskID{due.ID}},
	} {
		if ids := idsOf(g.got); !slices.Equal(ids, g.want) {
			t.Errorf("%s = %v, want %v", g.name, ids, g.want)
		}
	}
	wantCode(t, h.call(t, asAda, http.MethodGet, "/api/overview", nil), http.StatusBadRequest, "bad_query")
}

func TestTakeNextWaitsForReplay(t *testing.T) {
	h := newTaskHarness(t)
	free := h.create(t, map[string]any{"title": "free"})
	p, session, _ := strings.Cut(asAda, "|")
	rec := h.serve(req(t, http.MethodPost, "/api/tasks/take-next", p, session, map[string]any{"path": "/workspace/grelot"}))
	wantCode(t, rec, http.StatusServiceUnavailable, "replay_pending")
	if after := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(free.ID, ""), nil)); after.Owner != nil {
		t.Errorf("take-next claimed %+v, want nothing claimed", after)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/tasks/take-next", p, session, map[string]any{}))
	wantCode(t, rec, http.StatusBadRequest, "invalid_body")
}

func TestProjects(t *testing.T) {
	h := newTaskHarness(t)
	rec := h.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "v2", "paths": []string{"/workspace/grelot"}, "outcome": "ship"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	p := decode[ProjectRow](t, rec)
	if p.Tag == "" || p.Remaining != 0 {
		t.Fatalf("created %+v, want a tag and no tasks", p)
	}
	h.create(t, map[string]any{"title": "ready", "project": p.ID})
	h.create(t, map[string]any{"title": "queued", "project": p.ID, "own": true})
	for _, rv := range []time.Time{testNow.Add(-time.Minute), testNow.Add(time.Hour), {}} {
		body := map[string]any{"title": "d", "state": "draft", "project": p.ID}
		if !rv.IsZero() {
			body["revisit"] = rv.Format(time.RFC3339)
		}
		h.create(t, body)
	}
	list := decode[httpwire.List[ProjectRow]](t, h.call(t, asUser, http.MethodGet, "/api/projects", nil))
	if len(list.Items) != 1 {
		t.Fatalf("list %+v, want one project", list.Items)
	}
	if got := list.Items[0]; got.Remaining != 2 || got.Ready != 1 || got.Drafts != 3 || got.Due != 1 || got.Tag != p.Tag {
		t.Errorf("project %+v, want its tag and remaining 2, ready 1, drafts 3, due 1", got)
	}
	url := fmt.Sprintf("/api/projects/%d/update", p.ID)
	got := decode[ProjectRow](t, h.update(t, asAda, url, p.Tag, map[string]any{"name": "v2.0"}))
	if got.Name != "v2.0" || got.Tag == p.Tag || got.Remaining != 2 {
		t.Errorf("updated %+v, want the new name, a new tag and the counts", got)
	}
	wantCode(t, h.update(t, asAda, url, p.Tag, map[string]any{"name": "x"}), http.StatusPreconditionFailed, "stale_version")
	wantCode(t, h.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "x", "paths": []string{}}), http.StatusBadRequest, "invalid_body")
}

func TestOverviewReadsEveryPage(t *testing.T) {
	h := newTaskHarness(t)
	need := h.create(t, map[string]any{"title": "need"})
	var last store.Task
	for range overviewLimit + 1 {
		var err error
		if last, err = h.tasks.CreateTask(t.Context(), &store.TaskCreate{Path: "/workspace/grelot", Title: "mine", State: rule.Open, By: 2, Own: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.tasks.Link(t.Context(), last.ID, need.ID); err != nil {
		t.Fatal(err)
	}
	o := decode[OverviewAnswer](t, h.call(t, asAda, http.MethodGet, "/api/overview?path=/workspace/grelot", nil))
	if len(o.Mine) != overviewLimit+1 || len(o.Blockers) != 1 || o.Blockers[0].ID != need.ID {
		t.Errorf("mine %d, blockers %d, want %d mine and need %d blocking", len(o.Mine), len(o.Blockers), overviewLimit+1, need.ID)
	}
}

func TestCloseKeepsTheNote(t *testing.T) {
	h := newTaskHarness(t)
	for _, verb := range []string{"done", "drop"} {
		t.Run(verb, func(t *testing.T) {
			a := h.create(t, map[string]any{"title": "a"})
			got := decode[TaskRow](t, h.call(t, asAda, http.MethodPost, taskURL(a.ID, verb), map[string]any{"note": "merged in #12"}))
			read := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(a.ID, ""), nil))
			if got.Note != "merged in #12" || read.Note != got.Note || got.Closed == nil {
				t.Errorf("%s answered note %q, read %q, want the note kept on the closed task", verb, got.Note, read.Note)
			}
			b := h.create(t, map[string]any{"title": "b"})
			rec := h.call(t, asAda, http.MethodPost, taskURL(b.ID, verb), map[string]any{})
			if bare := decode[TaskRow](t, rec); bare.Closed == nil || bare.Note != "" {
				t.Errorf("a bare %s = %d %s, want closed with no note", verb, rec.Code, rec.Body)
			}
		})
	}
}

// An unowned task's row names the owner it lost with its presence, and
// when and why; a take clears them.
func TestTaskRowNamesTheLastOwner(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "retry", "own": true})
	if rec := h.call(t, asAda, http.MethodPost, taskURL(task.ID, "release"), nil); rec.Code != http.StatusOK {
		t.Fatalf("release: %d %s", rec.Code, rec.Body)
	}
	h.ids.dormant = map[wire.IdentityID]time.Time{2: testNow}
	got := decode[TaskRow](t, h.call(t, asBob, http.MethodGet, taskURL(task.ID, ""), nil))
	want := PreviousHolder{ID: 2, Name: "ada", Registered: true, Presence: PresenceDormant, DormantSince: &testNow}
	if got.Owner != nil || got.LastOwner == nil || got.LastOwner.Presence != want.Presence || !got.LastOwner.DormantSince.Equal(testNow) ||
		got.LastOwner.Name != "ada" || got.UnownedSince == nil || got.UnownedReason == nil || *got.UnownedReason != store.FreedReleased {
		t.Errorf("row %+v, want ada dormant as its last owner, released", got)
	}
	taken := decode[TaskRow](t, h.call(t, asBob, http.MethodPost, taskURL(task.ID, "take"), map[string]any{}))
	if taken.LastOwner != nil || taken.UnownedSince != nil || taken.UnownedReason != nil {
		t.Errorf("after a take %+v, want no last owner", taken)
	}
}

// blockingList reads target as who and answers its rows, failing on any
// answer but 200.
func (h *taskHarness) blockingList(t *testing.T, who, target string) httpwire.List[TaskRow] {
	t.Helper()
	rec := h.call(t, who, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body)
	}
	return decode[httpwire.List[TaskRow]](t, rec)
}

// counts answers a blocking row's holds_back and unblocks_count, -1 for one
// left out.
func counts(r *TaskRow) (holdsBack, unblocks int64) {
	holdsBack, unblocks = -1, -1
	if r.HoldsBack != nil {
		holdsBack = int64(*r.HoldsBack)
	}
	if r.UnblocksCount != nil {
		unblocks = int64(*r.UnblocksCount)
	}
	return holdsBack, unblocks
}

// Design 10 "An owner's own blocking list", through the API: ada is A
// and bob is B.
func TestAnOwnersOwnBlockingList(t *testing.T) {
	h := newTaskHarness(t)
	link := func(task, needs TaskRow) {
		t.Helper()
		if rec := h.call(t, asAda, http.MethodPost, taskURL(task.ID, "link"), map[string]any{"needs": needs.ID}); rec.Code != http.StatusOK {
			t.Fatalf("link %d to %d: %d %s", task.ID, needs.ID, rec.Code, rec.Body)
		}
	}
	t1 := h.create(t, map[string]any{"title": "T1", "own": true})
	t2 := h.create(t, map[string]any{"title": "T2", "own": true})
	h.create(t, map[string]any{"title": "T3", "own": true})
	t4 := h.create(t, map[string]any{"title": "T4"})
	rec := h.call(t, asBob, http.MethodPost, "/api/tasks", map[string]any{"title": "T5", "path": "/workspace/ui", "own": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("T5: %d %s", rec.Code, rec.Body)
	}
	t5 := decode[TaskRow](t, rec)
	t6 := h.create(t, map[string]any{"title": "T6", "state": "draft"})
	t7 := h.create(t, map[string]any{"title": "T7"})
	t8 := h.create(t, map[string]any{"title": "T8"})
	link(t4, t1)
	link(t5, t1)
	link(t6, t5)
	link(t7, t2)
	link(t7, t8)

	l := h.blockingList(t, asAda, "/api/tasks?blocking=@me")
	if len(l.Items) != 2 || l.Items[0].ID != t1.ID || l.Items[1].ID != t2.ID {
		t.Fatalf("blocking=@me = %+v, want T1 then T2", l.Items)
	}
	t.Run("T1", func(t *testing.T) {
		r := &l.Items[0]
		if hb, ub := counts(r); hb != 3 || ub != 2 {
			t.Errorf("T1 holds back %d, unblocks %d; want 3 and 2", hb, ub)
		}
		d := r.Dependants
		if len(d) != 2 || d[0].ID != t4.ID || d[0].Owner != nil || !d[0].Unblocks || d[0].Column != rule.ColumnWaiting {
			t.Errorf("T1's first dependant %+v, want T4 unowned, waiting, unblocked by T1", d)
		}
		if len(d) == 2 && (d[1].ID != t5.ID || d[1].Owner == nil || d[1].Owner.Name != "bob" || !d[1].Unblocks) {
			t.Errorf("T1's second dependant %+v, want T5 owned by bob, unblocked by T1", d[1])
		}
	})
	t.Run("T2", func(t *testing.T) {
		r := &l.Items[1]
		if hb, ub := counts(r); hb != 1 || ub != 0 {
			t.Errorf("T2 holds back %d, unblocks %d; want 1 and 0", hb, ub)
		}
		if d := r.Dependants; len(d) != 1 || d[0].ID != t7.ID || d[0].Unblocks {
			t.Errorf("T2's dependants %+v, want T7 without unblocks", d)
		}
	})
	t.Run("an unowned dependant is null", func(t *testing.T) {
		rec := h.call(t, asAda, http.MethodGet, "/api/tasks?blocking=@me", nil)
		if !strings.Contains(rec.Body.String(), `"owner":null`) {
			t.Errorf("blocking list %s carries no null dependant owner", rec.Body)
		}
	})
	t.Run("pages", func(t *testing.T) {
		first := h.blockingList(t, asAda, "/api/tasks?blocking=@me&limit=1")
		if len(first.Items) != 1 || first.Items[0].ID != t1.ID || first.NextCursor == "" || first.Total != 2 {
			t.Fatalf("page 1 = %+v, want T1 of 2 with a next cursor", first)
		}
		second := h.blockingList(t, asAda, "/api/tasks?blocking=@me&limit=1&cursor="+first.NextCursor)
		if len(second.Items) != 1 || second.Items[0].ID != t2.ID || second.NextCursor != "" || second.PrevCursor == "" {
			t.Errorf("page 2 = %+v, want T2 with a previous cursor and no next", second)
		}
	})
	t.Run("a plain list carries no blocking fields", func(t *testing.T) {
		rec := h.call(t, asAda, http.MethodGet, "/api/tasks?mine=true", nil)
		for _, field := range []string{"dependants", "holds_back", "unblocks_count"} {
			if strings.Contains(rec.Body.String(), field) {
				t.Errorf("mine=true answers %s", field)
			}
		}
	})

	if rec := h.call(t, asAda, http.MethodPost, taskURL(t1.ID, "done"), map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("done T1: %d %s", rec.Code, rec.Body)
	}
	ready := h.blockingList(t, asAda, "/api/tasks?ready=true")
	if !slices.ContainsFunc(ready.Items, func(r TaskRow) bool { return r.ID == t4.ID }) {
		t.Errorf("ready = %+v, want T4 ready once T1 is done", ready.Items)
	}
	if got := decode[TaskRow](t, h.call(t, asBob, http.MethodGet, taskURL(t5.ID, ""), nil)); got.Column != rule.ColumnQueued {
		t.Errorf("T5 is %s once T1 is done, want queued", got.Column)
	}
	if after := h.blockingList(t, asAda, "/api/tasks?blocking=@me"); len(after.Items) != 1 || after.Items[0].ID != t2.ID {
		t.Errorf("blocking=@me after T1 is done = %+v, want T2 alone", after.Items)
	}
}

// Design 10 "The @user blocking view": the person's session reads its
// own view as @me.
func TestTheUserBlockingView(t *testing.T) {
	h := newTaskHarness(t)
	add := func(title string, own bool) TaskRow {
		t.Helper()
		rec := h.call(t, asUser, http.MethodPost, "/api/tasks", map[string]any{"title": title, "path": "/workspace/grelot", "own": own})
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", title, rec.Code, rec.Body)
		}
		return decode[TaskRow](t, rec)
	}
	t90, t31, t32, t33 := add("T90", true), add("T31", false), add("T32", false), add("T33", false)
	for _, l := range [][2]TaskRow{{t31, t90}, {t32, t90}, {t32, t33}} {
		if rec := h.call(t, asUser, http.MethodPost, taskURL(l[0].ID, "link"), map[string]any{"needs": l[1].ID}); rec.Code != http.StatusOK {
			t.Fatalf("link: %d %s", rec.Code, rec.Body)
		}
	}
	for _, read := range []struct{ name, who, target string }{
		{"the session's @me", asUser, "/api/tasks?blocking=@me"},
		{"an agent's blocking=user", asAda, "/api/tasks?blocking=user"},
		{"an agent's blocking=@user", asAda, "/api/tasks?blocking=@user"},
	} {
		t.Run(strings.ReplaceAll(read.name, "=", " "), func(t *testing.T) {
			l := h.blockingList(t, read.who, read.target)
			if len(l.Items) != 1 || l.Items[0].ID != t90.ID {
				t.Fatalf("view = %+v, want T90 once", l.Items)
			}
			d := l.Items[0].Dependants
			if len(d) != 2 || d[0].ID != t31.ID || !d[0].Unblocks || d[1].ID != t32.ID || d[1].Unblocks {
				t.Errorf("T90's dependants = %+v, want T31 (unblocks) and T32", d)
			}
		})
	}
	if rec := h.call(t, asUser, http.MethodPost, taskURL(t90.ID, "done"), map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("done T90: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		task TaskRow
		want rule.Column
	}{{t31, rule.ColumnAvailable}, {t32, rule.ColumnWaiting}} {
		if got := decode[TaskRow](t, h.call(t, asUser, http.MethodGet, taskURL(c.task.ID, ""), nil)); got.Column != c.want {
			t.Errorf("%s is %s once T90 is done, want %s", got.Title, got.Column, c.want)
		}
	}
	if l := h.blockingList(t, asUser, "/api/tasks?blocking=@me"); len(l.Items) != 0 {
		t.Errorf("the view once T90 is done = %+v, want empty", l.Items)
	}
	t.Run("no identity", func(t *testing.T) {
		wantCode(t, h.call(t, "key k1|s-nobody", http.MethodGet, "/api/tasks?blocking=@me", nil), http.StatusNotFound, "not_found")
	})
}

// history.list?about=task:<n> answers the task's row as tasks.get answers
// it and its opening post's row in opened; a task gone from work answers
// no root.
func TestHistoryAboutATask(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "retry loops forever on 503"})
	opened := store.Message{
		ID: 40, Thread: 7, At: testNow, Wake: rule.WakeAll, Actor: 2, Status: rule.StatusOpened,
		About: store.About{Kind: rule.AboutNone}, Target: store.Target{Kind: rule.ThreadPath, Path: "/workspace/grelot"},
		Opens: []store.Opened{{ID: task.ID, Title: "retry loops forever on 503", Ready: true}},
	}
	h.msg.root = &store.HistoryRoot{Task: task.ID, Opened: &opened}
	h.msg.polls = []store.PollLink{{Ref: wire.MessageRef{Kind: wire.MessagePoll, ID: 41}, Question: "ship it?", ClosesAt: testNow.Add(time.Hour)}}
	got := decode[HistoryPage](t, h.call(t, asAda, http.MethodGet, fmt.Sprintf("/api/history?about=task:%d", task.ID), nil))
	want := decode[TaskAnswer](t, h.call(t, asAda, http.MethodGet, taskURL(task.ID, ""), nil))
	switch r := got.Root; {
	case r == nil || r.Kind != rule.AboutTask || r.Task == nil || r.Message != nil:
		t.Fatalf("root %+v, want kind task with the task's row", r)
	case r.Task.ID != want.ID || r.Task.Title != want.Title || r.Task.Tag != want.Tag:
		t.Errorf("root task %+v, want tasks.get's %+v", *r.Task, want)
	case !slices.Equal(r.Task.Polls, want.Polls) || len(r.Task.Polls) != 1 || r.Task.Polls[0].Ref.ID != 41:
		t.Errorf("root task polls %+v, want tasks.get's %+v", r.Task.Polls, want.Polls)
	case r.Opened == nil || r.Opened.Ref != (wire.MessageRef{Kind: wire.MessagePost, ID: 40}) || r.Opened.Status == nil || *r.Opened.Status != rule.StatusOpened:
		t.Errorf("opened %+v, want post:40's opened row", r.Opened)
	}
	h.msg.root = &store.HistoryRoot{Task: 999}
	if got := decode[HistoryPage](t, h.call(t, asAda, http.MethodGet, "/api/history?about=task:999", nil)); got.Root != nil {
		t.Errorf("root %+v for a task gone from work, want none", got.Root)
	}
}

// tasks.get answers every live poll linked to the task as the message
// store lists them, 25 of them with no cap and no total.
func TestTaskPolls(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "retry loops forever on 503"})
	closes := testNow.Add(time.Hour)
	for i := range 25 {
		h.msg.polls = append(h.msg.polls, store.PollLink{Ref: wire.MessageRef{Kind: wire.MessagePoll, ID: wire.MessageID(100 - i)}, Question: fmt.Sprintf("q%d", i), ClosesAt: closes, Closed: i == 24})
	}
	rec := h.call(t, asAda, http.MethodGet, taskURL(task.ID, ""), nil)
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("answer %d %s: %v", rec.Code, rec.Body, err)
	}
	var polls []PollLinkRow
	if err := json.Unmarshal(got["polls"], &polls); err != nil || len(polls) != 25 {
		t.Fatalf("polls %s: %v, want 25", got["polls"], err)
	}
	if polls[0].Ref != (wire.MessageRef{Kind: wire.MessagePoll, ID: 100}) || polls[0].Question != "q0" || polls[0].State != PollOpen || !polls[0].ClosesAt.Equal(closes) {
		t.Errorf("first poll %+v, want poll:100 q0, open, closing %v", polls[0], closes)
	}
	if polls[24].State != PollClosed {
		t.Errorf("last poll %+v, want closed", polls[24])
	}
	if got["total"] != nil || got["polls_total"] != nil {
		t.Errorf("answer %s carries a total", rec.Body)
	}
	if l := h.call(t, asAda, http.MethodGet, "/api/tasks", nil); l.Code != http.StatusOK || !strings.Contains(l.Body.String(), task.Title) || strings.Contains(l.Body.String(), `"polls"`) {
		t.Errorf("tasks.list answer %d %s, want the task's row with no polls", l.Code, l.Body)
	}
}

// A task's secret-shaped title or body is warned, never refused: the
// write's answer names the rule and the field to its caller, every read
// carries a generic flag with the field and no rule, and an update that
// clears or replaces the field drops it.
func TestTaskSecretWarning(t *testing.T) {
	h := newTaskHarness(t)
	rec := h.call(t, asAda, http.MethodPost, "/api/tasks", map[string]any{"path": "/workspace/grelot", "title": "rotate", "body": secretBody})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create answered %d %s, want 201", rec.Code, rec.Body)
	}
	created := decode[TaskRow](t, rec)
	if w := created.SecretWarning; w == nil || w.Rule == nil || *w.Rule != "github-pat" || w.Generic != nil || w.Field != secretFieldBody {
		t.Errorf("create answered secret_warning %s, want {rule: github-pat, field: body}", rec.Body)
	}
	read := h.call(t, asBob, http.MethodGet, taskURL(created.ID, ""), nil)
	if b := read.Body.String(); !strings.Contains(b, `"secret_warning":{"generic":true,"field":"body"}`) || strings.Contains(b, "github-pat") {
		t.Errorf("another caller's read %s, want {generic: true, field: body} and no rule", b)
	}
	list := h.call(t, asBob, http.MethodGet, "/api/tasks", nil)
	if b := list.Body.String(); !strings.Contains(b, `"secret_warning":{"generic":true,"field":"body"}`) || strings.Contains(b, "github-pat") {
		t.Errorf("the list %s, want the generic flag and no rule", b)
	}
	t.Run("an update leaving the field keeps the generic flag", func(t *testing.T) {
		got := decode[TaskRow](t, h.update(t, asBob, taskURL(created.ID, "update"), created.Tag, map[string]any{"refs": []string{"PR 7"}}))
		if w := got.SecretWarning; w == nil || w.Rule != nil || w.Generic == nil || !*w.Generic || w.Field != secretFieldBody {
			t.Errorf("update answered %+v, want the generic flag on body", got.SecretWarning)
		}
		created = got
	})
	t.Run("a secret-shaped title wins over the body", func(t *testing.T) {
		rec := h.update(t, asBob, taskURL(created.ID, "update"), created.Tag, map[string]any{"title": secretBody[:len(secretBody)-1] + "6"})
		got := decode[TaskRow](t, rec)
		if w := got.SecretWarning; w == nil || w.Rule == nil || *w.Rule != "github-pat" || w.Field != SecretFieldTitle {
			t.Errorf("update answered %s, want {rule: github-pat, field: title}", rec.Body)
		}
		got = decode[TaskRow](t, h.update(t, asBob, taskURL(created.ID, "update"), got.Tag, map[string]any{"title": "rotate"}))
		if w := got.SecretWarning; w == nil || w.Rule != nil || w.Field != secretFieldBody {
			t.Errorf("a clean title answered %+v, want the body's generic flag left", got.SecretWarning)
		}
		created = got
	})
	t.Run("a write whose title and body both match names the title", func(t *testing.T) {
		rec := h.call(t, asAda, http.MethodPost, "/api/tasks", map[string]any{"path": "/workspace/grelot", "title": secretBody, "body": secretBody})
		if w := decode[TaskRow](t, rec).SecretWarning; w == nil || w.Rule == nil || w.Field != SecretFieldTitle {
			t.Errorf("create answered %s, want {rule, field: title}", rec.Body)
		}
	})
	t.Run("clearing the body drops the flag", func(t *testing.T) {
		rec := h.update(t, asBob, taskURL(created.ID, "update"), created.Tag, map[string]any{"clear": []string{"body"}})
		if strings.Contains(rec.Body.String(), "secret_warning") {
			t.Errorf("clear answered %s, want no secret_warning", rec.Body)
		}
		if b := h.call(t, asAda, http.MethodGet, taskURL(created.ID, ""), nil).Body.String(); strings.Contains(b, "secret_warning") {
			t.Errorf("read after the clear %s, want no secret_warning", b)
		}
	})
	t.Run("a clean task carries none", func(t *testing.T) {
		rec := h.call(t, asAda, http.MethodPost, "/api/tasks", map[string]any{"path": "/workspace/grelot", "title": "clean", "body": "words"})
		if strings.Contains(rec.Body.String(), "secret_warning") || strings.Contains(rec.Body.String(), `"opened"`) {
			t.Errorf("a clean create answered %s, want no secret_warning and, on the fixture, no opened", rec.Body)
		}
	})
}

// An open task's row carries the ref of the opening post its write
// returned; a draft's and the fixture's carry none.
func TestTaskRowCarriesOpened(t *testing.T) {
	ref := wire.MessageRef{Kind: wire.MessagePost, ID: 10551}
	got := taskRowOf(nil, &store.Task{ID: 31, State: rule.Open, Opened: &ref}, testNow)
	if got.Opened == nil || *got.Opened != ref {
		t.Errorf("row opened = %v, want %v", got.Opened, ref)
	}
	if got := taskRowOf(nil, &store.Task{ID: 32, State: rule.Draft}, testNow); got.Opened != nil {
		t.Errorf("a draft's row opened = %v, want none", got.Opened)
	}
}
