//go:build fixture

package server

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// PR-16: one row answers each question for every principal. Every read
// row a session and an agent key both reach, outside the personal rows,
// answers them the same value, its cursors aside.
func TestOneRowPerQuestion(t *testing.T) {
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "a"})
	if rec := h.call(t, asAda, http.MethodPost, "/v1/projects", map[string]any{"name": "p", "paths": []string{"/workspace/grelot"}}); rec.Code != http.StatusCreated {
		t.Fatalf("project: %d %s", rec.Code, rec.Body)
	}
	if rec := h.serve(keyed(req(t, http.MethodPost, "/v1/reservations", "key k1", "s-ada", reserveBody(600_000)), "r1")); rec.Code != http.StatusCreated {
		t.Fatalf("reserve: %d %s", rec.Code, rec.Body)
	}
	targets := map[string]string{
		"history.list":           "/v1/history",
		"posts.receipts":         "/v1/posts/1/receipts",
		"announcements.receipts": "/v1/announcements/1/receipts",
		"holders.list":           "/v1/holders?path=/workspace/x",
		"tasks.list":             "/v1/tasks",
		"tasks.get":              taskURL(task.ID, ""),
		"projects.list":          "/v1/projects",
		"identities.list":        "/v1/identities",
		"incarnation.get":        "/v1/incarnation",
		"stats.get":              "/v1/stats",
	}
	tb := h.api.Table()
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		shared := ep.Method == http.MethodGet && ep.Kind != httpwire.Stream && !ep.Personal && ep.Access.Class == httpwire.Scoped
		if shared != (targets[ep.Name] != "") {
			t.Errorf("row %s: shared read %v, but the test lists it %v", ep.Name, shared, !shared)
		}
	}
	for name, target := range targets {
		t.Run(name, func(t *testing.T) {
			var answers [2]map[string]any
			for i, who := range []string{asUser, asAda} {
				rec := h.call(t, who, http.MethodGet, target, nil)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: %d %s", who, rec.Code, rec.Body)
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &answers[i]); err != nil {
					t.Fatal(err)
				}
				delete(answers[i], "next_cursor")
				delete(answers[i], "prev_cursor")
			}
			if !reflect.DeepEqual(answers[0], answers[1]) {
				t.Errorf("a session read %v and an agent key %v, want one answer", answers[0], answers[1])
			}
		})
	}
}
