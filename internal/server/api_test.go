package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/wire"
)

func TestEveryRouteIsUnderV1(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	if tb.Prefix != "/v1" {
		t.Errorf("table prefix %q, want /v1", tb.Prefix)
	}
	var doc struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(wire.Document, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Paths) == 0 {
		t.Fatal("the document has no paths")
	}
	for p := range doc.Paths {
		if !strings.HasPrefix(p, "/v1/") {
			t.Errorf("document path %s is outside /v1", p)
		}
	}
}

func TestNoAPIRoute(t *testing.T) {
	h := newHarness(t)
	for _, target := range []string{"/api/messages", "/api/v1/inbox", "/api/stats"} {
		if rec := h.serve(req(t, http.MethodGet, target, "key k1", "s-ada", nil)); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s answered %d, want 404", target, rec.Code)
		}
	}
}
