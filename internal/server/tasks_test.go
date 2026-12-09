//go:build fixture

package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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

// patch serves a PATCH carrying If-Match: tag.
func (h *taskHarness) patch(t testing.TB, who, target string, tag httpwire.Tag, body any) *httptest.ResponseRecorder {
	t.Helper()
	p, session, _ := strings.Cut(who, "|")
	r := req(t, http.MethodPatch, target, p, session, body)
	r.Header.Set("If-Match", `"`+tag.String()+`"`)
	return h.serve(r)
}

// create posts body to /v1/tasks as ada and answers the created row.
func (h *taskHarness) create(t testing.TB, body map[string]any) TaskRow {
	t.Helper()
	if body["path"] == nil {
		body["path"] = "/workspace/grelot"
	}
	rec := h.call(t, asAda, http.MethodPost, "/v1/tasks", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %v: %d %s", body, rec.Code, rec.Body)
	}
	return decode[TaskRow](t, rec)
}

func taskURL(id wire.TaskID, verb string) string {
	if verb == "" {
		return fmt.Sprintf("/v1/tasks/%d", id)
	}
	return fmt.Sprintf("/v1/tasks/%d/%s", id, verb)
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
	if got.State != rule.Open || got.Column != rule.ColumnAvailable || got.Owner != nil || got.Tag == (httpwire.Tag{}) {
		t.Errorf("created %+v, want an unowned available open task with a tag", got)
	}
	read := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(got.ID, ""), nil))
	if read.Tag != got.Tag {
		t.Errorf("GET tag %v, create answered %v", read.Tag, got.Tag)
	}
	list := decode[httpwire.List[TaskRow]](t, h.call(t, asAda, http.MethodGet, "/v1/tasks", nil))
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
		{name: "owned draft", body: map[string]any{"title": "d", "state": "draft", "own": true}, code: "draft"},
		{name: "revisit on open", body: map[string]any{"title": "o", "revisit": testNow.Format(time.RFC3339)}, code: "bad_body", field: "revisit"},
		{name: "done at create", body: map[string]any{"title": "o", "state": "done"}, code: "bad_body", field: "state"},
		{name: "unknown project", body: map[string]any{"title": "o", "project": 9}, code: "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTaskHarness(t)
			tc.body["path"] = "/workspace/grelot"
			rec := h.call(t, asAda, http.MethodPost, "/v1/tasks", tc.body)
			env := envelope(t, rec)
			if string(env.Code) != tc.code || (tc.field != "" && !slices.ContainsFunc(env.Fields, func(f httpwire.FieldError) bool { return f.Path == tc.field })) {
				t.Errorf("answer %d %s %+v, want %s on %q", rec.Code, env.Code, env.Fields, tc.code, tc.field)
			}
			list := decode[httpwire.List[TaskRow]](t, h.call(t, asAda, http.MethodGet, "/v1/tasks", nil))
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
		{"start", "start", nil},
		{"done", "done", map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, tc.verb), tc.body), http.StatusConflict, "draft")
			if !strings.Contains(env.Message, "open") {
				t.Errorf("message %q does not name the promotion action", env.Message)
			}
		})
	}
	t.Run("patch owner", func(t *testing.T) {
		wantCode(t, h.patch(t, asAda, taskURL(d.ID, ""), d.Tag, map[string]any{"owner": "ada"}), http.StatusConflict, "draft")
	})
	after := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(d.ID, ""), nil))
	if after.Owner != nil || after.Tag != d.Tag || after.State != rule.Draft {
		t.Errorf("after the refused writes the draft is %+v, want it unchanged", after)
	}
}

func TestPromotionKeepsTheRecord(t *testing.T) {
	h := newTaskHarness(t)
	proj := decode[ProjectRow](t, h.call(t, asAda, http.MethodPost, "/v1/projects", map[string]any{"name": "p", "paths": []string{"/workspace/grelot"}}))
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
	env := wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(d.ID, "open"), map[string]any{"own": true}), http.StatusConflict, "already_open")
	if !strings.Contains(env.Message, "take") {
		t.Errorf("already_open message %q does not name take", env.Message)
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

func TestPatchTakesIfMatch(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "t"})
	t.Run("missing", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodPatch, taskURL(task.ID, ""), map[string]any{"title": "x"}), http.StatusPreconditionRequired, "if_match_required")
	})
	t.Run("other open", func(t *testing.T) {
		other := task.Tag
		other.Open[0] ^= 0xff
		wantCode(t, h.patch(t, asAda, taskURL(task.ID, ""), other, map[string]any{"title": "x"}), http.StatusPreconditionFailed, "stale_version")
	})
	rec := h.patch(t, asAda, taskURL(task.ID, ""), task.Tag, map[string]any{"title": "renamed"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body)
	}
	got := decode[TaskRow](t, rec)
	if got.Title != "renamed" || got.Tag == task.Tag {
		t.Errorf("patched %+v, want the new title under a new tag", got)
	}
	t.Run("stale", func(t *testing.T) {
		wantCode(t, h.patch(t, asAda, taskURL(task.ID, ""), task.Tag, map[string]any{"title": "x"}), http.StatusPreconditionFailed, "stale_version")
	})
	t.Run("revisit on an open task", func(t *testing.T) {
		env := wantCode(t, h.patch(t, asAda, taskURL(task.ID, ""), got.Tag, map[string]any{"revisit": testNow.Format(time.RFC3339)}), http.StatusBadRequest, "bad_body")
		if !hasField(env, "revisit", wire.FieldEnum) {
			t.Errorf("fields %+v, want revisit", env.Fields)
		}
	})
	t.Run("state along the table", func(t *testing.T) {
		wantCode(t, h.patch(t, asAda, taskURL(task.ID, ""), got.Tag, map[string]any{"state": "draft"}), http.StatusConflict, "transition")
	})
}

func TestDraftRevisit(t *testing.T) {
	h := newTaskHarness(t)
	past := testNow.Add(-time.Hour).Format(time.RFC3339)
	d := h.create(t, map[string]any{"title": "idea", "state": "draft", "revisit": past})
	if d.Revisit == nil || d.Due == nil || !*d.Due {
		t.Fatalf("draft with a past revisit = %+v, want revisit set and due", d)
	}
	got := decode[TaskRow](t, h.patch(t, asAda, taskURL(d.ID, ""), d.Tag, map[string]any{"clear_revisit": true}))
	if got.Revisit != nil || got.Due == nil || *got.Due {
		t.Errorf("cleared revisit = %+v, want none and not due", got)
	}
	wantCode(t, h.patch(t, asAda, taskURL(d.ID, ""), got.Tag, map[string]any{"clear_revisit": true, "revisit": past}), http.StatusBadRequest, "bad_body")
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
		env := wantCode(t, h.call(t, asBob, http.MethodPost, taskURL(a.ID, "take"), map[string]any{}), http.StatusConflict, "taken")
		if !strings.Contains(env.Message, "@ada") {
			t.Errorf("taken message %q does not name @ada", env.Message)
		}
	})
	t.Run("not owner", func(t *testing.T) {
		wantCode(t, h.call(t, asBob, http.MethodPost, taskURL(a.ID, "release"), nil), http.StatusConflict, "not_owner")
	})
	t.Run("cycle", func(t *testing.T) {
		h.call(t, asAda, http.MethodPost, taskURL(a.ID, "link"), map[string]any{"needs": b.ID})
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(b.ID, "link"), map[string]any{"needs": a.ID}), http.StatusConflict, "cycle")
	})
	t.Run("give to nobody", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(a.ID, "give"), map[string]any{"to": "zed"}), http.StatusNotFound, "not_found")
	})
	t.Run("missing task", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodGet, taskURL(99, ""), nil), http.StatusNotFound, "not_found")
	})
	t.Run("closed", func(t *testing.T) {
		h.call(t, asAda, http.MethodPost, taskURL(b.ID, "drop"), map[string]any{})
		wantCode(t, h.call(t, asAda, http.MethodPost, taskURL(b.ID, "wait"), nil), http.StatusConflict, "closed")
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
			rec := h.call(t, asAda, http.MethodGet, "/v1/tasks?"+tc.query, nil)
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
		env := wantCode(t, h.call(t, asAda, http.MethodGet, "/v1/tasks?state=later", nil), http.StatusBadRequest, "bad_query")
		if !hasField(env, "state", wire.FieldEnum) {
			t.Errorf("fields %+v, want state enum", env.Fields)
		}
	})
	t.Run("blocking nobody", func(t *testing.T) {
		wantCode(t, h.call(t, asAda, http.MethodGet, "/v1/tasks?blocking=zed", nil), http.StatusNotFound, "not_found")
	})
}

func TestUnregisteredTaskList(t *testing.T) {
	h := newTaskHarness(t)
	h.create(t, map[string]any{"title": "a"})
	if rec := h.call(t, "key k1|s-nobody", http.MethodGet, "/v1/tasks", nil); rec.Code != http.StatusOK {
		t.Errorf("list: %d %s, want 200", rec.Code, rec.Body)
	}
	rec := h.call(t, "key k1|s-nobody", http.MethodGet, "/v1/tasks?mine=true", nil)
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
	target := "/v1/tasks?limit=2"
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
		target = "/v1/tasks?limit=2&cursor=" + l.NextCursor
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
	rec := h.call(t, asAda, http.MethodGet, "/v1/tasks/overview?path=/workspace/grelot", nil)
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
	wantCode(t, h.call(t, asAda, http.MethodGet, "/v1/tasks/overview", nil), http.StatusBadRequest, "bad_query")
}

func TestTakeNextWaitsForReplay(t *testing.T) {
	h := newTaskHarness(t)
	free := h.create(t, map[string]any{"title": "free"})
	p, session, _ := strings.Cut(asAda, "|")
	rec := h.serve(keyed(req(t, http.MethodPost, "/v1/tasks/take-next", p, session, map[string]any{"path": "/workspace/grelot"}), "n1"))
	wantCode(t, rec, http.StatusServiceUnavailable, "replay_pending")
	if after := decode[TaskRow](t, h.call(t, asAda, http.MethodGet, taskURL(free.ID, ""), nil)); after.Owner != nil {
		t.Errorf("take-next claimed %+v, want nothing claimed", after)
	}
	rec = h.serve(keyed(req(t, http.MethodPost, "/v1/tasks/take-next", p, session, map[string]any{}), "n2"))
	wantCode(t, rec, http.StatusBadRequest, "bad_body")
}

func TestProjects(t *testing.T) {
	h := newTaskHarness(t)
	rec := h.call(t, asAda, http.MethodPost, "/v1/projects", map[string]any{"name": "v2", "paths": []string{"/workspace/grelot"}, "outcome": "ship"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	p := decode[ProjectRow](t, rec)
	if p.Tag == (httpwire.Tag{}) || p.Remaining != 0 {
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
	list := decode[httpwire.List[ProjectRow]](t, h.call(t, asUser, http.MethodGet, "/v1/projects", nil))
	if len(list.Items) != 1 {
		t.Fatalf("list %+v, want one project", list.Items)
	}
	if got := list.Items[0]; got.Remaining != 2 || got.Ready != 1 || got.Drafts != 3 || got.Due != 1 || got.Tag != p.Tag {
		t.Errorf("project %+v, want its tag and remaining 2, ready 1, drafts 3, due 1", got)
	}
	url := fmt.Sprintf("/v1/projects/%d", p.ID)
	got := decode[ProjectRow](t, h.patch(t, asAda, url, p.Tag, map[string]any{"name": "v2.0"}))
	if got.Name != "v2.0" || got.Tag == p.Tag || got.Remaining != 2 {
		t.Errorf("patched %+v, want the new name, a new tag and the counts", got)
	}
	wantCode(t, h.patch(t, asAda, url, p.Tag, map[string]any{"name": "x"}), http.StatusPreconditionFailed, "stale_version")
	wantCode(t, h.call(t, asAda, http.MethodPost, "/v1/projects", map[string]any{"name": "x", "paths": []string{}}), http.StatusBadRequest, "bad_body")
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
	o := decode[OverviewAnswer](t, h.call(t, asAda, http.MethodGet, "/v1/tasks/overview?path=/workspace/grelot", nil))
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
