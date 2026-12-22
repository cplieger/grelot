package server

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
)

func TestStatsFrames(t *testing.T) {
	h := newHarness(t)
	var bodies [][]byte
	for _, p := range []string{"key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/api/stats?days=3", p, "test:s-ada", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: answer %d %s, want 200", p, rec.Code, rec.Body)
		}
		bodies = append(bodies, rec.Body.Bytes())
	}
	if !bytes.Equal(bodies[0], bodies[1]) {
		t.Errorf("a key read %s and a session %s, want the same frames", bodies[0], bodies[1])
	}
	got := decode[StatsAnswer](t, h.serve(req(t, http.MethodGet, "/api/stats?days=3", "key k1", "test:s-ada", nil))).Posts
	first := float64(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -2).UnixMilli())
	if got.Name != "grelot_posts_daily" || got.Unit != "count" || len(got.X) != 3 || got.X[0] != first {
		t.Fatalf("frame %s %s x %v, want grelot_posts_daily count over 3 days from %v", got.Name, got.Unit, got.X, first)
	}
	if len(got.Series) != 2 || got.Series[0].Key != "direct" || got.Series[1].Key != "path" {
		t.Fatalf("series %+v, want direct then path", got.Series)
	}
	direct := got.Series[0].Values
	if direct[0] == nil || *direct[0] != 1 || direct[1] != nil || direct[2] != nil {
		t.Errorf("direct values %v, want 1 then two gaps", direct)
	}
	if path := got.Series[1].Values; path[2] == nil || *path[2] != 2 {
		t.Errorf("path values %v, want 2 on the third day", path)
	}
	if def := decode[StatsAnswer](t, h.serve(req(t, http.MethodGet, "/api/stats", "key k1", "test:s-ada", nil))).Posts; len(def.X) != defaultStatsDays {
		t.Errorf("default span %d days, want %d", len(def.X), defaultStatsDays)
	}
}

func TestStatsSpanBounds(t *testing.T) {
	h := newHarness(t)
	for _, q := range []string{"days=0", "days=91"} {
		rec := h.serve(req(t, http.MethodGet, "/api/stats?"+q, "key k1", "test:s-ada", nil))
		if env := envelope(t, rec); env.Code != "bad_query" || !hasField(env, "days", "range") {
			t.Errorf("%s: answer %d %s %+v, want bad_query with a days range field", q, rec.Code, env.Code, env.Fields)
		}
	}
}

func TestVersionAnswersEveryCaller(t *testing.T) {
	h := newHarness(t)
	for _, p := range []string{"", "key k1", "session s1"} {
		rec := h.serve(req(t, http.MethodGet, "/api/version", p, "", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: answer %d %s, want 200", p, rec.Code, rec.Body)
		}
		if got := decode[VersionAnswer](t, rec).Version; got != testVersion {
			t.Errorf("%q: version %q, want %q", p, got, testVersion)
		}
	}
}

func TestVersionBelowTheFloorIsRefused(t *testing.T) {
	h := newHarness(t)
	r := req(t, http.MethodGet, "/api/version", "", "", nil)
	r.Header.Set("Grelot-Version", "1.0.0")
	if env := envelope(t, h.serve(r)); env.Code != "upgrade_required" || env.Message != "install grelot 2" {
		t.Errorf("below the floor: %s %q, want upgrade_required naming the install line", env.Code, env.Message)
	}
}

func TestDocumentRowServesTheSchema(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/api/openapi.json", "", "", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), docs.OpenAPI) {
		t.Errorf("the document row answered %d with %d bytes, want 200 and the %d bytes passed to WithSchema", rec.Code, rec.Body.Len(), len(docs.OpenAPI))
	}
}

func TestReferenceRowServesThePage(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/api/reference", "", "", nil))
	if ct := rec.Header().Get("Content-Type"); rec.Code != http.StatusOK || !strings.HasPrefix(ct, "text/html") || !bytes.Equal(rec.Body.Bytes(), docs.Reference) {
		t.Errorf("the reference row answered %d %q with %d bytes, want 200 text/html and the %d bytes passed to WithReference", rec.Code, ct, rec.Body.Len(), len(docs.Reference))
	}
}

// TestResolvingRowsAnswerNotFound holds every row whose caller the guard
// resolves to a union holding not_found, the answer of a call no identity
// acts for.
func TestResolvingRowsAnswerNotFound(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	d, err := httpwire.Derive(tb, GuardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		if ep.Access.Class == httpwire.Public || unresolved(ep.Name) || shared(ep) {
			continue
		}
		if !slices.Contains(ep.Errors, codeNotFound) {
			t.Errorf("%s: union %v holds no not_found", ep.Name, ep.Errors)
		}
	}
}
