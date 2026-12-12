package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func TestEveryRouteIsUnderAPIV1(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	if tb.Prefix != "/api/v1" {
		t.Errorf("table prefix %q, want /api/v1", tb.Prefix)
	}
	var doc struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Paths) == 0 {
		t.Fatal("the document has no paths")
	}
	for p := range doc.Paths {
		if !strings.HasPrefix(p, "/api/v1/") {
			t.Errorf("document path %s is outside /api/v1", p)
		}
	}
	for _, ep := range tb.Endpoints {
		if strings.HasPrefix(ep.Path, "/v1/") {
			t.Errorf("row %s path %s carries v1's prefix", ep.Name, ep.Path)
		}
	}
}

// TestAV1PathIsNotFound: v1's own routes match no v2 row, so a current
// client calling one is answered 404 not_found.
func TestAV1PathIsNotFound(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ method, target string }{
		{http.MethodPost, "/v1/posts"},
		{http.MethodGet, "/v1/inbox"},
		{http.MethodGet, "/v1/me"},
	} {
		r := req(t, c.method, c.target, "key k1", "s-ada", map[string]string{})
		r.Header.Set(wire.HeaderVersion, testVersion)
		if env := envelope(t, h.serve(r)); env.Code != "not_found" {
			t.Errorf("%s %s answered %s, want not_found", c.method, c.target, env.Code)
		}
	}
}

// A thread delete deletes any thread: no refusal names a task's thread.
func TestDocumentHasNoTaskThread(t *testing.T) {
	if strings.Contains(string(docs.OpenAPI), `"task_thread"`) {
		t.Error("the document still names the task_thread code")
	}
}
