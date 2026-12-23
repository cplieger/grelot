package server

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// registerBody is a registration of name, or with link the link's claim,
// which sends no name.
func registerBody(name, link string) map[string]any {
	if link != "" {
		return map[string]any{"delegate": link}
	}
	return map[string]any{"name": name}
}

// A registration names its identity, or sends a delegate link alone: the
// delegate's name is the handle its link names.
func TestRegister_aNameOrALinkAlone(t *testing.T) {
	h := newHarness(t)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	for _, c := range []struct {
		body  map[string]any
		field string
	}{
		{map[string]any{}, "name"},
		{map[string]any{"delegate": link, "name": "sub"}, "name"},
		{map[string]any{"delegate": link, "take_over": true}, "take_over"},
	} {
		rec := h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", c.body))
		if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || len(env.Fields) != 1 || env.Fields[0].Path != c.field {
			t.Errorf("%v answered %d %+v, want 400 naming %s", c.body, rec.Code, env, c.field)
		}
	}
	if len(h.agt.regs) != 0 {
		t.Fatalf("a refused registration reached the store: %+v", h.agt.regs)
	}
	rec := h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link)))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusCreated || got.Name != "ada/review" {
		t.Errorf("the claim answered %d %+v, want 201 as ada/review", rec.Code, got)
	}
}

func TestDelegateLink(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))
	got := decode[DelegateAnswer](t, rec)
	if rec.Code != http.StatusCreated || got.Link == "" || got.Handle != "ada/review" {
		t.Errorf("answer %d %+v, want 201 a link for ada/review", rec.Code, got)
	}
	if rec := h.serve(req(t, http.MethodPost, "/api/delegates", "session s1", "", map[string]any{"label": "x", "ttl_ms": 600_000})); envelope(t, rec).Code != "auth_key_required" {
		t.Errorf("session answer %d, want auth_key_required", rec.Code)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "taken", "ttl_ms": 600_000}))
	if env := envelope(t, rec); rec.Code != http.StatusConflict || env.Code != store.CodeNameHeld || env.Reason != reasonRetired {
		t.Errorf("a held handle answered %d %s reason %q, want 409 name_held retired", rec.Code, env.Code, env.Reason)
	}
}

func TestDelegateLinkTTL(t *testing.T) {
	for _, tc := range []struct {
		name string
		ttl  int64
		code int
	}{
		{name: "a day", ttl: 24 * 60 * 60_000, code: http.StatusCreated},
		{name: "past a day", ttl: 24*60*60_000 + 60_000, code: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": tc.ttl}))
			if rec.Code != tc.code {
				t.Fatalf("answer %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
			if tc.code == http.StatusCreated {
				return
			}
			if env := envelope(t, rec); !hasField(env, "ttl_ms", errcode.FieldRange) {
				t.Errorf("fields %+v, want a ttl_ms %s field", env.Fields, errcode.FieldRange)
			}
		})
	}
}

func TestDelegateLinkUnserved(t *testing.T) {
	h := newHarness(t)
	h.agt.servesLinks = false
	rec := h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))
	if env := envelope(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != store.CodeLeasesPending {
		t.Errorf("answer %d %s, want 503 leases_pending", rec.Code, env.Code)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/register", "key k2", "test:s-new", registerBody("fay", "")))
	if rec.Code != http.StatusCreated {
		t.Errorf("an ordinary registration answered %d %s, want 201", rec.Code, rec.Body)
	}
}

func TestRegister(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodPost, "/api/register", "key k2", "test:s-new", registerBody("fay", "")))
	got := decode[IdentityRow](t, rec)
	if rec.Code != http.StatusCreated || got.Name != "fay" || got.KeyID != "k2" || got.Parent != nil {
		t.Errorf("new identity answer %d %+v, want 201 fay bound to k2 with no parent", rec.Code, got)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-ada", registerBody("ada", "")))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusOK || got.ID != 2 {
		t.Errorf("the session's live identity answered %d %+v, want 200 ada (2)", rec.Code, got)
	}
}

func TestRegisterHeldName(t *testing.T) {
	for name, reason := range map[string]string{"bob": reasonLive, "cyd": reasonDormant, "dee": reasonOldName, "eve": reasonRetired} {
		t.Run(reason, func(t *testing.T) {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, "/api/register", "key k2", "test:s-new", registerBody(name, "")))
			env := envelope(t, rec)
			if rec.Code != http.StatusConflict || env.Code != store.CodeNameHeld || env.Reason != reason {
				t.Errorf("answer %d %s reason %q, want 409 name_held reason %s", rec.Code, env.Code, env.Reason, reason)
			}
		})
	}
}

// TestDelegateLinkIsSpentOnlyByTheClaim: a GET and a HEAD on the claim's
// route leave the link, the POST claim spends it once, a second
// claim is refused, and a cross-origin POST carrying the session cookie is
// refused by the write check.
func TestDelegateLinkIsSpentOnlyByTheClaim(t *testing.T) {
	h := newHarness(t)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		if rec := h.serve(req(t, m, "/api/register", "key k1", "test:s-sub", nil)); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s answered %d, want 405", m, rec.Code)
		}
	}
	cross := req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link))
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Cookie", sessionCookie+"=s")
	if rec := h.serve(cross); rec.Code != http.StatusForbidden || envelope(t, rec).Code != "cross_origin_refused" {
		t.Errorf("cross-origin claim answered %d %s, want 403 cross_origin_refused", rec.Code, rec.Body)
	}
	if _, ok := h.agt.links[store.HashLink(link)]; !ok {
		t.Fatalf("the link was spent before the claim")
	}
	rec := h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link)))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusCreated || got.Parent == nil || *got.Parent != (IdentityRef{ID: 2, Name: "ada", Registered: true}) {
		t.Errorf("claim answered %d %+v, want 201 with parent ada", rec.Code, got)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-other", registerBody("", link)))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
		t.Errorf("second claim answered %d %s, want 404 not_found", rec.Code, env.Code)
	}
}

// TestDelegateLinkReachesTheStoreHashed: the store is handed the link's
// SHA-256 only, when it is made and when it is spent.
func TestDelegateLinkReachesTheStoreHashed(t *testing.T) {
	h := newHarness(t)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	if rec := h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link))); rec.Code != http.StatusCreated {
		t.Fatalf("claim answered %d %s, want 201", rec.Code, rec.Body)
	}
	for _, got := range []any{h.agt.grants, h.agt.regs} {
		if s := fmt.Sprintf("%+v", got); strings.Contains(s, link) {
			t.Errorf("the store was handed the link itself: %s", s)
		}
	}
}

// TestDelegateLinkSpentOnlyByTheParentsKey: another key holding the link
// gets not_found and leaves it unspent; the parent's bound key spends it.
func TestDelegateLinkSpentOnlyByTheParentsKey(t *testing.T) {
	h := newHarness(t)
	link := decode[DelegateAnswer](t, h.serve(req(t, http.MethodPost, "/api/delegates", "key k1", "test:s-ada", map[string]any{"label": "review", "ttl_ms": 600_000}))).Link
	rec := h.serve(req(t, http.MethodPost, "/api/register", "key k2", "test:s-sub", registerBody("", link)))
	if env := envelope(t, rec); rec.Code != http.StatusNotFound || env.Code != codeNotFound {
		t.Errorf("another key's claim answered %d %s, want 404 not_found", rec.Code, rec.Body)
	}
	rec = h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-sub", registerBody("", link)))
	if got := decode[IdentityRow](t, rec); rec.Code != http.StatusCreated || got.Parent == nil || got.Parent.ID != 2 {
		t.Errorf("the parent's key's claim answered %d %+v, want 201 with parent ada", rec.Code, got)
	}
}

func TestIdentitiesList(t *testing.T) {
	h := newHarness(t)
	rec := h.serve(req(t, http.MethodGet, "/api/identities", "session s1", "", nil))
	got := decode[httpwire.List[IdentityRow]](t, rec)
	if rec.Code != http.StatusOK || len(got.Items) != 1 || got.Items[0].KeyID != "k1" || got.Items[0].Tag != testTag(1) {
		t.Errorf("answer %d %+v, want ada bound to k1 at rev 1", rec.Code, got)
	}
}

func TestTransferIdentity(t *testing.T) {
	body := map[string]any{"id": 2, "generation": 1, "old_key": "k1", "new_key": "k9"}
	for _, tc := range []struct {
		name   string
		p      string
		target string
		code   string
		field  string
		rev    uint64
		id     int
		gen    int
	}{
		{name: "current tag", target: "/api/identities/ada/transfer", rev: 1},
		{name: "moved tag", target: "/api/identities/ada/transfer", rev: 2, code: "stale_version"},
		{name: "another generation", target: "/api/identities/ada/transfer", rev: 1, gen: 2, code: "stale_version"},
		{name: "another identity's id", target: "/api/identities/bob/transfer", rev: 1, code: "invalid_body", field: "id"},
		{name: "a delegate by its handle", target: "/api/identities/ada%2Freview/transfer", rev: 1, id: 5, code: "invalid_body", field: "name"},
		{name: "a stale sign-in", p: "session s1 stale", target: "/api/identities/ada/transfer", rev: 1, code: "auth_recent_auth_required"},
		{name: "a key", p: "key k1", target: "/api/identities/ada/transfer", rev: 1, code: "person_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.ids.names[5] = "ada/review"
			p := tc.p
			if p == "" {
				p = "session s1"
			}
			b := maps.Clone(body)
			if tc.gen != 0 {
				b["generation"] = tc.gen
			}
			if tc.id != 0 {
				b["id"] = tc.id
			}
			r := req(t, http.MethodPost, tc.target, p, "", b)
			r.Header.Set("If-Match", `"`+testTag(tc.rev)+`"`)
			rec := h.serve(r)
			if tc.code != "" {
				env := envelope(t, rec)
				if env.Code != errcode.Code(tc.code) || h.agt.rows[0].KeyID != "k1" {
					t.Errorf("answer %d %s, key %s, want %s with ada still on k1", rec.Code, env.Code, h.agt.rows[0].KeyID, tc.code)
				}
				if tc.field != "" && (rec.Code != http.StatusBadRequest || len(env.Fields) != 1 || env.Fields[0].Path != tc.field || env.Fields[0].Code != errcode.FieldEnum) {
					t.Errorf("answer %d fields %+v, want 400 with %s enum", rec.Code, env.Fields, tc.field)
				}
				return
			}
			got := decode[IdentityRow](t, rec)
			if rec.Code != http.StatusOK || got.KeyID != "k9" || got.Tag != testTag(2) {
				t.Errorf("answer %d %+v, want 200 on k9 at rev 2", rec.Code, got)
			}
		})
	}
}

// TestCookieWritesNameAnOrigin holds the API to the origins it is built
// with: a write carrying the session cookie with Origin and no
// Sec-Fetch-Site passes only from a listed origin, and a write without
// the cookie passes whatever its fetch headers say.
func TestCookieWritesNameAnOrigin(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		name, origin string
		cookie       bool
		want         int
	}{
		{name: "listed origin", origin: testOrigins()[0], cookie: true, want: http.StatusOK},
		{name: "other origin", origin: "https://other.example", cookie: true, want: http.StatusForbidden},
		{name: "no cookie", origin: "https://other.example", want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := req(t, http.MethodPost, "/api/me/update", "key k1", "test:s-ada", map[string]any{"description": "x"})
			r.Header.Set("Origin", tc.origin)
			if tc.cookie {
				r.Header.Set("Cookie", sessionCookie+"=s")
			}
			if rec := h.serve(r); rec.Code != tc.want {
				t.Errorf("answered %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
		})
	}
}

// Register, revive, a rename and a delegate's label take only an
// identity's own name, so no agent registers a handle or a spaced name. A
// rename passes a handle to the store, which keeps it only as a delegate's
// own (TestProductNoRenameTakesAHandle).
func TestIdentityNamesHaveOneGrammar(t *testing.T) {
	for _, bad := range []string{"a", "Ada", "ada/review", "ada review", "-ada", strings.Repeat("a", 49)} {
		for _, c := range []struct {
			name, path, field string
			body              map[string]any
		}{
			{"register", "/api/register", "name", map[string]any{"name": bad}},
			{"revive", "/api/revive", "name", map[string]any{"name": bad}},
			{"rename", "/api/me/update", "name", map[string]any{"name": bad}},
			{"delegate label", "/api/delegates", "label", map[string]any{"label": bad, "ttl_ms": 600_000}},
		} {
			if c.name == "rename" && bad == "ada/review" {
				continue
			}
			t.Run(c.name+" "+strings.ReplaceAll(bad[:min(len(bad), 8)], "/", "-slash-"), func(t *testing.T) {
				h := newHarness(t)
				rec := h.serve(req(t, http.MethodPost, c.path, "key k1", "test:s-ada", c.body))
				if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeInvalidBody || !hasField(env, c.field, errcode.FieldPattern) {
					t.Errorf("answered %d %+v, want 400 invalid_body naming %s", rec.Code, env, c.field)
				}
				if len(h.agt.regs)+len(h.agt.grants)+len(h.agt.me.sets)+len(h.agt.me.revived) != 0 {
					t.Error("a refused name reached the store")
				}
			})
		}
	}
}

// A register, a take-over, a delegate link's spend or a revive that names
// no Grelot-Session is refused before it reaches the store, so the link
// stays unspent: by_session indexes no empty session, so no later call
// could act as what it would write.
func TestBindingRowsRequireASession(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		path string
		body any
	}{
		{"/api/register", registerBody("fay", "")},
		{"/api/register", map[string]any{"name": "ada", "take_over": true}},
		{"/api/register", registerBody("", "secret")},
		{"/api/revive", map[string]any{"name": "cyd"}},
		{"/api/revive", map[string]any{}},
	} {
		rec := h.serve(req(t, http.MethodPost, c.path, "key k1", "", c.body))
		if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeIdentityHeader || !onlyField(env, fieldSession, errcode.FieldRequired) {
			t.Errorf("%s with no session answered %d %+v, want 400 identity_header_invalid naming only grelot_session", c.path, rec.Code, env)
		}
	}
	if len(h.agt.regs) != 0 || len(h.agt.me.revived) != 0 {
		t.Errorf("a call with no session reached the store: %+v, %+v", h.agt.regs, h.agt.me.revived)
	}
}

// readCounter is a request body that records whether anything read it.
type readCounter struct {
	r    *strings.Reader
	read bool
}

func (b *readCounter) Read(p []byte) (int, error) {
	b.read = true
	return b.r.Read(p)
}

// A wrong identity header of a key's request is refused naming only that
// header, before any identity is looked up and before the body is read.
// A host session id takes 1 to 256 bytes.
func TestIdentityHeadersAreRefusedBeforeLookupAndBody(t *testing.T) {
	long := "test:" + strings.Repeat("a", 256)
	cases := []struct {
		name, method, path string
		headers            map[string][]string
		field              string
		code               errcode.Code
	}{
		{"a session twice", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada", "test:s-bob"}}, fieldSession, errcode.FieldDuplicate},
		{"a session with no provider", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"s-ada"}}, fieldSession, errcode.FieldPattern},
		{"an empty provider", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {":s-ada"}}, fieldSession, errcode.FieldPattern},
		{"an upper-case provider", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"Test:s-ada"}}, fieldSession, errcode.FieldPattern},
		{"an empty session id", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:"}}, fieldSession, errcode.FieldPattern},
		{"a space in the session id", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s ada"}}, fieldSession, errcode.FieldPattern},
		{"a session id one byte too long", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {long + "a"}}, fieldSession, errcode.FieldPattern},
		{"an empty session", http.MethodPost, "/api/register", map[string][]string{wire.HeaderSession: {""}}, fieldSession, errcode.FieldPattern},
		{"a session twice on a register", http.MethodPost, "/api/register", map[string][]string{wire.HeaderSession: {"test:s-new", "test:s-bob"}}, fieldSession, errcode.FieldDuplicate},
		{"an empty session on a revive", http.MethodPost, "/api/revive", map[string][]string{wire.HeaderSession: {""}}, fieldSession, errcode.FieldPattern},
		{"a session twice on a revive", http.MethodPost, "/api/revive", map[string][]string{wire.HeaderSession: {"test:s-cyd", "test:s-bob"}}, fieldSession, errcode.FieldDuplicate},
		{"a session twice on a post", http.MethodPost, "/api/posts", map[string][]string{wire.HeaderSession: {"test:s-ada", "test:s-bob"}}, fieldSession, errcode.FieldDuplicate},
		{"Grelot-As naming a name on a post", http.MethodPost, "/api/posts", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada"}}, fieldAs, errcode.FieldPattern},
		{"Grelot-As twice", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review", "ada/review"}}, fieldAs, errcode.FieldDuplicate},
		{"Grelot-As naming a name", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada"}}, fieldAs, errcode.FieldPattern},
		{"Grelot-As with an empty label", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/"}}, fieldAs, errcode.FieldPattern},
		{"Grelot-As two levels deep", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review/x"}}, fieldAs, errcode.FieldPattern},
		{"Grelot-Self twice", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderSelf: {"true", "true"}}, fieldSelf, errcode.FieldDuplicate},
		{"Grelot-Self not true", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderSelf: {"yes"}}, fieldSelf, errcode.FieldEnum},
		{"Grelot-As beside Grelot-Self", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review"}, wire.HeaderSelf: {"true"}}, fieldAs, errcode.FieldEnum},
		{"Grelot-As on a register", http.MethodPost, "/api/register", map[string][]string{wire.HeaderSession: {"test:s-new"}, wire.HeaderAs: {"ada/review"}}, fieldAs, errcode.FieldEnum},
		{"Grelot-As on a revive", http.MethodPost, "/api/revive", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review"}}, fieldAs, errcode.FieldEnum},
		{"Grelot-As beside Grelot-Self on me", http.MethodGet, "/api/me", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review"}, wire.HeaderSelf: {"true"}}, fieldAs, errcode.FieldEnum},
		{"a session twice in two spellings", http.MethodGet, "/api/inbox", map[string][]string{"Grelot-Session": {"test:s-ada"}, "grelot-session": {"test:s-bob"}}, fieldSession, errcode.FieldDuplicate},
		{"a comma-joined session", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada,test:s-bob"}}, fieldSession, errcode.FieldPattern},
		{"a comma-joined Grelot-As", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {"ada/review, ada/review"}}, fieldAs, errcode.FieldPattern},
		{"a comma-joined Grelot-Self", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderSelf: {"true, true"}}, fieldSelf, errcode.FieldEnum},
		{"an empty Grelot-As", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderAs: {""}}, fieldAs, errcode.FieldPattern},
		{"an empty Grelot-Self", http.MethodGet, "/api/inbox", map[string][]string{wire.HeaderSession: {"test:s-ada"}, wire.HeaderSelf: {""}}, fieldSelf, errcode.FieldEnum},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			r := req(t, c.method, c.path, "key k1", "", nil)
			body := &readCounter{r: strings.NewReader("not json")}
			if c.method == http.MethodPost {
				r = httptest.NewRequestWithContext(t.Context(), c.method, c.path, body)
				r.Header.Set("Principal", "key k1")
				r.Header.Set("Content-Type", "application/json")
			}
			for k, vs := range c.headers {
				for _, v := range vs {
					r.Header.Add(k, v)
				}
			}
			rec := h.serve(r)
			if env := envelope(t, rec); rec.Code != http.StatusBadRequest || env.Code != codeIdentityHeader || !onlyField(env, c.field, c.code) {
				t.Errorf("answered %d %+v, want 400 identity_header_invalid naming only %s %s", rec.Code, env, c.field, c.code)
			}
			if len(h.ids.asked) != 0 || len(h.agt.regs) != 0 || len(h.agt.me.revived) != 0 || body.read {
				t.Errorf("the refused call went on: identity lookups %q, %+v, %+v, body read %v", h.ids.asked, h.agt.regs, h.agt.me.revived, body.read)
			}
		})
	}
	t.Run("accepted", func(t *testing.T) {
		h := newHarness(t)
		for _, c := range []struct {
			name, method, path, session string
			headers                     map[string]string
			body                        any
			want                        int
		}{
			{"a session id at its bound", http.MethodGet, "/api/identities", long, nil, nil, http.StatusOK},
			{"Grelot-Self on a register", http.MethodPost, "/api/register", "test:s-new", map[string]string{wire.HeaderSelf: wire.SelfOn}, registerBody("fay", ""), http.StatusCreated},
			{"Grelot-Self on a revive", http.MethodPost, "/api/revive", "test:s-cyd", map[string]string{wire.HeaderSelf: wire.SelfOn}, map[string]any{}, http.StatusOK},
			{"Grelot-Self on me", http.MethodGet, "/api/me", "test:s-ada", map[string]string{wire.HeaderSelf: wire.SelfOn}, nil, http.StatusOK},
			{"no session on a shared read", http.MethodGet, "/api/identities", "", nil, nil, http.StatusOK},
		} {
			r := req(t, c.method, c.path, "key k1", c.session, c.body)
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			if rec := h.serve(r); rec.Code != c.want {
				t.Errorf("%s answered %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
			}
		}
		if len(h.ids.asked) == 0 || h.ids.asked[0] != long {
			t.Errorf("the lookups asked %q, want the %d-byte session first, intact", h.ids.asked, len(long))
		}
	})
	t.Run("a person's session", func(t *testing.T) {
		h := newHarness(t)
		r := req(t, http.MethodGet, "/api/identities", "session u1", "s-ada", nil)
		r.Header.Add(wire.HeaderAs, "nobody")
		r.Header.Add(wire.HeaderSelf, "yes")
		if rec := h.serve(r); rec.Code != http.StatusOK {
			t.Errorf("a person's read with identity headers answered %d %s, want 200: they are a key's", rec.Code, rec.Body)
		}
	})
}

// Where a session runs reaches the store only as keyed hashes, with
// canonical repos, each repo's checkout once, through each of the three
// rows that take one.
func TestRegisterWhereIsHashedAndCanonical(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef"
	checkout := func(repo string) map[string]any { return map[string]any{"repo": repo, "id": hash, "remote": hash} }
	for name, c := range map[string]struct {
		where any
		field string
		code  errcode.Code
	}{
		"a raw machine id":     {map[string]any{"machine": "4c4c4544-0042-3510-8051-b4c04f4e4d32"}, "where.machine", errcode.FieldMalformed},
		"a raw environment":    {map[string]any{"environment": "host"}, "where.environment", errcode.FieldMalformed},
		"a raw remote":         {map[string]any{"checkouts": []any{map[string]any{"repo": "/workspace/a", "id": hash, "remote": "github.com/o/r"}}}, "where.checkouts[0].remote", errcode.FieldMalformed},
		"a non-canonical repo": {map[string]any{"checkouts": []any{checkout("/workspace//a")}}, "where.checkouts[0].repo", errcode.FieldMalformed},
		"a repo twice":         {map[string]any{"checkouts": []any{checkout("/workspace/a"), checkout("/workspace/a")}}, "where.checkouts[1].repo", errcode.FieldDuplicate},
	} {
		for _, row := range []struct {
			path, session string
			body          map[string]any
		}{
			{"/api/register", "test:s-fay", map[string]any{"name": "fay", "where": c.where}},
			{"/api/revive", "test:s-fay", map[string]any{"where": c.where}},
			{"/api/me/update", "test:s-ada", map[string]any{"where": c.where}},
		} {
			h := newHarness(t)
			rec := h.serve(req(t, http.MethodPost, row.path, "key k1", row.session, row.body))
			if env := envelope(t, rec); env.Code != codeInvalidBody || !hasField(env, c.field, c.code) {
				t.Errorf("%s %s answered %d %+v, want invalid_body naming %s %s", row.path, name, rec.Code, env, c.field, c.code)
			}
			if len(h.agt.regs)+len(h.agt.me.revived)+len(h.agt.me.sets) != 0 {
				t.Errorf("%s %s reached the store", row.path, name)
			}
		}
	}
	h := newHarness(t)
	where := map[string]any{"machine": "dmi:" + hash, "environment": hash, "checkouts": []any{checkout("/workspace/a"), checkout("/workspace/b")}}
	if rec := h.serve(req(t, http.MethodPost, "/api/register", "key k1", "test:s-fay", map[string]any{"name": "fay", "where": where})); rec.Code != http.StatusCreated {
		t.Errorf("a hashed where answered %d %s, want 201", rec.Code, rec.Body)
	}
}
