package wirespec

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesshttp"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/go/wiregen/v2"
	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/internal/wiregate"
)

// A route added to wire.Routes or to specs alone fails here, before the
// generator writes a document that lacks it or the server binds it bare.
func TestSpecCoversEveryRow(t *testing.T) {
	rows := map[string]bool{}
	for i := range wire.Routes {
		name := wire.Routes[i].Name
		if rows[name] {
			t.Errorf("two rows are named %s", name)
		}
		rows[name] = true
		if _, ok := specs[name]; !ok {
			t.Errorf("row %s has no spec", name)
		}
	}
	for name := range specs {
		if !rows[name] {
			t.Errorf("spec %s names no row", name)
		}
	}
}

// TestPagedRowsAnswerAList holds the list rule: a Paged row answers a
// named struct whose one embedded field is a wire.List instantiation and
// its query embeds wire.Page, and no other row's answer embeds a List or
// query embeds a Page.
func TestPagedRowsAnswerAList(t *testing.T) {
	for i := range wire.Routes {
		r := &wire.Routes[i]
		s := specs[r.Name]
		embedded := 0
		lists := 0
		if s.Response != nil && s.Response.Kind() == reflect.Struct {
			for f := range s.Response.Fields() {
				if !f.Anonymous {
					continue
				}
				embedded++
				if isList(f.Type) {
					lists++
				}
			}
		}
		switch {
		case r.Paged && (s.Response == nil || isList(s.Response) || embedded != 1 || lists != 1):
			t.Errorf("Paged row %s answers %v, want a named struct embedding one wire.List", r.Name, s.Response)
		case r.Paged && !embedsPage(s.Query):
			t.Errorf("Paged row %s's query %v embeds no wire.Page", r.Name, s.Query)
		case !r.Paged && lists > 0:
			t.Errorf("row %s is not Paged but answers %v, which embeds a wire.List", r.Name, s.Response)
		case !r.Paged && embedsPage(s.Query):
			t.Errorf("row %s is not Paged but its query %v embeds a wire.Page", r.Name, s.Query)
		}
	}
}

func isList(t reflect.Type) bool {
	return t.PkgPath() == reflect.TypeFor[wire.Error]().PkgPath() && strings.HasPrefix(t.Name(), "List[")
}

func embedsPage(q reflect.Type) bool {
	if q == nil {
		return false
	}
	for f := range q.Fields() {
		if f.Anonymous && f.Type == reflect.TypeFor[wire.Page]() {
			return true
		}
	}
	return false
}

// endpoint is the Registry endpoint of the row named name.
func endpoint(t *testing.T, reg *wiregen.Registry, name string) *wiregen.Endpoint {
	t.Helper()
	i := slices.IndexFunc(reg.Endpoints, func(e wiregen.Endpoint) bool { return e.Name == name })
	if i < 0 {
		t.Fatalf("Registry has no endpoint %s", name)
	}
	return &reg.Endpoints[i]
}

// Every row's declared auth_ codes are exactly the gate's for that row,
// each with access's status, so the generated union and the running gate
// cannot drift.
func TestRowsDeclareTheGatesCodes(t *testing.T) {
	reg := Registry()
	for i := range wire.Routes {
		r := &wire.Routes[i]
		t.Run(r.Name, func(t *testing.T) {
			declared := map[string]int{}
			for _, e := range endpoint(t, reg, r.Name).Errors {
				if strings.HasPrefix(e.Code, "auth_") {
					declared[e.Code] = e.Status
				}
			}
			want := map[string]int{}
			for _, c := range wiregate.Codes(r) {
				want[string(c)] = access.NewError(c, "", nil).Status
			}
			if !maps.Equal(declared, want) {
				t.Errorf("declared %v, want the gate's %v", declared, want)
			}
		})
	}
}

// Every row's union holds grelot's common codes: a deadline passed, the
// server stopping, a failure of its own, and on every row the gate
// authenticates the key bucket's 429; a list row adds the cursor's two
// refusals.
func TestRowsDeclareTheCommonCodes(t *testing.T) {
	reg := Registry()
	for i := range wire.Routes {
		r := &wire.Routes[i]
		t.Run(r.Name, func(t *testing.T) {
			declared := map[string]int{}
			for _, e := range endpoint(t, reg, r.Name).Errors {
				declared[e.Code] = e.Status
			}
			want := map[string]int{"timeout": 503, "shutting_down": 503, "internal_error": 500}
			if r.Access != wire.AccessPublic {
				want["rate_limited"] = 429
			}
			if r.Paged {
				want["cursor_invalid"] = 400
				want["cursor_mismatch"] = 400
			}
			for code, status := range want {
				if got, ok := declared[code]; !ok || got != status {
					t.Errorf("%s: declared %d (present %v), want %d", code, got, ok, status)
				}
			}
			if _, ok := declared["rate_limited"]; ok && r.Access == wire.AccessPublic {
				t.Error("a public row declares rate_limited, which takes no key's token")
			}
		})
	}
}

// Each row names the credentials its Access admits: an agent row a bearer
// key of the agent scope, an owner row the session cookie or a bearer key
// of the owner scope, the owner's event stream the session cookie alone,
// a public row none.
func TestRowsDeclareTheirCredential(t *testing.T) {
	reg := Registry()
	if s := reg.OpenAPI.SecuritySchemes["bearerKey"]; s.Type != "http" || s.Scheme != "bearer" {
		t.Errorf("bearerKey is %+v, want http bearer", s)
	}
	if s := reg.OpenAPI.SecuritySchemes["sessionCookie"]; s.Type != "apiKey" || s.In != "cookie" || s.Name != "auth_session" {
		t.Errorf("sessionCookie is %+v, want the auth_session cookie", s)
	}
	for i := range wire.Routes {
		r := &wire.Routes[i]
		var want []wiregen.SecurityRequirement
		switch {
		case r.Access == wire.AccessAgent:
			want = []wiregen.SecurityRequirement{{"bearerKey": {"agent"}}}
		case r.Access == wire.AccessOwner && r.Kind == wire.KindEventStream:
			want = []wiregen.SecurityRequirement{{"sessionCookie": nil}}
		case r.Access == wire.AccessOwner:
			want = []wiregen.SecurityRequirement{{"sessionCookie": nil}, {"bearerKey": {"owner"}}}
		case r.Access == wire.AccessAgentOrOwner:
			want = []wiregen.SecurityRequirement{{"sessionCookie": nil}, {"bearerKey": {"owner"}}, {"bearerKey": {"agent"}}}
		default:
		}
		if got := endpoint(t, reg, r.Name).Security; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: security %v, want %v", r.Name, got, want)
		}
	}
}

// draft-ietf-httpapi-idempotency-key-header section 2.3 asks a server to
// publish how long it keeps a key; grelot keeps a write's answer for 5
// minutes after the write succeeds, and keeps nothing for a refusal.
func TestKeyedRowsPublishTheReplayWindow(t *testing.T) {
	const want = "Once the write succeeds, the server keeps its answer for 5 minutes: the key arriving again in that time gets that answer and stores nothing, and after it the key is new. " +
		"A refused write keeps nothing, so its key sent again runs the write again."
	reg := Registry()
	for i := range wire.Routes {
		r := &wire.Routes[i]
		if !r.Keyed {
			continue
		}
		var desc string
		for _, h := range endpoint(t, reg, r.Name).Headers {
			if h.Name == wire.HeaderIdempotencyKey {
				desc = h.Description
			}
		}
		if !strings.Contains(desc, want) {
			t.Errorf("%s: Idempotency-Key says %q, want it to contain %q", r.Name, desc, want)
		}
	}
}

// A wire.Kind added with no wiregen kind stops the generator rather than
// reaching the document as JSON.
func TestKindOf_mapsEveryKindAndRefusesAnother(t *testing.T) {
	for k, want := range map[wire.Kind]wiregen.Kind{wire.KindJSON: wiregen.KindJSON, wire.KindEventStream: wiregen.KindEventStream} {
		if got := kindOf(&wire.Route{Name: "r", Kind: k}); got != want {
			t.Errorf("kindOf(%d) = %d, want %d", k, got, want)
		}
	}
	t.Run("an unmapped kind panics", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Error("kindOf of an unmapped kind returned")
			}
		}()
		kindOf(&wire.Route{Name: "r", Kind: wire.KindEventStream + 1})
	})
}

// Each access route is an operation at its descriptor's method and path,
// whose union is the codes access declares for it, the gate's for the
// public row grelot mounts it as, and grelot's own failure.
func TestAccessRoutesDeclareAccessCodes(t *testing.T) {
	reg := Registry()
	for _, d := range wiregate.AuthDescriptors() {
		t.Run(d.Name, func(t *testing.T) {
			e := endpoint(t, reg, d.Name)
			if e.Method != d.Method || e.Path != d.Path {
				t.Errorf("operation %s %s, want %s %s", e.Method, e.Path, d.Method, d.Path)
			}
			declared := map[string]int{}
			for _, er := range e.Errors {
				declared[er.Code] = er.Status
			}
			want := map[string]int{"internal_error": 500}
			codes := slices.Concat(d.Codes, gate.Codes(gate.Route{Name: d.Name, Method: d.Method, Path: d.Path, Class: gate.Public}), gate.MountCodes())
			for _, c := range codes {
				want[string(c)] = access.NewError(c, "", nil).Status
			}
			if !maps.Equal(declared, want) {
				t.Errorf("declared %v, want %v", declared, want)
			}
		})
	}
}

// An access route names the credential its class admits: none for a
// public route, the session cookie for a session, step-up or recovery
// route.
func TestAccessRoutesDeclareTheirCredential(t *testing.T) {
	reg := Registry()
	for _, d := range wiregate.AuthDescriptors() {
		var want []wiregen.SecurityRequirement
		switch d.Class {
		case accesshttp.ClassPublic:
		case accesshttp.ClassSession, accesshttp.ClassRecentAuth, accesshttp.ClassRecovery:
			want = []wiregen.SecurityRequirement{{"sessionCookie": nil}}
		default:
			t.Errorf("%s: class %s, which no grelot setting gives an access route", d.Name, d.Class)
			continue
		}
		if got := endpoint(t, reg, d.Name).Security; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: security %v, want %v", d.Name, got, want)
		}
	}
}
