//go:build fixture

package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/grelot/v2/docs"
)

// principal answers a matrix credential's Apply for the principal header p.
func principal(p string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		r = r.Clone(r.Context())
		if p != "" {
			r.Header.Set("Principal", p)
		}
		return r
	}
}

// matrixCredentials are the principals every row is served as: no
// credential, a recent and a stale session, an agent key, a key holding
// every scope, and a revoked key.
var matrixCredentials = []httpwiretest.Credential{
	{Name: "none", Kind: httpwiretest.None, Apply: principal("")},
	{Name: "session", Kind: httpwiretest.SessionRecent, Scopes: []string{scopeAgent}, Apply: principal("session s1")},
	{Name: "stale session", Kind: httpwiretest.Session, Scopes: []string{scopeAgent}, Apply: principal("session s1 stale")},
	{Name: "agent key", Kind: httpwiretest.Key, Scopes: []string{scopeAgent}, Apply: principal("key k1")},
	{Name: "all-scopes key", Kind: httpwiretest.Key, Scopes: []string{scopeAgent, scopeOther}, Apply: principal("key k1 all")},
	{Name: "revoked key", Kind: httpwiretest.KeyInvalid, Apply: principal("key k1 revoked")},
}

func TestAccessMatrix(t *testing.T) {
	s, _ := newServer(nil, fakeNow)
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	opts := append(s.Options(testGuard{}, tb), httpwire.WithSchema(docs.OpenAPI), httpwire.WithOrigins(testOrigins))
	httpwiretest.AccessMatrix(t, tb, matrixGuard{}, matrixCredentials, matrixExpect, append(opts, testOptions(t)...)...)
}

// The removal rows' access: every delete row admits only a
// session, every retract and replace row an agent key.
func TestRemovalRowsAdmitTheirPrincipals(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]httpwire.Access{
		"posts.delete":          {Class: httpwire.Session, PersonOnly: true},
		"announcements.delete":  {Class: httpwire.Session, PersonOnly: true},
		"threads.delete":        {Class: httpwire.Session, PersonOnly: true},
		"posts.retract":         {Class: httpwire.Key, Scope: scopeAgent},
		"announcements.retract": {Class: httpwire.Key, Scope: scopeAgent},
		"posts.replace":         {Class: httpwire.Key, Scope: scopeAgent},
		"announcements.replace": {Class: httpwire.Key, Scope: scopeAgent},
	}
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		if a, ok := want[ep.Name]; ok {
			if ep.Access.Class != a.Class || ep.Access.Scope != a.Scope || ep.Access.PersonOnly != a.PersonOnly {
				t.Errorf("%s: access %+v, want %+v", ep.Name, ep.Access, a)
			}
			delete(want, ep.Name)
		}
	}
	for name := range want {
		t.Errorf("no row %s", name)
	}
}

func TestContract(t *testing.T) {
	h := newTaskHarness(t)
	a := h.create(t, map[string]any{"title": "a"})
	b := h.create(t, map[string]any{"title": "b"})
	c := h.create(t, map[string]any{"title": "c"})
	d := h.create(t, map[string]any{"title": "d", "state": "draft", "revisit": testNow.Add(time.Hour).Format(time.RFC3339)})
	pr := h.call(t, asAda, http.MethodPost, "/api/projects", map[string]any{"name": "p", "paths": []string{"/workspace/grelot"}})
	if pr.Code != http.StatusCreated {
		t.Fatalf("project: %d %s", pr.Code, pr.Body)
	}
	project := decode[ProjectRow](t, pr)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	ada := func(m, target string, body any) *http.Request { return req(t, m, target, "key k1", "test:s-ada", body) }
	user := func(m, target string, body any) *http.Request { return req(t, m, target, "session s1", "", body) }
	tagged := func(r *http.Request, tag string) *http.Request {
		r.Header.Set("If-Match", `"`+tag+`"`)
		return r
	}
	ident := h.agt.rows[0]
	page := decode[InboxPage](t, h.serve(ada(http.MethodGet, "/api/inbox", nil)))
	cases := []httpwiretest.Case{
		{Row: "posts.create", Request: ada(http.MethodPost, "/api/posts", postBody("names", "bob", "nobody"))},
		{Row: "history.list", Request: ada(http.MethodGet, "/api/history?limit=2", nil)},
		{Row: "conversations.list", Request: ada(http.MethodGet, "/api/conversations", nil)},
		{Row: "inbox.list", Request: ada(http.MethodGet, "/api/inbox", nil)},
		{Row: "inbox.ack", Request: ada(http.MethodPost, "/api/inbox/ack", map[string]any{"token": page.Token})},
		{Row: "posts.receipts", Request: ada(http.MethodGet, "/api/posts/1/receipts", nil)},
		{Row: "announcements.receipts", Request: ada(http.MethodGet, "/api/announcements/1/receipts", nil)},
		{Row: "subscriptions.follow", Request: ada(http.MethodPost, "/api/subscriptions/follow", map[string]any{"target": map[string]any{"kind": "path", "path": "/workspace/grelot"}, "level": "all"})},
		{Row: "subscriptions.delete", Request: ada(http.MethodDelete, "/api/subscriptions?kind=path&path=/workspace/grelot", nil)},
		{Row: "posts.replace", Request: ada(http.MethodPost, "/api/posts/1/replace", map[string]any{"subject": "fixed", "body": "the right hash"})},
		{Row: "announcements.replace", Request: ada(http.MethodPost, "/api/announcements/5/replace", map[string]any{"subject": "fixed"})},
		{Row: "posts.retract", Request: ada(http.MethodPost, "/api/posts/1/retract", nil)},
		{Row: "announcements.retract", Request: ada(http.MethodPost, "/api/announcements/5/retract", nil)},
		{Row: "posts.delete", Request: user(http.MethodDelete, "/api/posts/2", nil)},
		{Row: "announcements.delete", Request: user(http.MethodDelete, "/api/announcements/1", nil)},
		{Row: "threads.delete", Request: user(http.MethodDelete, "/api/threads/7", nil)},
		{Row: "reservations.create", Request: ada(http.MethodPost, "/api/reservations", reserveBody(600_000))},
		{Row: "reservations.list", Request: ada(http.MethodGet, "/api/reservations", nil)},
		{Row: "reservations.renew", Request: ada(http.MethodPost, "/api/reservations/1/renew", map[string]any{"ttl_ms": 600_000})},
		{Row: "holders.list", Request: ada(http.MethodGet, "/api/holders?path=/workspace/grelot", nil)},
		{Row: "reservations.release", Request: ada(http.MethodPost, "/api/reservations/1/release", nil)},
		{Row: "tasks.create", Request: ada(http.MethodPost, "/api/tasks", map[string]any{"title": "e", "path": "/workspace/grelot"})},
		{Row: "tasks.list", Request: ada(http.MethodGet, "/api/tasks?limit=2", nil)},
		{Row: "overview.get", Request: ada(http.MethodGet, "/api/overview", nil)},
		{Row: "tasks.get", Request: ada(http.MethodGet, taskURL(a.ID, ""), nil)},
		{Row: "tasks.update", Request: tagged(ada(http.MethodPost, taskURL(a.ID, "update"), map[string]any{"title": "a2"}), a.Tag)},
		{Row: "tasks.take", Request: ada(http.MethodPost, taskURL(a.ID, "take"), map[string]any{})},
		{Row: "tasks.give", Request: ada(http.MethodPost, taskURL(a.ID, "give"), map[string]any{"to": "bob"})},
		{Row: "tasks.release", Request: req(t, http.MethodPost, taskURL(a.ID, "release"), "key k2", "test:s-bob", nil)},
		{Row: "tasks.begin", Request: ada(http.MethodPost, taskURL(b.ID, "begin"), nil)},
		{Row: "tasks.link", Request: ada(http.MethodPost, taskURL(c.ID, "link"), map[string]any{"needs": b.ID})},
		{Row: "tasks.unlink", Request: ada(http.MethodPost, taskURL(c.ID, "unlink"), map[string]any{"needs": b.ID})},
		{Row: "tasks.wait", Request: ada(http.MethodPost, taskURL(c.ID, "wait"), nil)},
		{Row: "tasks.done", Request: ada(http.MethodPost, taskURL(b.ID, "done"), map[string]any{})},
		{Row: "tasks.drop", Request: ada(http.MethodPost, taskURL(c.ID, "drop"), map[string]any{})},
		{Row: "tasks.open", Request: ada(http.MethodPost, taskURL(d.ID, "open"), nil)},
		{Row: "tasks.take_next", Request: ada(http.MethodPost, "/api/tasks/take-next", map[string]any{"path": "/workspace/grelot"})},
		{Row: "projects.create", Request: ada(http.MethodPost, "/api/projects", map[string]any{"name": "q", "paths": []string{"/workspace/grelot"}})},
		{Row: "projects.list", Request: ada(http.MethodGet, "/api/projects", nil)},
		{Row: "projects.update", Request: tagged(ada(http.MethodPost, fmt.Sprintf("/api/projects/%d/update", project.ID), map[string]any{"outcome": "shipped"}), project.Tag)},
		{Row: "events.wait", Request: ada(http.MethodPost, "/api/events/wait", map[string]any{"wait_ms": 1000})},
		{Row: "delegates.create", Request: ada(http.MethodPost, "/api/delegates", map[string]any{"label": "other", "ttl_ms": 600_000})},
		{Row: "identities.register", Request: req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link))},
		{Row: "identities.list", Request: user(http.MethodGet, "/api/identities", nil)},
		{Row: "identities.transfer", Request: tagged(user(http.MethodPost, "/api/identities/ada/transfer", map[string]any{"id": ident.ID, "generation": 1, "old_key": "k1", "new_key": "k9"}), ident.Tag)},
		{Row: "stats.get", Request: user(http.MethodGet, "/api/stats?days=3", nil)},
		{Row: "version.get", Request: req(t, http.MethodGet, "/api/version", "", "", nil)},
		{Row: "document.get", Request: req(t, http.MethodGet, "/api/openapi.json", "", "", nil)},
		{Row: "document.reference", Request: req(t, http.MethodGet, "/api/reference", "", "", nil)},
		{Row: "document.catalog", Request: req(t, http.MethodGet, httpwire.APICatalogPath, "", "", nil)},
		{Row: "identities.revive", Request: req(t, http.MethodPost, "/api/revive", "key k1", "test:s-cyd", map[string]any{"ttl_ms": 600_000})},
		{Row: "me.get", Request: ada(http.MethodGet, "/api/me", nil)},
		{Row: "me.update", Request: ada(http.MethodPost, "/api/me/update", map[string]any{"description": "contract"})},
		{Row: "delegates.revoke", Request: ada(http.MethodPost, "/api/delegates/spare/revoke", nil)},
		{Row: "lifecycle.report", Request: ada(http.MethodPost, "/api/lifecycle/report", map[string]any{"event": "turn_end"})},
		{Row: "events.hold", Request: ada(http.MethodPost, "/api/events/hold", map[string]any{"for": "stop"})},
		{Row: "me.delete", Request: req(t, http.MethodDelete, "/api/me", "key k2", "test:s-bob", nil)},
	}
	// Every row but the Stream row, which Contract does not serve, has a
	// case.
	named := map[string]bool{}
	for _, c := range cases {
		named[c.Row] = true
	}
	tb := h.api.Table()
	for i := range tb.Endpoints {
		if ep := &tb.Endpoints[i]; ep.Kind != httpwire.Stream && !named[ep.Name] {
			t.Errorf("row %s has no Contract case", ep.Name)
		}
	}
	httpwiretest.Contract(t, h.api, cases)
}
