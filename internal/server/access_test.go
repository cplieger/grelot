package server

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func registerBody(name, link string) map[string]any {
	b := map[string]any{"name": name}
	if link != "" {
		b["delegate"] = link
	}
	return b
}

func TestDelegateLink(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/v1/delegates", "key k1", "s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))
	got := decode[DelegateAnswer](t, rec)
	if rec.Code != http.StatusCreated || got.Link != "link-review" || got.Handle != "ada/review" {
		t.Errorf("answer %d %+v, want 201 link-review for ada/review", rec.Code, got)
	}
	if rec := h.serve(req(t, http.MethodPost, "/v1/delegates", "session s1", "", map[string]any{"label": "x", "ttl_ms": 600_000})); envelope(t, rec).Code != "auth_key_required" {
		t.Errorf("session answer %d, want auth_key_required", rec.Code)
	}
}

func TestDelegateLinkWithNoLeases(t *testing.T) {
	h := newHarness(t)
	h.agt.leases = false
	rec := h.serve(req(t, http.MethodPost, "/v1/delegates", "key k1", "s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))
	if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != httpwireCode(string(wire.CodeLeasesPending)) {
		t.Errorf("answer %d %s, want 503 leases_pending", rec.Code, env.Code)
	}
	rec = h.serve(req(t, http.MethodPost, "/v1/register", "key k2", "s-new", registerBody("fay", "")))
	if rec.Code != http.StatusCreated {
		t.Errorf("an ordinary registration answered %d %s, want 201", rec.Code, rec.Body)
	}
}

func TestRegister(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/v1/register", "key k2", "s-new", registerBody("fay", "")))
	got := decode[IdentityRow](t, rec)
	if rec.Code != http.StatusCreated || got.Name != "fay" || got.KeyID != "k2" || got.Parent != nil {
		t.Errorf("new identity answer %d %+v, want 201 fay bound to k2 with no parent", rec.Code, got)
	}
	rec = h.serve(req(t, http.MethodPost, "/v1/register", "key k1", "s-ada", registerBody("ada", "")))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusOK || got.ID != 2 {
		t.Errorf("the session's live identity answered %d %+v, want 200 ada (2)", rec.Code, got)
	}
}

func TestRegisterHeldName(t *testing.T) {
	for name, holder := range map[string]string{"bob": holderLive, "cyd": holderDormant, "dee": holderOldName, "eve": holderRetired} {
		t.Run(holder, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/v1/register", "key k2", "s-new", registerBody(name, "")))
			env := envelope(t, rec)
			if rec.Code != http.StatusConflict || env.Code != httpwireCode(string(wire.CodeNameHeld)) || env.Reason != holder {
				t.Errorf("answer %d %s reason %q, want 409 name_held reason %s", rec.Code, env.Code, env.Reason, holder)
			}
		})
	}
}

// TestDelegateLinkIsSpentOnlyByTheClaim is API-O1: a GET and a HEAD on the
// claim's route leave the link, the POST claim spends it once, a second
// claim is refused, and a cross-origin POST is refused by the write check.
func TestDelegateLinkIsSpentOnlyByTheClaim(t *testing.T) {
	h := newHarness(t)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/v1/delegates", "key k1", "s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := h.serve(req(t, m, "/v1/register", "key k2", "s-sub", nil)); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s answered %d, want 405", m, rec.Code)
		}
	}
	cross := req(t, http.MethodPost, "/v1/register", "key k2", "s-sub", registerBody("sub", link))
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := h.serve(cross); rec.Code != http.StatusForbidden || envelope(t, rec).Code != "cross_origin_refused" {
		t.Errorf("cross-origin claim answered %d %s, want 403 cross_origin_refused", rec.Code, rec.Body)
	}
	if !h.agt.links[link] {
		t.Fatalf("the link was spent before the claim")
	}
	rec := h.serve(req(t, http.MethodPost, "/v1/register", "key k2", "s-sub", registerBody("sub", link)))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusCreated || got.Parent == nil || *got.Parent != (IdentityRef{ID: 2, Name: "ada", Registered: true}) {
		t.Errorf("claim answered %d %+v, want 201 with parent ada", rec.Code, got)
	}
	rec = h.serve(req(t, http.MethodPost, "/v1/register", "key k3", "s-other", registerBody("sub2", link)))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
		t.Errorf("second claim answered %d %s, want 404 not_found", rec.Code, env.Code)
	}
}

func TestIdentitiesList(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/v1/identities", "session s1", "", nil))
	got := decode[httpwire.List[IdentityRow]](t, rec)
	if rec.Code != http.StatusOK || len(got.Items) != 1 || got.Items[0].KeyID != "k1" || got.Items[0].Tag != (httpwire.Tag{Open: testOpen, Rev: 1}) {
		t.Errorf("answer %d %+v, want ada bound to k1 at rev 1", rec.Code, got)
	}
}

func TestConfirmIdentities(t *testing.T) {
	tag := httpwire.Tag{Open: testOpen, Rev: 1}
	for _, tc := range []struct {
		name  string
		p     string
		code  string
		items []map[string]any
	}{
		{name: "current tag", p: "session s1", items: []map[string]any{{"id": 2, "key_id": "k1", "tag": tag.String()}}},
		{name: "moved tag", p: "session s1", code: "stale_version", items: []map[string]any{{"id": 2, "key_id": "k1", "tag": httpwire.Tag{Open: testOpen, Rev: 2}.String()}}},
		{name: "no items", p: "session s1", code: "bad_body", items: []map[string]any{}},
		{name: "a key", p: "key k1", code: "person_required", items: []map[string]any{{"id": 2, "key_id": "k1", "tag": tag.String()}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/v1/identities/confirm", tc.p, "s-ada", map[string]any{"items": tc.items}))
			if tc.code == "" {
				if rec.Code != http.StatusNoContent || len(h.agt.confirm) != 1 {
					t.Errorf("answer %d %s, want 204 and one confirmation", rec.Code, rec.Body)
				}
				return
			}
			if env := envelope(t, rec); env.Code != httpwireCode(tc.code) || len(h.agt.confirm) != 0 {
				t.Errorf("answer %d %s with %d confirmations, want %s and none", rec.Code, env.Code, len(h.agt.confirm), tc.code)
			}
		})
	}
}

func TestTransferIdentity(t *testing.T) {
	body := map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"}
	for _, tc := range []struct {
		name   string
		p      string
		target string
		code   string
		rev    uint64
		id     int
	}{
		{name: "current tag", target: "/v1/identities/ada/transfer", rev: 1, id: 2},
		{name: "moved tag", target: "/v1/identities/ada/transfer", rev: 2, id: 2, code: "stale_version"},
		{name: "another identity's id", target: "/v1/identities/bob/transfer", rev: 1, id: 2, code: "bad_body"},
		{name: "a stale sign-in", p: "session s1 stale", target: "/v1/identities/ada/transfer", rev: 1, id: 2, code: "auth_recent_auth_required"},
		{name: "a key", p: "key k1", target: "/v1/identities/ada/transfer", rev: 1, id: 2, code: "person_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			p := tc.p
			if p == "" {
				p = "session s1"
			}
			r := req(t, http.MethodPost, tc.target, p, "", body)
			r.Header.Set("If-Match", `"`+httpwire.Tag{Open: testOpen, Rev: tc.rev}.String()+`"`)
			rec := h.serve(r)
			if tc.code != "" {
				if env := envelope(t, rec); env.Code != httpwireCode(tc.code) || h.agt.rows[0].KeyID != "k1" {
					t.Errorf("answer %d %s, key %s, want %s with ada still on k1", rec.Code, env.Code, h.agt.rows[0].KeyID, tc.code)
				}
				return
			}
			got := decode[IdentityRow](t, rec)
			if rec.Code != http.StatusOK || got.KeyID != "k9" || got.Tag.Rev != 2 {
				t.Errorf("answer %d %+v, want 200 on k9 at rev 2", rec.Code, got)
			}
		})
	}
}
