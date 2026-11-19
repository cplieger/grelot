//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"
)

// asJSON is v encoded, its object keys in order, so two decoded answers
// compare by their JSON.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// sub runs f as a subtest of c's test, with c failing into it.
func (c *contract) sub(t *testing.T, name string, f func(t *testing.T)) {
	t.Run(name, func(t *testing.T) {
		parent := c.t
		c.t = t
		defer func() { c.t = parent }()
		f(t)
	})
}

// The session and an owner key read one seeded store and get the same
// answers, headers included, every page walked to its end; their writes
// answer the same shape and change the store alike.
func TestSessionAndOwnerKeyAgree(t *testing.T) {
	c := newContractWith(t, contractOptions{frozen: true})
	s := seedOwner(c)
	reads := []struct {
		row, path string
		paged     bool
	}{
		{"listConversations", "/v1/conversations", true},
		{"getConversation", conversationPath(s.pathThread, ""), false},
		{"getConversation", conversationPath(s.directThread, ""), false},
		{"listConversationPosts", conversationPath(s.pathThread, "/posts"), true},
		{"getStats", "/v1/stats?range=6h", false},
		{"getSettings", "/v1/settings", false},
		{"getReceipts", fmt.Sprintf("/v1/messages/%d/receipts", s.directMessage), false},
		{"listAgents", "/v1/agents?all=1", true},
		{"getAgent", "/v1/agents/alpha", false},
		{"getHistory", "/v1/history?from=alpha", true},
		{"listReservations", "/v1/reservations", true},
	}
	for _, rd := range reads {
		c.sub(t, rd.row+" "+rd.path, func(t *testing.T) {
			if rd.paged {
				a, b := walkPerson(s.session, rd.row, rd.path, 2), walkPerson(s.ownerKey, rd.row, rd.path, 2)
				if a.total != b.total || asJSON(t, a.items) != asJSON(t, b.items) {
					t.Errorf("the session's walk (total %d) %s\ndiffers from the owner key's (total %d) %s", a.total, asJSON(t, a.items), b.total, asJSON(t, b.items))
				}
				return
			}
			a, b := s.session.call(http.StatusOK, rd.row, rd.path, nil), s.ownerKey.call(http.StatusOK, rd.row, rd.path, nil)
			if !bytes.Equal(a.raw, b.raw) {
				t.Errorf("the session's answer %s\ndiffers from the owner key's %s", a.raw, b.raw)
			}
		})
	}
	c.sub(t, "createPost", func(t *testing.T) {
		var answers []map[string]any
		for _, p := range s.people() {
			r := p.call(http.StatusCreated, "createPost", "/v1/posts", userPost(map[string]any{"agent": "alpha"}, "from "+p.label, "a body"))
			answers = append(answers, r.body)
		}
		keys := func(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }
		if !slices.Equal(keys(answers[0]), keys(answers[1])) || asJSON(t, answers[0]["recipients"]) != asJSON(t, answers[1]["recipients"]) {
			t.Errorf("the session's post answered %v, the owner key's %v: want one shape and one count of recipients", answers[0], answers[1])
		}
		posts := walkPerson(s.session, "listConversationPosts", conversationPath(s.userThread, "/posts"), 50)
		for _, p := range s.people() {
			if it := posts.item("subject", "from "+p.label); it == nil || it["from"] != "user" || it["from_kind"] != "user" {
				t.Errorf("the %s's post on the @user thread: %v, want it from user, from_kind user", p.label, it)
			}
		}
	})
	c.sub(t, "markConversationRead", func(t *testing.T) {
		var answers []string
		for _, p := range s.people() {
			r := p.call(http.StatusOK, "markConversationRead", conversationPath(s.userThread, "/read"), map[string]any{"up_to": s.userPost})
			answers = append(answers, asJSON(t, slices.Sorted(maps.Keys(r.body))))
		}
		if answers[0] != answers[1] {
			t.Errorf("the marks answered %s and %s, want one shape", answers[0], answers[1])
		}
	})
	c.sub(t, "putSettings", func(t *testing.T) {
		for i, p := range s.people() {
			cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
			retention := int64(5+i) * hourMS
			body := map[string]any{"revision": num(cur.body, "revision"), "retention_ms": retention, "methods": cur.body["methods"]}
			p.call(http.StatusOK, "putSettings", "/v1/settings", body)
			if got := s.session.call(http.StatusOK, "getSettings", "/v1/settings", nil); num(got.body, "retention_ms") != retention || num(got.body, "revision") != num(cur.body, "revision")+1 {
				t.Errorf("after the %s's save: %s, want retention_ms %d at the next revision", p.label, got.raw, retention)
			}
		}
	})
}

// A message's receipts serve the person every recipient whatever Grelot-* headers come
// with the request, and an agent key as its identity alone.
func TestGetReceipts_servesEachPrincipalItsOwnAnswer(t *testing.T) {
	s := seedOwner(newContract(t))
	path := fmt.Sprintf("/v1/messages/%d/receipts", s.directMessage)
	plain := s.session.call(http.StatusOK, "getReceipts", path, nil)
	if rs, _ := plain.body["recipients"].([]any); len(rs) != 1 {
		t.Errorf("the session with no Grelot-* header: %s, want beta's receipt", plain.raw)
	}
	headed := s.ownerKey.callWith(http.StatusOK, "getReceipts", path, nil, map[string]string{"Grelot-Session": sessAlpha, "Grelot-Version": "v0.9.0"})
	if !bytes.Equal(headed.raw, plain.raw) {
		t.Errorf("the owner key sending Grelot-Session and Grelot-Version v0.9.0: %s, want the session's %s", headed.raw, plain.raw)
	}
	if r := s.gamma.call(http.StatusForbidden, "getReceipts", path, nil); r.str("code") != "forbidden" {
		t.Errorf("an agent key as a third identity: %s, want forbidden", r.raw)
	}
	if r := s.alpha.callWith(http.StatusBadRequest, "getReceipts", path, nil, map[string]string{"Grelot-Session": ""}); r.str("code") != "invalid" {
		t.Errorf("an agent key with no Grelot-Session: %s, want invalid", r.raw)
	}
	if r := s.alpha.call(http.StatusOK, "getReceipts", path, nil); r.items() != nil || r.body["recipients"] == nil {
		t.Errorf("the sender's receipts: %s, want its recipients", r.raw)
	}
}

// The reservations list answers an agent key the entries the person reads, each related
// to its identity, with the queued entry's place.
func TestListReservations_anAgentKeyReadsTheSameEntriesRelated(t *testing.T) {
	s := seedOwner(newContract(t))
	owner := walkPerson(s.session, "listReservations", "/v1/reservations", 50)
	agent := walkAgent(s.gamma, "listReservations", "/v1/reservations", 50)
	if got, want := agent.keyed("id"), owner.keyed("id"); !slices.Equal(got, want) {
		t.Errorf("gamma's reservations %v, want the person's %v", got, want)
	}
	for _, it := range agent.items {
		if rel, _ := it["relation"].(string); rel == "" || rel == "unknown" {
			t.Errorf("reservation %v as gamma: relation %q, want its holder's relation to gamma", it["id"], rel)
		}
		if it["state"] == "queued" && num(it, "place") != 1 {
			t.Errorf("the queue entry as gamma: place %v, want 1", it["place"])
		}
	}
}

// A post from the person is @user's: the post shows as the user's, takes
// no identity's post bucket, and every member only an identity sends is
// refused with nothing stored; an agent key's post is its identity's.
func TestCreatePost_thePersonPostsAsUser(t *testing.T) {
	c := newContractWith(t, contractOptions{frozen: true})
	s := seedOwner(c)
	view := func() string {
		return string(s.session.call(http.StatusOK, "listConversations", "/v1/conversations", nil).raw) +
			string(s.session.call(http.StatusOK, "listConversationPosts", conversationPath(s.userThread, "/posts"), nil).raw)
	}
	agentOnly := map[string]any{
		"identity":    map[string]any{"name": "no change", "description": "no change", "paths": []string{"no change"}},
		"where":       s.alpha.where(),
		"notify_read": "all",
		"by_ms":       hourMS,
	}
	for _, p := range s.people() {
		c.sub(t, p.label, func(t *testing.T) {
			r := p.call(http.StatusCreated, "createPost", "/v1/posts", userPost(map[string]any{"agent": "alpha"}, "as user", "a body"))
			posts := walkPerson(s.session, "listConversationPosts", conversationPath(num(r.body, "thread"), "/posts"), 50)
			if it := posts.item("id", fmt.Sprint(num(r.body, "message"))); it == nil || it["from_kind"] != "user" {
				t.Errorf("the post in its conversation's posts: %v, want from_kind user", it)
			}
			for i := range 31 {
				if r := p.send("createPost", "/v1/posts", userPost(map[string]any{"announce": true}, fmt.Sprintf("burst %d", i), "a body"), nil); r.status != http.StatusCreated {
					t.Fatalf("post %d of 31 in one minute: %d %s, want 201: @user takes no post bucket", i+1, r.status, r.raw)
				}
			}
			before := view()
			for member, v := range agentOnly {
				body := userPost(map[string]any{"agent": "alpha"}, "refused", "a body")
				body[member] = v
				if r := p.call(http.StatusBadRequest, "createPost", "/v1/posts", body); !hasField(r, member, "agent_only") {
					t.Errorf("%s from the person: %s, want invalid with {%s, agent_only}", member, r.raw, member)
				}
			}
			if r := p.call(http.StatusBadRequest, "createPost", "/v1/posts", userPost("announce", "refused", "a body")); r.str("code") != "invalid" {
				t.Errorf("to \"announce\" as a string: %s, want invalid", r.raw)
			}
			if after := view(); after != before {
				t.Errorf("the refused posts changed what the person reads:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
	c.sub(t, "agent key", func(t *testing.T) {
		r := s.alpha.call(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"announce": true}, "as alpha", "a body"))
		if obj(r.body, "identity")["name"] != "alpha" {
			t.Errorf("alpha's post: %s, want identity alpha", r.raw)
		}
		if r := s.alpha.call(http.StatusBadRequest, "createPost", "/v1/posts", postBody("announce", "a string", "a body")); r.str("code") != "invalid" {
			t.Errorf("alpha's to \"announce\" as a string: %s, want invalid", r.raw)
		}
	})
}

// sharedSeed is seedOwner with alpha's delegate bound and sleepy, an agent
// whose short lease has run out, dormant.
type sharedSeed struct {
	*ownerSeed
	delegate string
}

func seedShared(c *contract) *sharedSeed {
	s := &sharedSeed{ownerSeed: seedOwner(c)}
	link := s.alpha.callWith(http.StatusCreated, "grantDelegate", "/v1/delegates", map[string]any{"label": "helper", "ttl_ms": hourMS}, asSelf).str("link")
	sub := map[string]any{"delegate": link, "description": "a helper", "host": "host-a", "os": "linux", "arch": "amd64", "where": s.alpha.where()}
	s.delegate = obj(s.alpha.callWith(http.StatusCreated, "register", "/v1/register", sub, asSelf).body, "identity")["name"].(string)
	sleepy := c.agent(c.mintKey("machine-3"), "kiro-cli:contract-sleepy", "c")
	sleepy.call(http.StatusCreated, "register", "/v1/register", sleepy.registerBody("sleepy", shortMS, "/workspace/sleepy"))
	c.clk.advance(time.Duration(shortMS)*time.Millisecond + time.Minute)
	return s
}

// readers are the three principals the agent list and one agent's read serve, each reading
// the path into an answer checked against the contract. The agent key
// reads as gamma, so alpha's and beta's last_seen stay put between reads.
func (s *sharedSeed) readers() []struct {
	name string
	read func(want int, row, path string) *answer
} {
	agentRead := func(want int, row, path string) *answer { return s.gamma.callWith(want, row, path, nil, asSelf) }
	return []struct {
		name string
		read func(want int, row, path string) *answer
	}{
		{"session", func(want int, row, path string) *answer { return s.session.call(want, row, path, nil) }},
		{"owner key", func(want int, row, path string) *answer { return s.ownerKey.call(want, row, path, nil) }},
		{"agent key", agentRead},
	}
}

// The agent list lists one set of agents for every principal, related to an agent
// key's identity and unknown to the person, each delegate nested in its
// parent; one agent's read answers each of them as the list does.
func TestListAgentsAndGetAgent_oneRepresentationForEveryPrincipal(t *testing.T) {
	c := newContract(t)
	s := seedShared(c)
	var names []string
	for _, rd := range s.readers() {
		c.sub(t, rd.name, func(t *testing.T) {
			list := walkAs(t, func(path string) *answer { return rd.read(http.StatusOK, "listAgents", path) }, "/v1/agents", 2)
			got := list.keyed("name")
			if names == nil {
				names = got
			} else if !slices.Equal(got, names) {
				t.Errorf("agents %v, want the session's %v", got, names)
			}
			if slices.Contains(got, s.delegate) || slices.Contains(got, "sleepy") || slices.Contains(got, "user") {
				t.Errorf("agents %v hold the delegate %s, the dormant sleepy or user", got, s.delegate)
			}
			for _, it := range list.items {
				rel, _ := it["relation"].(string)
				if (rd.name == "agent key") == (rel == "unknown") || rel == "" {
					t.Errorf("%v as the %s: relation %q, want it filled for an agent key and unknown for the person", it["name"], rd.name, rel)
				}
			}
			alpha := list.item("name", "alpha")
			ds, _ := alpha["delegates"].([]any)
			var d map[string]any
			if len(ds) == 1 {
				d, _ = ds[0].(map[string]any)
			}
			if d["name"] != s.delegate {
				t.Errorf("alpha's delegates %v, want %s nested", alpha["delegates"], s.delegate)
			}
			for _, name := range []string{"alpha", "beta"} {
				one := rd.read(http.StatusOK, "getAgent", "/v1/agents/"+name)
				if asJSON(t, one.body) != asJSON(t, list.item("name", name)) {
					t.Errorf("/v1/agents/%s: %s\nwant the list's item %s", name, one.raw, asJSON(t, list.item("name", name)))
				}
			}
			all := walkAs(t, func(path string) *answer { return rd.read(http.StatusOK, "listAgents", path) }, "/v1/agents?all=1", 50)
			if it := all.item("name", "sleepy"); it == nil || it["state"] != "dormant" {
				t.Errorf("all=1: sleepy is %v, want it listed dormant", it)
			}
			if r := rd.read(http.StatusOK, "getAgent", "/v1/agents/sleepy"); r.str("state") != "dormant" {
				t.Errorf("/v1/agents/sleepy: %s, want state dormant", r.raw)
			}
			for _, name := range []string{"user", "nobody"} {
				r := rd.read(http.StatusNotFound, "getAgent", "/v1/agents/"+url.PathEscape(name))
				if r.str("code") != "not_found" || r.str("reason") != "agent" {
					t.Errorf("/v1/agents/%s: %s, want not_found with reason agent", name, r.raw)
				}
			}
		})
	}
}

// A history read gives an agent's whole retained history for the person, older
// than a day included, and an agent key's own mailbox, with a post's read
// count only where the caller may read its receipts.
func TestGetHistory_eachPrincipalsHistory(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	c.sub(t, "agent key", func(t *testing.T) {
		own := walkAgent(s.alpha, "getHistory", "/v1/history", 50)
		for _, it := range own.items {
			if isPost := slices.Contains([]any{"announce", "path", "direct"}, it["kind"]); isPost != (obj(it, "conversation") != nil) {
				t.Errorf("alpha's %v entry %v: conversation %v, want one on a post alone", it["kind"], it["subject"], it["conversation"])
			}
		}
		walked := walkAgent(s.gamma, "getHistory", "/v1/history?path="+url.QueryEscape(repoPath), 50)
		if it := walked.item("subject", "p1"); it == nil || it["read"] != nil {
			t.Errorf("gamma's walk of the repo thread: p1 is %v, want it with no read, since gamma neither sent nor received it", it)
		}
		mine := walkAgent(s.alpha, "getHistory", "/v1/history?path="+url.QueryEscape(repoPath), 50)
		if it := mine.item("subject", "p1"); it == nil || obj(it, "read") == nil {
			t.Errorf("alpha's walk of the repo thread: p1 is %v, want its read count", it)
		}
	})
	c.clk.advance(25 * time.Hour)
	for _, p := range s.people() {
		c.sub(t, p.label, func(t *testing.T) {
			got := walkPerson(p, "getHistory", "/v1/history?from=alpha", 50)
			if it := got.item("subject", "p1"); it == nil || it["from_kind"] != "agent" {
				t.Errorf("alpha's history 25 hours on: p1 is %v, want it, from_kind agent", it)
			}
			if it := got.item("subject", "u1"); it == nil || obj(it, "conversation")["id"] == nil {
				t.Errorf("alpha's history: u1 is %v, want it with its conversation", it)
			}
		})
	}
}

// A direct thread's remaining keeps the sides whose opening identity still
// exists: a side that retires leaves it, and a new identity under its name
// does not bring it back.
func TestGetConversation_remainingDropsARetiredSide(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	path := conversationPath(s.directThread, "")
	s.beta.call(http.StatusOK, "deleteMe", "/v1/me", nil)
	if r := s.session.call(http.StatusOK, "getConversation", path, nil); !slices.Equal(strs(r.body["remaining"]), []string{"alpha"}) {
		t.Errorf("after beta retires: %s, want remaining alpha alone", r.raw)
	}
	again := c.agent(c.mintKey("machine-4"), "kiro-cli:contract-beta-again", "b")
	again.call(http.StatusCreated, "register", "/v1/register", again.registerBody("beta", hourMS, repoPath))
	if r := s.session.call(http.StatusOK, "getConversation", path, nil); !slices.Equal(strs(r.body["remaining"]), []string{"alpha"}) {
		t.Errorf("after a new beta registers: %s, want remaining alpha alone", r.raw)
	}
}

// Every name a direct thread's remaining lists reads as an agent, a
// delegate side included: its own card, with no delegates nested.
func TestGetConversation_everyRemainingSideReadsAsAnAgent(t *testing.T) {
	c := newContract(t)
	s := seedShared(c)
	r := s.alpha.callWith(http.StatusCreated, "createPost", "/v1/posts", postBody(map[string]any{"agent": s.delegate}, "to the helper", "a body"), asSelf)
	thread := s.session.call(http.StatusOK, "getConversation", conversationPath(num(r.body, "thread"), ""), nil)
	remaining := strs(thread.body["remaining"])
	if want := []string{"alpha", s.delegate}; !slices.Equal(remaining, want) {
		t.Fatalf("remaining %v, want %v", remaining, want)
	}
	for _, rd := range s.readers() {
		c.sub(t, rd.name, func(t *testing.T) {
			got := rd.read(http.StatusOK, "getAgent", "/v1/agents/"+url.PathEscape(s.delegate))
			if got.str("name") != s.delegate || got.str("state") != "live" || got.str("description") != "a helper" {
				t.Errorf("/v1/agents/%s: %s, want the live delegate described a helper", s.delegate, got.raw)
			}
			if ds, _ := got.body["delegates"].([]any); ds == nil || len(ds) != 0 {
				t.Errorf("/v1/agents/%s: delegates %v, want an empty list", s.delegate, got.body["delegates"])
			}
			if rel := got.str("relation"); (rd.name == "agent key") == (rel == "unknown") || rel == "" {
				t.Errorf("/v1/agents/%s as the %s: relation %q, want it filled for an agent key and unknown for the person", s.delegate, rd.name, rel)
			}
		})
	}
}

// An owner row's cursor is bound to the credential that read it: another
// owner key, the session's own key or an agent key sending it reads as
// another principal.
func TestContract_anOwnerCursorIsBoundToItsCredential(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	other := c.ownerKeyPerson("owner-machine-2")
	rows := []struct{ row, path string }{
		{"listConversations", "/v1/conversations?limit=1"},
		{"listConversationPosts", conversationPath(s.pathThread, "/posts?limit=1")},
		{"listAgents", "/v1/agents?limit=1"},
		{"getHistory", "/v1/history?from=alpha&limit=1"},
		{"listReservations", "/v1/reservations?limit=1"},
	}
	for _, rc := range rows {
		c.sub(t, rc.row, func(t *testing.T) {
			cursor := s.session.call(http.StatusOK, rc.row, rc.path, nil).str("next_cursor")
			if cursor == "" {
				t.Fatalf("the session's first page of %s answered no next_cursor", rc.path)
			}
			next := withQuery(rc.path, "cursor", cursor)
			s.session.call(http.StatusOK, rc.row, next, nil)
			for _, p := range []*person{s.ownerKey, other} {
				if r := p.call(http.StatusBadRequest, rc.row, next, nil); r.str("code") != "cursor_mismatch" {
					t.Errorf("the session's cursor sent by the %s: %s, want cursor_mismatch", p.label, r.raw)
				}
			}
			if !slices.Contains(agentOrOwner, rc.row) {
				return
			}
			if r := s.alpha.send(rc.row, next, nil, nil); r.str("code") != "cursor_mismatch" {
				t.Errorf("the session's cursor sent by an agent key: %d %s, want cursor_mismatch", r.status, r.raw)
			}
		})
	}
}
