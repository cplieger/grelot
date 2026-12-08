//go:build fixture

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/wire"
)

// PR-23: every keyed row publishes its idempotency window, and no other
// row carries one.
func TestKeyedRowsPublishTheirWindow(t *testing.T) {
	h := newHarness(t)
	var doc struct {
		Paths map[string]map[string]struct {
			Idempotency *struct {
				WindowS float64 `json:"window_s"`
			} `json:"x-idempotency"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(wire.Document, &doc); err != nil {
		t.Fatal(err)
	}
	tb := h.api.Table()
	keyed := 0
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		got := doc.Paths[tb.Prefix+ep.Path][strings.ToLower(ep.Method)].Idempotency
		switch {
		case !ep.Keyed && got != nil:
			t.Errorf("%s is not keyed but publishes x-idempotency", ep.Name)
		case !ep.Keyed:
		case got == nil:
			t.Errorf("%s is keyed and publishes no x-idempotency", ep.Name)
		case got.WindowS != ep.Window.Seconds() || got.WindowS <= 0:
			t.Errorf("%s publishes window_s %v, want its window %v", ep.Name, got.WindowS, ep.Window)
		default:
			keyed++
		}
	}
	if keyed != 5 {
		t.Errorf("%d keyed rows publish their window, want the 5 keyed rows", keyed)
	}
}

func TestDocumentRowServesTheSchema(t *testing.T) {
	t.Skip("waits for the first wiregen tag pinned to an httpwire tag carrying AL7's document row (plan-gaps W2); httpwire v1.0.0-dev.12 has none")
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/v1/openapi.json", "", "", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), wire.Document) {
		t.Errorf("the document row answered %d with %d bytes, want 200 and the %d bytes passed to WithSchema", rec.Code, rec.Body.Len(), len(wire.Document))
	}
}

func TestTakeNextReplaysItsClaim(t *testing.T) {
	t.Skip("waits for httpwire's train-1 Keyed tag (WG1, plan-gaps W1): one replay record per row and key, inserted in the effect's own transaction; until then take-next answers replay_pending (design 3.3)")
	h := newTaskHarness(t)
	task := h.create(t, map[string]any{"title": "a"})
	take := func() (int, TaskRow) {
		rec := h.serve(keyed(req(t, http.MethodPost, "/v1/tasks/take-next", "key k1", "s-ada", map[string]any{"path": "/workspace/grelot"}), "n1"))
		if rec.Code != http.StatusOK {
			return rec.Code, TaskRow{}
		}
		return rec.Code, decode[TaskRow](t, rec)
	}
	code, first := take()
	if code != http.StatusOK || first.ID != task.ID {
		t.Fatalf("take-next answered %d %+v, want 200 claiming T%d", code, first, task.ID)
	}
	if code, again := take(); code != http.StatusOK || again.ID != first.ID || again.Tag != first.Tag {
		t.Errorf("the resend answered %d %+v, want the kept claim", code, again)
	}
}
