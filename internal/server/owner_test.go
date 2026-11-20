//go:build !windows

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/obs"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// noKey removes the key request adds to a write.
var noKey = map[string]string{wire.HeaderIdempotencyKey: ""}

// webGet sends a GET and decodes its 200 answer into T.
func webGet[T any](h *harness, path string) T {
	h.t.Helper()
	r := h.person(http.MethodGet, path, nil, nil)
	if r.status != http.StatusOK {
		h.t.Fatalf("GET %s: %d %s", path, r.status, r.raw)
	}
	var out T
	if err := json.Unmarshal([]byte(r.raw), &out); err != nil {
		h.t.Fatalf("GET %s: decode: %v", path, err)
	}
	return out
}

// userPost posts as @user through POST /v1/posts and returns its answer.
func userPost(h *harness, to wire.PostTarget, subject string) wire.Posted {
	h.t.Helper()
	r := h.person(http.MethodPost, "/v1/posts", wire.PostRequest{Subject: subject, Body: "from the web UI", To: to}, nil)
	if r.status != http.StatusCreated {
		h.t.Fatalf("POST /v1/posts: %d %s", r.status, r.raw)
	}
	var out wire.Posted
	if err := json.Unmarshal([]byte(r.raw), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestOwner_everyPersonRowRefusesARequestWithNoSignIn(t *testing.T) {
	h := newHarnessWith(t, store.Options{}, withAuth(testAuth(t)))
	if r := h.person(http.MethodGet, "/v1/nowhere", nil, nil); r.status != http.StatusNotFound || r.str("code") != "auth_not_found" {
		t.Errorf("GET /v1/nowhere: %d %s, want 404 auth_not_found", r.status, r.raw)
	}
	for i, p := range routePaths() {
		route := &wire.Routes[i]
		if route.Access != wire.AccessOwner && route.Access != wire.AccessAgentOrOwner {
			continue
		}
		t.Run(strings.ReplaceAll(route.Method+p, "/", "_"), func(t *testing.T) {
			r := h.person(route.Method, p, map[string]any{}, nil)
			if r.status != http.StatusUnauthorized || r.str("code") != "auth_required" || r.str("path_root") != "" {
				t.Errorf("%s %s: %d %s, want 401 auth_required with no path root", route.Method, p, r.status, r.raw)
			}
		})
	}
}

// routePaths are wire.Routes' paths with their placeholders filled.
func routePaths() []string {
	out := make([]string, 0, len(wire.Routes))
	for i := range wire.Routes {
		out = append(out, strings.NewReplacer("{id}", "1", "{name}", "alpha", "{label}", "review").Replace(wire.Routes[i].Path))
	}
	return out
}

func TestOwner_aDirectPostFromUserStartsAConversationWithTheAgent(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")

	p := userPost(h, wire.PostTarget{Agent: "alpha"}, "hello alpha")
	if p.Recipients.Total != 1 || p.Recipients.Other != 1 || p.Message == 0 || p.Thread == 0 || p.Identity != nil {
		t.Fatalf("posted %+v, want one delivery and no identity", p)
	}
	list := webGet[wire.Conversations](h, "/v1/conversations?kind=direct")
	if len(list.Items) != 1 || list.Total != 1 {
		t.Fatalf("direct conversations %+v, want the one with alpha", list)
	}
	row := list.Items[0]
	if row.ID != p.Thread || row.Kind != wire.ThreadDirect || !slices.Equal(row.Agents, []string{"alpha", "user"}) ||
		row.Last.From != "user" || row.Last.Subject != "hello alpha" || row.Participants != 2 {
		t.Errorf("row %+v, want the direct thread of alpha and user, last post from user", row)
	}
	if threads := webGet[wire.Conversations](h, "/v1/conversations?kind=threads"); len(threads.Items) != 0 || threads.Total != 0 {
		t.Errorf("thread conversations %+v, want none", threads)
	} else if want := (wire.ConversationCounts{Direct: 1}); threads.Counts != want {
		t.Errorf("counts %+v under the threads filter, want %+v: every kind is counted", threads.Counts, want)
	}

	conversation := "/v1/conversations/" + strconv.FormatUint(p.Thread, 10)
	c := webGet[wire.Conversation](h, conversation)
	if !slices.Equal(c.Remaining, []string{"alpha"}) || c.Followers == nil {
		t.Errorf("remaining %v, followers %v, want alpha alone (never user) and an empty list", c.Remaining, c.Followers)
	}
	posts := webGet[wire.Posts](h, conversation+"/posts")
	if len(posts.Items) != 1 || posts.Total != 1 || posts.Items[0].FromKind != wire.SenderUser || posts.Items[0].Read != (wire.ReadCount{Total: 1}) {
		t.Errorf("posts %+v, want one from user, unread by its one recipient", posts)
	}

	rc := webGet[wire.Receipts](h, "/v1/messages/"+strconv.FormatUint(p.Message, 10)+"/receipts")
	if len(rc.Recipients) != 1 || rc.Recipients[0].Name != "alpha" || rc.Recipients[0].State != "unread" || !rc.Recipients[0].ReadAt.IsZero() {
		t.Errorf("receipts %+v, want alpha unread", rc.Recipients)
	}
}

func TestOwner_userPostsToAnnounceAndAPath(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")

	a := userPost(h, wire.PostTarget{Announce: true}, "to everyone")
	p := userPost(h, wire.PostTarget{Path: repoGrelot}, "about grelot")
	if a.Recipients.Total != 1 || p.Recipients.Total != 1 {
		t.Errorf("announce delivered %d, path %d, want alpha reached by both", a.Recipients.Total, p.Recipients.Total)
	}
	list := webGet[wire.Conversations](h, "/v1/conversations?kind=threads")
	var kinds []wire.ThreadKind
	for _, r := range list.Items {
		kinds = append(kinds, r.Kind)
	}
	if !slices.Equal(kinds, []wire.ThreadKind{wire.ThreadPath, wire.ThreadAnnounce}) {
		t.Errorf("thread kinds %v, want the path thread then announce, newest first", kinds)
	}
}

func TestOwner_listConversationsResumesBetweenRowsSharingTheirNewestPost(t *testing.T) {
	h := newSignedIn(t)
	parent := userPost(h, wire.PostTarget{Path: repoGrelot}, "parent")
	child := userPost(h, wire.PostTarget{Path: repoGrelot + "/web"}, "child")
	for i := range 49 {
		userPost(h, wire.PostTarget{Path: wire.WorkPath(fmt.Sprintf("/workspace/r%02d", i))}, "newer")
	}

	// The parent row's newest post is the child's, so the page of 50 ends
	// between two rows that share it.
	first := webGet[wire.Conversations](h, "/v1/conversations")
	if len(first.Items) != 50 || first.Total != 51 || first.NextCursor == "" || first.Items[49].Last.ID != child.Message {
		t.Fatalf("first page %d rows of %d, cursor %q, want 50 of 51 ending on post %d", len(first.Items), first.Total, first.NextCursor, child.Message)
	}
	second := webGet[wire.Conversations](h, "/v1/conversations?cursor="+url.QueryEscape(first.NextCursor))
	if len(second.Items) != 1 || second.Items[0].ID != parent.Thread || second.NextCursor != "" {
		t.Errorf("second page %+v, want the parent thread %d alone and no cursor", second, parent.Thread)
	}
}

func TestOwner_aConversationsCursorPagesOnlyThatConversation(t *testing.T) {
	h := newSignedIn(t)
	older := userPost(h, wire.PostTarget{Path: repoGrelot}, "older")
	newer := userPost(h, wire.PostTarget{Path: repoGrelot}, "newer")
	other := userPost(h, wire.PostTarget{Path: "/workspace/other"}, "other one")
	userPost(h, wire.PostTarget{Path: "/workspace/other"}, "other two")
	first := "/v1/conversations/" + strconv.FormatUint(older.Thread, 10) + "/posts"
	second := "/v1/conversations/" + strconv.FormatUint(other.Thread, 10) + "/posts"

	page := webGet[wire.Posts](h, first+"?limit=1")
	if len(page.Items) != 1 || page.Items[0].ID != newer.Message || page.NextCursor == "" {
		t.Fatalf("first page %+v, want post %d and a cursor", page, newer.Message)
	}
	cursor := "?limit=1&cursor=" + url.QueryEscape(page.NextCursor)
	if r := h.person(http.MethodGet, second+cursor, nil, nil); r.status != http.StatusBadRequest || r.str("code") != "cursor_mismatch" {
		t.Errorf("conversation %d's cursor on conversation %d: %d %s, want 400 cursor_mismatch", older.Thread, other.Thread, r.status, r.raw)
	}
	if next := webGet[wire.Posts](h, first+cursor); len(next.Items) != 1 || next.Items[0].ID != older.Message {
		t.Errorf("next page %+v, want post %d", next, older.Message)
	}
}

func TestOwner_createPostReplaysItsKey(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	key := newTestKey()
	body := wire.PostRequest{Subject: "once", Body: "sent twice", To: wire.PostTarget{Agent: "alpha"}}

	first := h.person(http.MethodPost, "/v1/posts", body, map[string]string{wire.HeaderIdempotencyKey: key})
	again := h.person(http.MethodPost, "/v1/posts", body, map[string]string{wire.HeaderIdempotencyKey: key})
	if first.status != http.StatusCreated || again.status != http.StatusCreated || first.raw != again.raw {
		t.Errorf("first %d %s, again %d %s, want the same 201 answer", first.status, first.raw, again.status, again.raw)
	}
	if c := webGet[wire.Posts](h, "/v1/conversations/"+strconv.Itoa(int(first.body["thread"].(float64)))+"/posts"); len(c.Items) != 1 {
		t.Errorf("posts %d, want the one post", len(c.Items))
	}

	body.Body = "a different body"
	if r := h.person(http.MethodPost, "/v1/posts", body, map[string]string{wire.HeaderIdempotencyKey: key}); r.status != http.StatusUnprocessableEntity || r.str("code") != "key_reused" {
		t.Errorf("used key on another body: %d %s, want 422 key_reused", r.status, r.raw)
	}
	if r := h.person(http.MethodPost, "/v1/posts", body, noKey); r.status != http.StatusBadRequest || !strings.Contains(r.str("error"), "requires an Idempotency-Key") {
		t.Errorf("no key: %d %s, want 400 naming the key", r.status, r.raw)
	}
}

func TestOwner_createPostRefusals(t *testing.T) {
	h := newSignedIn(t)
	cases := []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"unknownAgent", wire.PostRequest{Subject: "s", Body: "b", To: wire.PostTarget{Agent: "nobody"}}, http.StatusNotFound, "not_found"},
		{"twoTargets", wire.PostRequest{Subject: "s", Body: "b", To: wire.PostTarget{Announce: true, Agent: "x"}}, http.StatusBadRequest, "invalid"},
		{"noSubject", wire.PostRequest{Body: "b", To: wire.PostTarget{Announce: true}}, http.StatusBadRequest, "invalid"},
		{"notAnObject", []int{1}, http.StatusBadRequest, "invalid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r := h.person(http.MethodPost, "/v1/posts", c.body, nil); r.status != c.status || r.str("code") != c.code {
				t.Errorf("%d %s, want %d %s", r.status, r.raw, c.status, c.code)
			}
		})
	}
}

func TestOwner_markReadClearsTheUnreadCount(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.directPost(sessA, "user")
	h.directPost(sessA, "user")

	rows := webGet[wire.Conversations](h, "/v1/conversations").Items
	if len(rows) != 1 || rows[0].Unread != 2 {
		t.Fatalf("rows %+v, want one conversation with 2 unread", rows)
	}
	path := "/v1/conversations/" + strconv.FormatUint(rows[0].ID, 10) + "/read"
	if r := h.person(http.MethodPost, path, nil, noKey); r.status != http.StatusBadRequest {
		t.Errorf("mark read with no body: %d %s, want 400", r.status, r.raw)
	}
	if r := h.person(http.MethodPost, path, map[string]any{}, noKey); r.status != http.StatusBadRequest || !strings.Contains(r.str("error"), "up_to") {
		t.Errorf("mark read with no up_to: %d %s, want 400 naming up_to", r.status, r.raw)
	}
	if r := h.person(http.MethodPost, path, map[string]any{"up_to": 0}, noKey); !refusedField(r, "up_to") {
		t.Errorf("mark read up to 0: %d %s, want 400 naming up_to out_of_range", r.status, r.raw)
	}
	upTo := map[string]any{"up_to": rows[0].Last.ID}
	if r := h.person(http.MethodPost, path, upTo, noKey); r.status != http.StatusOK || r.raw != `{"read":2}`+"\n" {
		t.Errorf("mark read: %d %q, want 200 {\"read\":2}", r.status, r.raw)
	}
	if rows = webGet[wire.Conversations](h, "/v1/conversations").Items; rows[0].Unread != 0 {
		t.Errorf("unread after mark read %d, want 0", rows[0].Unread)
	}
	if r := h.person(http.MethodPost, path, upTo, nil); r.status != http.StatusBadRequest || !strings.Contains(r.str("error"), "takes no Idempotency-Key") {
		t.Errorf("mark read with a key: %d %s, want 400", r.status, r.raw)
	}
}

func TestOwner_aConversationMarksThePostsTheUserHasNotRead(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.directPost(sessA, "user")
	row := webGet[wire.Conversations](h, "/v1/conversations").Items[0]
	conversation := "/v1/conversations/" + strconv.FormatUint(row.ID, 10)
	posts := conversation + "/posts"

	if r := h.person(http.MethodGet, posts, nil, noKey); r.status != http.StatusOK || !strings.Contains(r.raw, `"unread":true`) {
		t.Errorf("before mark read: %d %s, want a post marked unread", r.status, r.raw)
	}
	if r := h.person(http.MethodPost, conversation+"/read", map[string]any{"up_to": row.Last.ID}, noKey); r.status != http.StatusOK {
		t.Fatalf("mark read: %d %s", r.status, r.raw)
	}
	if r := h.person(http.MethodGet, posts, nil, noKey); r.status != http.StatusOK || strings.Contains(r.raw, `"unread"`) {
		t.Errorf("after mark read: %s, want no unread field", r.raw)
	}
}

func TestOwner_agentRoutes(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.mustRegister(sessB, "bravo")
	userPost(h, wire.PostTarget{Agent: "alpha"}, "for alpha")

	list := webGet[wire.Agents](h, "/v1/agents")
	var names []string
	for _, a := range list.Items {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{"alpha", "bravo"}) {
		t.Errorf("agents %q, want alpha and bravo, without user", names)
	}

	a := webGet[wire.Agent](h, "/v1/agents/alpha")
	if a.Name != "alpha" || a.Host != "host-a/app" || !slices.Equal(a.Paths, []string{repoGrelot}) || a.Relation != "unknown" ||
		!a.RegisteredAt.Equal(testNow) || !a.Expires.Equal(testNow.Add(6*time.Hour)) {
		t.Errorf("agent %+v, want alpha registered now for 6h, its relation unknown to the person", a)
	}
	if a.Reservations == nil || a.Queued == nil || a.Delegates == nil {
		t.Errorf("reservations %v, queued %v, delegates %v, want empty lists", a.Reservations, a.Queued, a.Delegates)
	}

	hist := webGet[wire.History](h, "/v1/history?from=alpha")
	if len(hist.Items) != 1 || hist.Items[0].Subject != "for alpha" || hist.Items[0].Conversation == nil ||
		hist.Items[0].Conversation.Kind != wire.ThreadDirect || hist.Items[0].FromKind != wire.SenderUser {
		t.Errorf("history %+v, want the direct post from user", hist.Items)
	}
	if r := h.person(http.MethodGet, "/v1/agents/nobody", nil, nil); r.status != http.StatusNotFound || r.str("reason") != wire.ReasonAgent {
		t.Errorf("unknown agent: %d %s, want 404 reason agent", r.status, r.raw)
	}
}

func TestOwner_anAgentIsOnlineWhileItHoldsAStandingWait(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.mustRegister(sessB, "bravo")
	if a := webGet[wire.Agent](h, "/v1/agents/alpha"); a.Online {
		t.Error("alpha online before any wait")
	}
	card, err := h.store.Agent(t.Context(), ownerUser, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	h.srv.presence.opened(card.ID, sessA, h.clk.now())

	if a := webGet[wire.Agent](h, "/v1/agents/alpha"); !a.Online {
		t.Error("alpha: offline while its wait is open")
	}
	online := map[string]bool{}
	for _, a := range webGet[wire.Agents](h, "/v1/agents").Items {
		online[a.Name] = a.Online
	}
	if !online["alpha"] || online["bravo"] {
		t.Errorf("agent list online %v, want alpha only", online)
	}
}

func TestOwner_queryAndPathRefusals(t *testing.T) {
	h := newSignedIn(t)
	cases := []struct {
		path   string
		status int
	}{
		{"/v1/conversations?kind=mine", http.StatusBadRequest},
		{"/v1/conversations?cursor=soon", http.StatusBadRequest},
		{"/v1/conversations?limit=0", http.StatusBadRequest},
		{"/v1/conversations/0", http.StatusBadRequest},
		{"/v1/conversations/x", http.StatusBadRequest},
		{"/v1/conversations/999", http.StatusNotFound},
		{"/v1/conversations/999/posts", http.StatusNotFound},
		{"/v1/history", http.StatusBadRequest},
		{"/v1/history?from=alpha&cursor=x", http.StatusBadRequest},
		{"/v1/messages/999/receipts", http.StatusNotFound},
		{"/v1/stats?range=1h", http.StatusBadRequest},
		{"/v1/stats", http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(strings.ReplaceAll(c.path, "/", "_"), func(t *testing.T) {
			if r := h.person(http.MethodGet, c.path, nil, nil); r.status != c.status {
				t.Errorf("GET %s: %d %s, want %d", c.path, r.status, r.raw, c.status)
			}
		})
	}
}

func TestOwner_anUnknownKindIsRefusedByItsParameterName(t *testing.T) {
	r := newSignedIn(t).person(http.MethodGet, "/v1/conversations?kind=mine", nil, nil)
	if r.status != http.StatusBadRequest || !strings.Contains(r.raw, `"field":"kind","code":"one_of"`) {
		t.Errorf("%d %s, want 400 with a one_of field error on kind", r.status, r.raw)
	}
}

func TestOwner_statsCountsTheRangeInBuckets(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	userPost(h, wire.PostTarget{Agent: "alpha"}, "counted")

	st := webGet[wire.Stats](h, "/v1/stats?range=24h")
	if st.BucketMS != time.Hour.Milliseconds() || st.End.Sub(st.Start) != 24*time.Hour || len(st.Posts) != 24 {
		t.Fatalf("window %v to %v by %d ms with %d buckets, want 24 one-hour buckets", st.Start, st.End, st.BucketMS, len(st.Posts))
	}
	last := st.Posts[23]
	if !last.Open || last.Direct != 1 || st.Posts[22].Open || !last.Start.Equal(st.End.Add(-time.Hour)) {
		t.Errorf("last bucket %+v, want the open one holding the direct post", last)
	}
	if !st.Started.Equal(testNow) {
		t.Errorf("started %v, want the server's start %v", st.Started, testNow)
	}
	if st.Samples == nil || st.Events == nil || st.HeldTurns == nil {
		t.Errorf("samples %v, events %v, held turns %v, want empty lists", st.Samples, st.Events, st.HeldTurns)
	}
}

func TestOwner_reservationStatesAreTheWireMembers(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.mustRegister(sessB, "bravo")
	body := map[string]any{"path": repoGrelot, "reason": "editing", "ttl_ms": durMS("1h")}
	if r := h.as(sessA, http.MethodPost, "/v1/reservations", body); r.status != http.StatusCreated {
		t.Fatalf("reserve: %d %s", r.status, r.raw)
	}
	body["queue"] = true
	if r := h.as(sessB, http.MethodPost, "/v1/reservations", body); r.status != http.StatusCreated {
		t.Fatalf("queue: %d %s", r.status, r.raw)
	}
	for name, want := range map[string]struct {
		state string
		place int
	}{"alpha": {string(wire.ReservationHeld), 0}, "bravo": {string(wire.ReservationQueued), 1}} {
		rs := webGet[wire.Reservations](h, "/v1/reservations?holder="+name).Items
		if len(rs) != 1 || rs[0].State != want.state || rs[0].Place != want.place || rs[0].Relation != "unknown" {
			t.Errorf("%s's reservations %+v, want one %s at place %d", name, rs, want.state, want.place)
		}
	}
}

func TestOwner_anExpiredAgentIsTheWireDormantState(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	h.clk.advance(7 * time.Hour)
	if a := webGet[wire.Agent](h, "/v1/agents/alpha"); a.State != wire.AgentDormant || a.Online {
		t.Errorf("alpha past its 6h lease: state %q online %v, want %q offline", a.State, a.Online, wire.AgentDormant)
	}
}

func TestOwner_everyEventKindIsAWireMember(t *testing.T) {
	h := newSignedIn(t)
	// String answers "unknown" past the last kind, so this records one
	// event of every kind obs declares.
	for k := obs.EventKind(0); k.String() != "unknown"; k++ {
		h.metrics.Events.Add(obs.Event{At: h.clk.now(), Kind: k})
	}

	var sent []wire.EventKind
	for _, e := range webGet[wire.Stats](h, "/v1/stats?range=6h").Events {
		sent = append(sent, e.Kind)
	}
	slices.Sort(sent)
	want := []wire.EventKind{wire.EventNudgeRepeat, wire.EventPostRefused, wire.EventPushGaveUp, wire.EventPushRetry}
	if !slices.Equal(sent, want) {
		t.Errorf("one event of every obs kind is sent as %q, want the wire members %q", sent, want)
	}
}
