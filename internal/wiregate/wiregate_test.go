package wiregate_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/access"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/internal/wiregate"
)

// The codes every authenticating row answers (from access's refusal.go)
// and the mount's code for a path no row matches.
var (
	authenticating = []string{
		"auth_method_not_allowed", "auth_required", "auth_session_expired", "auth_invalid_credentials",
		"auth_key_invalid", "auth_session_required", "auth_unavailable",
	}
	mount = []string{"auth_not_found"}
)

func TestRoute_mapsEachAccessToItsClass(t *testing.T) {
	cases := []struct {
		scope  string
		access wire.Access
		class  gate.Class
	}{
		{"agent", wire.AccessAgent, gate.Key},
		{"owner", wire.AccessOwner, gate.Scoped},
		{"agent-or-owner", wire.AccessAgentOrOwner, gate.Scoped},
		{"", wire.AccessPublic, gate.Public},
	}
	for _, c := range cases {
		r := &wire.Route{Name: "row", Method: http.MethodPost, Path: "/v1/row/{id}", Access: c.access}
		got := wiregate.Route(r)
		if got.Class != c.class || got.Scope != c.scope {
			t.Errorf("Access %d: class %d scope %q, want class %d and scope %q", c.access, got.Class, got.Scope, c.class, c.scope)
		}
		if got.Name != "POST /v1/row/{id}" || got.Method != http.MethodPost || got.Path != "/v1/row/{id}" {
			t.Errorf("Access %d: %+v, want the row's method and path, named by its pattern", c.access, got)
		}
	}
}

func TestRoute_panicsOnARowAdmittingNoOne(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Route of a zero Access returned, want a panic")
		}
	}()
	wiregate.Route(&wire.Route{Name: "row", Method: http.MethodGet, Path: "/v1/row"})
}

// A key's stream would outlive the key's revocation, so the owner's event
// stream admits a browser session alone.
func TestRoute_theOwnersEventStreamTakesASessionAlone(t *testing.T) {
	r := &wire.Route{Name: "events", Method: http.MethodGet, Path: "/v1/events", Kind: wire.KindEventStream, Access: wire.AccessOwner}
	if got := wiregate.Route(r); got.Class != gate.Session || got.Scope != "" {
		t.Errorf("the owner's event stream: class %d scope %q, want class %d (session) and no scope", got.Class, got.Scope, gate.Session)
	}
	got := make([]string, 0)
	for _, code := range wiregate.Codes(r) {
		got = append(got, string(code))
	}
	if want := slices.Sorted(slices.Values(slices.Concat(authenticating, mount))); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Errorf("the owner's event stream: Codes = %v, want %v", got, want)
	}
}

func TestCodes_isTheGatesCodesThenTheMounts(t *testing.T) {
	cases := []struct {
		name   string
		access wire.Access
		method string
		want   []string
	}{
		{"agent read", wire.AccessAgent, http.MethodGet, slices.Concat(authenticating, []string{"auth_key_required", "auth_scope_required"}, mount)},
		{"agent write", wire.AccessAgent, http.MethodPost, slices.Concat(authenticating, []string{"auth_key_required", "auth_scope_required"}, mount)},
		{"owner read", wire.AccessOwner, http.MethodGet, slices.Concat(authenticating, []string{"auth_scope_required", "auth_forbidden"}, mount)},
		{"owner write", wire.AccessOwner, http.MethodPut, slices.Concat(authenticating, []string{"auth_scope_required", "auth_forbidden", "auth_cross_origin"}, mount)},
		{"shared read", wire.AccessAgentOrOwner, http.MethodGet, slices.Concat(authenticating, []string{"auth_scope_required", "auth_forbidden"}, mount)},
		{"shared write", wire.AccessAgentOrOwner, http.MethodPost, slices.Concat(authenticating, []string{"auth_scope_required", "auth_forbidden", "auth_cross_origin"}, mount)},
		{"public read", wire.AccessPublic, http.MethodGet, slices.Concat([]string{"auth_method_not_allowed"}, mount)},
	}
	for _, c := range cases {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			r := &wire.Route{Name: "row", Method: c.method, Path: "/v1/row", Access: c.access}
			codes := wiregate.Codes(r)
			got := make([]string, 0, len(codes))
			for _, code := range codes {
				got = append(got, string(code))
			}
			if want := slices.Sorted(slices.Values(c.want)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
				t.Errorf("Codes = %v, want %v", got, want)
			}
			if gateCodes := gate.Codes(wiregate.Route(r)); !slices.Equal(codes, append(gateCodes, access.CodeNotFound)) {
				t.Errorf("Codes = %v, want gate.Codes %v followed by the mount's", codes, gateCodes)
			}
		})
	}
}
