//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"go/token"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesshttp"
	"github.com/cplieger/grelot/internal/wire"
)

// ownerRows are the rows only the person reads and writes, at their /v1
// paths, beside the agent-or-owner rows agentRows lists.
var ownerRows = []agentRow{
	{"listConversations", http.MethodGet, "/v1/conversations", false},
	{"getConversation", http.MethodGet, "/v1/conversations/{id}", false},
	{"listConversationPosts", http.MethodGet, "/v1/conversations/{id}/posts", false},
	{"markConversationRead", http.MethodPost, "/v1/conversations/{id}/read", false},
	{"getStats", http.MethodGet, "/v1/stats", false},
	{"getSettings", http.MethodGet, "/v1/settings", false},
	{"putSettings", http.MethodPut, "/v1/settings", false},
	{"getSignIn", http.MethodGet, "/v1/sign-in", false},
}

// agentOrOwner are the rows an agent key and the person share, each
// serving an agent key as its identity and the person as @user.
var agentOrOwner = []string{"listAgents", "createPost", "getReceipts", "getHistory", "listReservations", "getAgent"}

// rowNamed is the agent or owner row called name.
func rowNamed(t *testing.T, name string) agentRow {
	t.Helper()
	for _, rows := range [][]agentRow{agentRows, ownerRows} {
		if i := slices.IndexFunc(rows, func(r agentRow) bool { return r.name == name }); i >= 0 {
			return rows[i]
		}
	}
	t.Fatalf("no row %s", name)
	return agentRow{}
}

// person is the owner acting through a signed-in browser or an owner key,
// or, with neither, no credential.
type person struct {
	c *contract
	b *browser
	// hits, when set, records each row the person calls.
	hits  map[string]bool
	key   string
	label string
}

func (c *contract) sessionPerson() *person { return &person{c: c, b: c.owner, label: "session"} }

func (c *contract) ownerKeyPerson(label string) *person {
	return &person{c: c, key: c.mintScoped(label, "owner"), label: "owner key " + label}
}

// send makes one request of row at path, a path of the row's template with
// its query, keyed when the row is, with headers added; it sends no
// Grelot-* header of its own.
func (p *person) send(row, path string, body any, headers map[string]string) *answer {
	t := p.c.t
	t.Helper()
	r := rowNamed(t, row)
	if pp, _, _ := strings.Cut(path, "?"); !templateMatches(r.path, pp) {
		t.Fatalf("%s is not a path of %s %s", path, row, r.path)
	}
	set := map[string]string{}
	if r.keyed {
		set["Idempotency-Key"] = newIdemKey()
	}
	maps.Copy(set, headers)
	if p.hits != nil {
		p.hits[row] = true
	}
	return p.c.send(p.b, p.key, r.method, path, body, set)
}

// call is send checked against the contract, with want the status the case
// expects; an admitted answer carries the server's version and no status
// line, since the person acts as no identity.
func (p *person) call(want int, row, path string, body any) *answer {
	p.c.t.Helper()
	return p.callWith(want, row, path, body, nil)
}

func (p *person) callWith(want int, row, path string, body any, headers map[string]string) *answer {
	t := p.c.t
	t.Helper()
	r := rowNamed(t, row)
	ans := p.send(row, path, body, headers)
	if ans.status != want {
		t.Errorf("%s %s as the %s: status %d, want %d: %s", r.method, path, p.label, ans.status, want, ans.raw)
	}
	p.c.check(r.method, path, row, ans)
	if v := ans.header.Get("Grelot-Version"); v != contractVersion {
		t.Errorf("%s %s as the %s: Grelot-Version %q, want %s", r.method, path, p.label, v, contractVersion)
	}
	if v := ans.header.Get("Grelot-Status"); v != "" {
		t.Errorf("%s %s as the %s: Grelot-Status %q, want none", r.method, path, p.label, v)
	}
	return ans
}

// userPost is a post the person sends: no identity block, no where.
func userPost(to any, subject, body string) map[string]any {
	return map[string]any{"to": to, "subject": subject, "body": body}
}

// ownerSeed is a store the person reads: alpha and gamma on one key, beta
// on another; three path posts, a direct post each way between alpha and
// beta, one from alpha to @user and one of gamma's elsewhere; alpha's grant
// under the repo and beta queued on all of it.
type ownerSeed struct {
	c                                     *contract
	alpha, beta, gamma                    *agent
	session, ownerKey                     *person
	pathThread, otherThread, directThread int64
	userThread, directMessage, userPost   int64
}

func seedOwner(c *contract) *ownerSeed {
	k1, k2 := c.mintKey("machine-1"), c.mintKey("machine-2")
	s := &ownerSeed{
		c: c, alpha: c.agent(k1, sessAlpha, "a"), beta: c.agent(k2, sessBeta, "b"), gamma: c.agent(k1, sessGamma, "a"),
		session: c.sessionPerson(), ownerKey: c.ownerKeyPerson("owner-machine"),
	}
	s.alpha.call(http.StatusCreated, "register", "/v1/register", s.alpha.registerBody("alpha", hourMS, repoPath))
	s.beta.call(http.StatusCreated, "register", "/v1/register", s.beta.registerBody("beta", hourMS, repoPath))
	s.gamma.call(http.StatusCreated, "register", "/v1/register", s.gamma.registerBody("gamma", hourMS, otherPath))
	for _, subject := range []string{"p1", "p2", "p3"} {
		r := s.alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"path": repoPath}, subject, "a body"))
		s.pathThread = num(r.body, "thread")
	}
	r := s.alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"agent": "beta"}, "d1", "a body"))
	s.directThread, s.directMessage = num(r.body, "thread"), num(r.body, "message")
	s.beta.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"agent": "alpha"}, "d2", "a body"))
	r = s.alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"agent": "user"}, "u1", "a body"))
	s.userThread, s.userPost = num(r.body, "thread"), num(r.body, "message")
	r = s.gamma.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"path": otherPath}, "g1", "a body"))
	s.otherThread = num(r.body, "thread")
	s.alpha.call(http.StatusCreated, "reserve", "/v1/reservations", map[string]any{"path": repoPath + "/a", "reason": "a change", "ttl_ms": hourMS})
	s.beta.call(http.StatusCreated, "reserve", "/v1/reservations", map[string]any{"path": repoPath, "reason": "all of it", "ttl_ms": hourMS, "queue": true})
	return s
}

func (s *ownerSeed) people() []*person { return []*person{s.session, s.ownerKey} }

func conversationPath(id int64, rest string) string {
	return "/v1/conversations/" + strconv.FormatInt(id, 10) + rest
}

// pageOf is one walk of a list row: its items in order, and the total
// the first page gave.
type pageOf struct {
	items []map[string]any
	total int64
}

// walkAs reads row page by page with limit from the first page, by
// next_cursor until it is absent, holding each page to the first page's
// total and the walk to it.
func walkAs(t *testing.T, send func(path string) *answer, path string, limit int) pageOf {
	t.Helper()
	var out pageOf
	cursor := ""
	for page := 1; ; page++ {
		p := withQuery(path, "limit", strconv.Itoa(limit))
		if cursor != "" {
			p = withQuery(p, "cursor", cursor)
		}
		r := send(p)
		if r.status != http.StatusOK {
			t.Fatalf("%s page %d: %d %s", path, page, r.status, r.raw)
		}
		total := num(r.body, "total")
		if page == 1 {
			out.total = total
		} else if total != out.total {
			t.Errorf("%s page %d: total %d, want the first page's %d", path, page, total, out.total)
		}
		out.items = append(out.items, r.items()...)
		if cursor = r.str("next_cursor"); cursor == "" {
			break
		}
		if page > 100 {
			t.Fatalf("%s: the walk did not end in 100 pages", path)
		}
	}
	if int64(len(out.items)) != out.total {
		t.Errorf("%s: the walk gave %d items, want the total %d", path, len(out.items), out.total)
	}
	return out
}

// walkPerson walks a list row as p.
func walkPerson(p *person, row, path string, limit int) pageOf {
	p.c.t.Helper()
	return walkAs(p.c.t, func(path string) *answer { return p.call(http.StatusOK, row, path, nil) }, path, limit)
}

// walkAgent walks a list row as a.
func walkAgent(a *agent, row, path string, limit int) pageOf {
	a.c.t.Helper()
	return walkAs(a.c.t, func(path string) *answer { return a.call(http.StatusOK, row, path, nil) }, path, limit)
}

// keyed is each item's member key, in order.
func (p pageOf) keyed(key string) []string {
	out := make([]string, 0, len(p.items))
	for _, it := range p.items {
		out = append(out, fmt.Sprint(it[key]))
	}
	return out
}

// item is the walk's item whose key is value, nil when none is.
func (p pageOf) item(key, value string) map[string]any {
	for _, it := range p.items {
		if fmt.Sprint(it[key]) == value {
			return it
		}
	}
	return nil
}

// ownerScenario is the owner rows' and the person's side of the shared
// rows, each step calling its row at least once; it runs as a session and
// as an owner key.
var ownerScenario = []struct {
	run  func(*ownerSeed, *person)
	row  string
	what string
}{
	{row: "listConversations", what: "every conversation, filtered by kind, and a kind it does not know", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		all := walkPerson(p, "listConversations", "/v1/conversations", 1)
		ids := slices.Sorted(slices.Values(all.keyed("id")))
		want := slices.Sorted(slices.Values([]string{fmt.Sprint(s.pathThread), fmt.Sprint(s.otherThread), fmt.Sprint(s.directThread), fmt.Sprint(s.userThread)}))
		if !slices.Equal(ids, want) {
			t.Errorf("conversations %v, want the two path threads, the direct one and @user's %v", ids, want)
		}
		for _, it := range all.items {
			if _, ok := it["title"]; ok {
				t.Errorf("conversation %v carries title, a name the client words from kind, path or agents", it)
			}
		}
		if d := all.item("id", fmt.Sprint(s.directThread)); d["kind"] != "direct" || d["path"] != nil || !slices.Equal(strs(d["agents"]), []string{"alpha", "beta"}) {
			t.Errorf("the direct thread: %v, want kind direct, no path and agents [alpha beta]", d)
		}
		if u := all.item("id", fmt.Sprint(s.userThread)); num(u, "unread") != 1 || num(obj(u, "last"), "id") != s.userPost {
			t.Errorf("the @user thread: %v, want one unread and its last post %d", u, s.userPost)
		}
		if direct := walkPerson(p, "listConversations", "/v1/conversations?kind=direct", 50); direct.total != 2 {
			t.Errorf("kind=direct: total %d, want the two direct threads", direct.total)
		}
		threads := walkPerson(p, "listConversations", "/v1/conversations?kind=threads", 50)
		r := p.call(http.StatusOK, "listConversations", "/v1/conversations?kind=direct&limit=1", nil)
		if c := obj(r.body, "counts"); num(c, "direct") != 2 || num(c, "threads") != threads.total || all.total != num(c, "threads")+num(c, "direct") {
			t.Errorf("counts %v on a direct page, want each filter's total whatever the query (threads %d, direct 2, all %d)", c, threads.total, all.total)
		}
		r = p.call(http.StatusBadRequest, "listConversations", "/v1/conversations?kind=bogus", nil)
		if !hasAllowed(r, "kind", []string{"all", "threads", "direct"}) {
			t.Errorf("kind=bogus: %s, want invalid with {kind, one_of, allowed [all threads direct]}", r.raw)
		}
	}},
	{row: "getConversation", what: "the path thread, the direct thread and a thread nobody posted to", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		r := p.call(http.StatusOK, "getConversation", conversationPath(s.pathThread, ""), nil)
		if r.str("kind") != "path" || r.str("path") != repoPath || !slices.Equal(slices.Sorted(slices.Values(strs(r.body["followers"]))), []string{"alpha", "beta"}) {
			t.Errorf("the path thread: %s, want kind path, path %s and followers alpha and beta", r.raw, repoPath)
		}
		if _, ok := r.body["title"]; ok || r.body["agents"] != nil {
			t.Errorf("the path thread: %s, want no title and no agents", r.raw)
		}
		for _, k := range []string{"posts", "reservations", "cards", "thread", "next"} {
			if _, ok := r.body[k]; ok {
				t.Errorf("the path thread carries %s, which another row answers: %s", k, r.raw)
			}
		}
		r = p.call(http.StatusOK, "getConversation", conversationPath(s.directThread, ""), nil)
		if got := slices.Sorted(slices.Values(strs(r.body["remaining"]))); !slices.Equal(got, []string{"alpha", "beta"}) {
			t.Errorf("the direct thread: remaining %v, want alpha and beta: %s", got, r.raw)
		}
		if _, ok := r.body["title"]; ok || r.str("kind") != "direct" || r.body["path"] != nil || !slices.Equal(strs(r.body["agents"]), []string{"alpha", "beta"}) {
			t.Errorf("the direct thread: %s, want kind direct, no title, no path and agents [alpha beta]", r.raw)
		}
		r = p.call(http.StatusNotFound, "getConversation", conversationPath(999999, ""), nil)
		if r.str("code") != "not_found" || r.str("reason") != "conversation" {
			t.Errorf("an unknown thread: %s, want not_found with reason conversation", r.raw)
		}
		r = p.call(http.StatusBadRequest, "getConversation", conversationPath(0, ""), nil)
		if !hasField(r, "id", "out_of_range") {
			t.Errorf("thread 0: %s, want invalid with {id, out_of_range}", r.raw)
		}
	}},
	{row: "listConversationPosts", what: "the path thread's posts, page by page back in time", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		path := conversationPath(s.pathThread, "/posts")
		w := walkPerson(p, "listConversationPosts", path, 2)
		subjects := w.keyed("subject")
		for _, want := range []string{"p1", "p2", "p3"} {
			if !slices.Contains(subjects, want) {
				t.Errorf("the path thread's posts %v lack %s", subjects, want)
			}
		}
		if got := w.keyed("id"); len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(got) {
			t.Errorf("the walk gave a post twice: ids %v", got)
		}
		checkBackInTime(t, w, 2)
		if r := p.call(http.StatusNotFound, "listConversationPosts", conversationPath(999999, "/posts"), nil); r.str("reason") != "conversation" {
			t.Errorf("an unknown thread's posts: %s, want not_found with reason conversation", r.raw)
		}
		if r := p.call(http.StatusBadRequest, "listConversationPosts", withQuery(path, "limit", "0"), nil); !hasLimitRange(r) {
			t.Errorf("limit 0: %s, want invalid with {limit, out_of_range, 1, 200}", r.raw)
		}
	}},
	{row: "markConversationRead", what: "the @user thread read up to its last post, and a mark naming no post", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		path := conversationPath(s.userThread, "/read")
		if r := p.call(http.StatusBadRequest, "markConversationRead", path, map[string]any{}); !hasField(r, "up_to", "required") {
			t.Errorf("a mark with no up_to: %s, want invalid with {up_to, required}", r.raw)
		}
		p.call(http.StatusOK, "markConversationRead", path, map[string]any{"up_to": s.userPost})
		all := walkPerson(p, "listConversations", "/v1/conversations", 50)
		if u := all.item("id", fmt.Sprint(s.userThread)); num(u, "unread") != 0 {
			t.Errorf("the @user thread after the mark: %v, want no unread", u)
		}
	}},
	{row: "getReceipts", what: "a direct post's receipts, every recipient's relation unknown", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		r := p.call(http.StatusOK, "getReceipts", fmt.Sprintf("/v1/messages/%d/receipts", s.directMessage), nil)
		rs, _ := r.body["recipients"].([]any)
		if len(rs) != 1 {
			t.Fatalf("the direct post's receipts: %s, want beta's one", r.raw)
		}
		if rc, _ := rs[0].(map[string]any); rc["name"] != "beta" || rc["relation"] != "unknown" {
			t.Errorf("the direct post's receipt: %v, want beta with relation unknown", rc)
		}
		if r := p.call(http.StatusNotFound, "getReceipts", "/v1/messages/999999/receipts", nil); r.str("reason") != "message" {
			t.Errorf("an unknown message's receipts: %s, want not_found with reason message", r.raw)
		}
	}},
	{row: "createPost", what: "a post as @user to an agent, a path and announce", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		for _, to := range []any{map[string]any{"agent": "alpha"}, map[string]any{"path": repoPath}, map[string]any{"announce": true}} {
			r := p.call(http.StatusCreated, "createPost", "/v1/posts", userPost(to, "from the person", "a body"))
			rc := obj(r.body, "recipients")
			if _, ok := r.body["identity"]; ok || len(strs(r.body["notices"])) != 0 || num(rc, "same_environment") != 0 || num(rc, "other") != num(rc, "total") {
				t.Errorf("a post as @user to %v: %s, want no identity, no notices, same_environment 0 and other equal to total", to, r.raw)
			}
		}
		if r := p.call(http.StatusBadRequest, "createPost", "/v1/posts", userPost(map[string]any{"agent": "alpha"}, "", "a body")); !hasField(r, "subject", "required") {
			t.Errorf("an empty subject: %s, want invalid with {subject, required}", r.raw)
		}
	}},
	{row: "listAgents", what: "every live agent, none related to the person", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		w := walkPerson(p, "listAgents", "/v1/agents", 2)
		if got := w.keyed("name"); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) {
			t.Errorf("agents %v, want alpha, beta and gamma by name", got)
		}
		for _, it := range w.items {
			if it["relation"] != "unknown" {
				t.Errorf("%v: relation %v, want unknown for the person", it["name"], it["relation"])
			}
		}
		if r := p.call(http.StatusBadRequest, "listAgents", "/v1/agents?here=1", nil); !hasField(r, "here", "agent_only") {
			t.Errorf("here=1 from the person: %s, want invalid with {here, agent_only}", r.raw)
		}
	}},
	{row: "getAgent", what: "one agent, @user and a name nobody holds", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		r := p.call(http.StatusOK, "getAgent", "/v1/agents/alpha", nil)
		if r.str("name") != "alpha" || r.str("relation") != "unknown" || r.str("state") != "live" {
			t.Errorf("alpha: %s, want the live alpha with relation unknown", r.raw)
		}
		for _, name := range []string{"user", "nobody"} {
			if r := p.call(http.StatusNotFound, "getAgent", "/v1/agents/"+name, nil); r.str("reason") != "agent" {
				t.Errorf("/v1/agents/%s: %s, want not_found with reason agent", name, r.raw)
			}
		}
	}},
	{row: "getHistory", what: "alpha's history, and the agent's own filters refused", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		w := walkPerson(p, "getHistory", "/v1/history?from=alpha", 2)
		subjects := w.keyed("subject")
		for _, want := range []string{"p1", "p2", "p3", "d1", "d2", "u1"} {
			if !slices.Contains(subjects, want) {
				t.Errorf("alpha's history %v lacks %s, which alpha sent or received", subjects, want)
			}
		}
		if slices.Contains(subjects, "g1") {
			t.Errorf("alpha's history %v holds gamma's g1, which alpha neither sent nor received", subjects)
		}
		for _, subject := range []string{"p1", "d1", "d2", "u1"} {
			if it := w.item("subject", subject); it != nil && (obj(it, "conversation") == nil || it["from_kind"] == nil || obj(it, "read") == nil) {
				t.Errorf("history entry %s: %v, want its conversation, from_kind and read", subject, it)
			}
		}
		checkBackInTime(t, w, 2)
		if r := p.call(http.StatusBadRequest, "getHistory", "/v1/history", nil); !hasField(r, "from", "required") {
			t.Errorf("a history with no from: %s, want invalid with {from, required}", r.raw)
		}
		for field, q := range map[string]string{"with": "from=alpha&with=beta", "last_read": "from=alpha&last_read=1", "from": "from=@me"} {
			if r := p.call(http.StatusBadRequest, "getHistory", "/v1/history?"+q, nil); !hasField(r, field, "agent_only") {
				t.Errorf("history ?%s from the person: %s, want invalid with {%s, agent_only}", q, r.raw, field)
			}
		}
		if r := p.call(http.StatusNotFound, "getHistory", "/v1/history?from=nobody", nil); r.str("reason") != "agent" {
			t.Errorf("a history from nobody: %s, want not_found with reason agent", r.raw)
		}
	}},
	{row: "listReservations", what: "every grant and queue entry, by holder, none related to the person", run: func(s *ownerSeed, p *person) {
		t := s.c.t
		w := walkPerson(p, "listReservations", "/v1/reservations", 1)
		if len(w.items) != 2 {
			t.Fatalf("reservations %v, want alpha's grant and beta's queue entry", w.items)
		}
		for _, it := range w.items {
			if it["relation"] != "unknown" {
				t.Errorf("reservation %v: relation %v, want unknown", it["id"], it["relation"])
			}
			_, placed := it["place"]
			switch it["state"] {
			case "held":
				if placed {
					t.Errorf("the grant %v carries a place", it["id"])
				}
			case "queued":
				if num(it, "place") != 1 {
					t.Errorf("the queue entry %v: place %v, want 1", it["id"], it["place"])
				}
			}
		}
		if got := walkPerson(p, "listReservations", "/v1/reservations?holder=alpha", 50).keyed("holder"); !slices.Equal(got, []string{"alpha"}) {
			t.Errorf("holder=alpha: holders %v, want alpha's grant alone", got)
		}
		if got := walkPerson(p, "listReservations", "/v1/reservations?holder=nobody", 50); got.total != 0 || len(got.items) != 0 {
			t.Errorf("holder=nobody: %v, want an empty list", got)
		}
	}},
	{row: "getStats", what: "the statistics of the last 6 hours, and a range it does not know", run: func(s *ownerSeed, p *person) {
		p.call(http.StatusOK, "getStats", "/v1/stats?range=6h", nil)
		if r := p.call(http.StatusBadRequest, "getStats", "/v1/stats?range=5h", nil); !hasAllowed(r, "range", []string{"6h", "24h", "72h"}) {
			s.c.t.Errorf("range=5h: %s, want invalid with {range, one_of, allowed [6h 24h 72h]}", r.raw)
		}
	}},
	{row: "getSettings", what: "the stored settings", run: func(s *ownerSeed, p *person) {
		if r := p.call(http.StatusOK, "getSettings", "/v1/settings", nil); num(r.body, "revision") < 0 {
			s.c.t.Errorf("the settings: %s, want a revision", r.raw)
		}
	}},
	{row: "putSettings", what: "the retention moved at the stored revision", run: func(s *ownerSeed, p *person) {
		cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
		retention := 5 * hourMS
		if num(cur.body, "retention_ms") == retention {
			retention = 6 * hourMS
		}
		body := map[string]any{"revision": num(cur.body, "revision"), "retention_ms": retention, "methods": cur.body["methods"]}
		if r := p.call(http.StatusOK, "putSettings", "/v1/settings", body); num(r.body, "retention_ms") != retention || num(r.body, "revision") != num(cur.body, "revision")+1 {
			s.c.t.Errorf("a retention save: %s, want retention_ms %d and the next revision", r.raw, retention)
		}
	}},
	{row: "getSignIn", what: "the sign-in page's facts, with no credential too", run: func(s *ownerSeed, p *person) {
		for _, who := range []*person{p, {c: s.c, label: "no credential"}} {
			if r := who.call(http.StatusOK, "getSignIn", "/v1/sign-in", nil); r.body["oidc_label"] == nil {
				s.c.t.Errorf("the sign-in facts as the %s: %s, want oidc_label", who.label, r.raw)
			}
		}
	}},
}

// strs is a JSON array of strings, nil when v is not one.
func strs(v any) []string {
	l, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		out = append(out, fmt.Sprint(e))
	}
	return out
}

// hasAllowed reports whether r refuses field with one_of and exactly
// allowed.
func hasAllowed(r *answer, field string, allowed []string) bool {
	fields, _ := r.body["fields"].([]any)
	return r.str("code") == "invalid" && slices.ContainsFunc(fields, func(v any) bool {
		f, _ := v.(map[string]any)
		return f["field"] == field && f["code"] == "one_of" && slices.Equal(strs(f["allowed"]), allowed)
	})
}

// checkBackInTime holds a walk of pages of size to a history's order: each page
// oldest first, each page older than the one before.
func checkBackInTime(t *testing.T, w pageOf, size int) {
	t.Helper()
	ids := make([]int64, 0, len(w.items))
	for _, it := range w.items {
		ids = append(ids, num(it, "id"))
		if ids[len(ids)-1] < 0 {
			ids[len(ids)-1] = num(it, "message")
		}
	}
	for start := 0; start < len(ids); start += size {
		page := ids[start:min(start+size, len(ids))]
		if !slices.IsSorted(page) {
			t.Errorf("page %v is not oldest first", page)
		}
		if start > 0 && page[len(page)-1] >= ids[start-size] {
			t.Errorf("page %v is not older than the page before, %v", page, ids[start-size:start])
		}
	}
}

func TestContract_ownerRowsMatchTheDocument(t *testing.T) {
	for _, who := range []string{"session", "owner key"} {
		t.Run(strings.ReplaceAll(who, " ", "_"), func(t *testing.T) {
			s := seedOwner(newContract(t))
			p := s.session
			if who == "owner key" {
				p = s.ownerKey
			}
			runOwnerScenario(s, p)
		})
	}
}

// A conversation's last.preview is its body's first line, at most 200
// characters with no mark added; truncated says the line went on.
func TestConversationList_previewIsTheFirstLineCutAt200(t *testing.T) {
	c := newContract(t)
	k := c.mintKey("machine-1")
	alpha, beta := c.agent(k, sessAlpha, "a"), c.agent(k, sessBeta, "a")
	alpha.call(http.StatusCreated, "register", "/v1/register", alpha.registerBody("alpha", hourMS, repoPath))
	beta.call(http.StatusCreated, "register", "/v1/register", beta.registerBody("beta", hourMS, repoPath))
	long := alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"agent": "beta"}, "long", strings.Repeat("é", 250)))
	exact := alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"path": repoPath}, "exact", strings.Repeat("x", 200)))
	for _, p := range []*person{c.sessionPerson(), c.ownerKeyPerson("owner-machine")} {
		c.sub(t, strings.ReplaceAll(p.label, " ", "_"), func(t *testing.T) {
			all := walkPerson(p, "listConversations", "/v1/conversations", 50)
			for _, tc := range []struct {
				thread    int64
				preview   string
				truncated any
			}{
				{num(long.body, "thread"), strings.Repeat("é", 200), true},
				{num(exact.body, "thread"), strings.Repeat("x", 200), nil},
			} {
				last := obj(all.item("id", fmt.Sprint(tc.thread)), "last")
				if last["preview"] != tc.preview || last["truncated"] != tc.truncated {
					t.Errorf("thread %d's last: %v, want preview %q and truncated %v", tc.thread, last, tc.preview, tc.truncated)
				}
			}
		})
	}
}

// A post as @user answers notices as an empty array, sent and re-sent,
// where an agent's post would carry one: to a dormant agent, to a path
// opening with a name nobody holds, and a direct subject sent twice.
func TestUserPost_answersNoNotices(t *testing.T) {
	c := newContract(t)
	s := seedShared(c)
	for _, p := range s.people() {
		c.sub(t, strings.ReplaceAll(p.label, " ", "_"), func(t *testing.T) {
			subject := "twice from the " + p.label
			p.call(http.StatusCreated, "createPost", "/v1/posts", userPost(map[string]any{"agent": "alpha"}, subject, "a body"))
			again := map[string]string{"Idempotency-Key": newIdemKey()}
			cases := []struct {
				what    string
				body    map[string]any
				headers map[string]string
			}{
				{"to the dormant sleepy", userPost(map[string]any{"agent": "sleepy"}, "to sleepy", "a body"), nil},
				{"to a path opening with @nobody", userPost(map[string]any{"path": repoPath}, "to nobody", "@nobody look at this"), nil},
				{"the subject alpha got, to beta", userPost(map[string]any{"agent": "beta"}, subject, "a body"), again},
				{"the same post re-sent", userPost(map[string]any{"agent": "beta"}, subject, "a body"), again},
			}
			for _, tc := range cases {
				r := p.callWith(http.StatusCreated, "createPost", "/v1/posts", tc.body, tc.headers)
				if n, ok := r.body["notices"].([]any); !ok || len(n) != 0 {
					t.Errorf("%s: %s, want notices []", tc.what, r.raw)
				}
			}
		})
	}
}

// A post whose to names no target, or more than one, answers the store's
// one refusal, {to, one_of}, to an agent key, a session and an owner key.
func TestPost_aTargetOtherThanOneIsTheStoresRefusal(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	const sentence = "a post goes to exactly one target: announce, a path or '@name'"
	targets := map[string]map[string]any{
		"none":              {},
		"announce and path": {"announce": true, "path": repoPath},
		"path and agent":    {"path": repoPath, "agent": "beta"},
		"all three":         {"announce": true, "path": repoPath, "agent": "beta"},
	}
	refused := func(who, what string, r *answer) {
		if !hasAllowed(r, "to", []string{"announce", "path", "agent"}) || r.str("error") != sentence {
			t.Errorf("%s, to %s: %s, want invalid with {to, one_of, allowed [announce path agent]} and the store's sentence", who, what, r.raw)
		}
	}
	for what, to := range targets {
		refused("alpha", what, s.alpha.call(http.StatusBadRequest, "createPost", "/v1/posts", postBody(to, "one target", "a body")))
		for _, p := range s.people() {
			refused(p.label, what, p.call(http.StatusBadRequest, "createPost", "/v1/posts", userPost(to, "one target", "a body")))
		}
	}
}

// runOwnerScenario runs ownerScenario as p, failing a step that never
// calls its row.
func runOwnerScenario(s *ownerSeed, p *person) {
	p.hits = map[string]bool{}
	defer func() { p.hits = nil }()
	for _, step := range ownerScenario {
		clear(p.hits)
		step.run(s, p)
		if !p.hits[step.row] {
			s.c.t.Errorf("the %s step (%s) never called its row", step.row, step.what)
		}
	}
}

// access's routes serve under /v1/auth, nothing of theirs stays under
// /api, and their answers hold to the document like any row's.
func TestAccessRoutesServeUnderV1Auth(t *testing.T) {
	if wire.AuthPrefix != "/v1/auth" || wire.OIDCPrefix != "/v1/auth/oidc" {
		t.Errorf("access is mounted at %s and %s, want /v1/auth and /v1/auth/oidc", wire.AuthPrefix, wire.OIDCPrefix)
	}
	c := newContract(t)
	state := ""
	for _, rt := range c.au.Routes() {
		if !strings.HasPrefix(rt.Path, "/v1/auth/") {
			t.Errorf("%s is served at %s, outside /v1/auth", rt.Name, rt.Path)
		}
		if rt.Method == http.MethodGet && rt.Path == "/v1/auth/state" {
			state = rt.Name
		}
	}
	if state == "" {
		t.Fatal("access serves no GET /v1/auth/state")
	}
	r := c.send(nil, "", http.MethodGet, "/v1/auth/state", nil, nil)
	if r.status != http.StatusOK {
		t.Errorf("GET /v1/auth/state with no credential: %d %s, want 200", r.status, r.raw)
	}
	c.check(http.MethodGet, "/v1/auth/state", state, r)
	if r := c.send(nil, "", http.MethodGet, "/api/auth/state", nil, nil); r.status != http.StatusNotFound {
		t.Errorf("GET /api/auth/state: %d %s, want 404", r.status, r.raw)
	}
}

// Under /api only the event stream serves: each path the web UI's routes
// and access's sign-in answered there before /v1 reaches the web UI like
// any unknown address, for a session and an owner key alike.
func TestOnlyTheStreamServesUnderAPI(t *testing.T) {
	c := newContract(t)
	gone := []struct{ method, path string }{
		{http.MethodGet, "/api/conversations"},
		{http.MethodGet, "/api/conversations/1"},
		{http.MethodPost, "/api/conversations/1/read"},
		{http.MethodGet, "/api/messages/1/receipts"},
		{http.MethodPost, "/api/posts"},
		{http.MethodGet, "/api/agents"},
		{http.MethodGet, "/api/agents/alpha"},
		{http.MethodGet, "/api/agents/alpha/history"},
		{http.MethodGet, "/api/stats"},
		{http.MethodGet, "/api/settings"},
		{http.MethodPut, "/api/settings"},
		{http.MethodGet, "/api/sign-in"},
		{http.MethodGet, "/api/auth/state"},
		{http.MethodGet, "/api/auth/me"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/nowhere"},
	}
	for _, p := range []*person{c.sessionPerson(), c.ownerKeyPerson("owner-machine")} {
		for _, g := range gone {
			r := c.send(p.b, p.key, g.method, g.path, nil, nil)
			status, allow := http.StatusNotFound, ""
			if g.method != http.MethodGet {
				status, allow = http.StatusMethodNotAllowed, "GET, HEAD"
			}
			if r.status != status || r.body != nil || r.header.Get("Allow") != allow ||
				!strings.Contains(r.header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Errorf("%s: %s %s: %d Allow %q %s, want the web UI's %d", p.label, g.method, g.path, r.status, r.header.Get("Allow"), r.raw, status)
			}
		}
	}
	r := c.send(c.owner, "", http.MethodGet, "/api/events", nil, nil)
	if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/event-stream") {
		t.Errorf("GET /api/events: %d %q, want the event stream", r.status, r.header.Get("Content-Type"))
	}
}

// Every access route is an operation of the document under its own name,
// typed where access exports its types and marked undescribed where it
// does not.
func TestOpenAPICoversAccessRoutes(t *testing.T) {
	raw, err := os.ReadFile(contractDoc)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Undescribed bool   `json:"x-grelot-undescribed"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	c := newContract(t)
	for _, rt := range c.au.Routes() {
		op, ok := doc.Paths[rt.Path][strings.ToLower(rt.Method)]
		if !ok || op.OperationID != rt.Name {
			t.Errorf("%s has no operation %s %s for %s (found %q)", contractDoc, rt.Method, rt.Path, rt.Name, op.OperationID)
			continue
		}
		if want := undescribed(&rt.Descriptor); op.Undescribed != want {
			t.Errorf("%s: x-grelot-undescribed %v, want %v (request %v, query %v, response %v, path %s)", rt.Name, op.Undescribed, want, rt.Request, rt.Query, rt.Response, rt.Path)
		}
	}
}

// undescribed reports whether access leaves out a type the operation
// needs: one a package outside access cannot name, the body of a route
// that reads one (it can refuse a body as too large) with no Request, or
// a path value, for which a descriptor carries no type.
func undescribed(d *accesshttp.Descriptor) bool {
	body := slices.Contains(d.Codes, access.CodeBodyTooLarge)
	return !exported(d.Request) || !exported(d.Query) || !exported(d.Response) ||
		(body && d.Request == nil) || strings.Contains(d.Path, "{")
}

// exported reports whether a package outside access can name t, or there
// is no t to name.
func exported(t reflect.Type) bool {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice) {
		t = t.Elem()
	}
	return t == nil || t.Name() == "" || token.IsExported(t.Name())
}

// Every row binds at its published path: the agent and shared rows of
// agentRows, the owner rows of ownerRows and the event stream, and no
// other.
func TestRoutesAreTheDesignedRows(t *testing.T) {
	want := map[string]agentRow{"events": {"events", http.MethodGet, "/api/events", false}}
	for _, rows := range [][]agentRow{agentRows, ownerRows} {
		for _, r := range rows {
			want[r.name] = r
		}
	}
	got := map[string]bool{}
	for _, r := range wire.Routes {
		got[r.Name] = true
		w, ok := want[r.Name]
		switch {
		case !ok:
			t.Errorf("row %s (%s %s) is not a published row", r.Name, r.Method, r.Path)
		case r.Method != w.method || r.Path != w.path || r.Keyed != w.keyed:
			t.Errorf("row %s is %s %s keyed %v, want %s %s keyed %v", r.Name, r.Method, r.Path, r.Keyed, w.method, w.path, w.keyed)
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("no wire.Routes row is named %s", name)
		}
	}
}
