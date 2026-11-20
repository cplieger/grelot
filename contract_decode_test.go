//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fieldsOf is r's refused fields as field:code, in the answer's order.
func fieldsOf(r *answer) []string {
	fields, _ := r.body["fields"].([]any)
	out := make([]string, 0, len(fields))
	for _, v := range fields {
		f, _ := v.(map[string]any)
		out = append(out, fmt.Sprint(f["field"], ":", f["code"]))
	}
	return out
}

// A body member of the wrong type, sent as null or left out is refused
// invalid naming that member, before anything is stored: the settings stay
// at their revision and no post is added.
func TestContract_aBodyMemberOfTheWrongTypeOrLeftOutIsAFieldError(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	identity := map[string]any{"name": "no change", "description": "no change", "paths": []string{"no change"}}
	notifyPost := func(notify any) map[string]any {
		return map[string]any{"subject": "s", "body": "a body", "to": map[string]any{"path": repoPath}, "identity": identity, "notify_read": notify}
	}
	for _, p := range s.people() {
		cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
		posts := walkPerson(p, "listConversations", "/v1/conversations", 50).total
		methods, retention, revision := cur.body["methods"], num(cur.body, "retention_ms"), num(cur.body, "revision")
		refused := []struct {
			what, row, path string
			body            any
			want            []string
		}{
			{
				"settings without methods", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": retention},
				[]string{"methods:required"},
			},
			{
				"settings with nothing", "putSettings", "/v1/settings",
				map[string]any{},
				[]string{"methods:required", "revision:required", "retention_ms:required"},
			},
			{
				"settings with a text retention", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": "abc", "methods": methods},
				[]string{"retention_ms:wrong_type"},
			},
			{
				"settings with two wrong members and one left out", "putSettings", "/v1/settings",
				map[string]any{"retention_ms": "abc", "revision": "x"},
				[]string{"methods:required", "revision:wrong_type", "retention_ms:wrong_type"},
			},
			{
				"settings with a null revision", "putSettings", "/v1/settings",
				map[string]any{"revision": nil, "retention_ms": retention, "methods": methods},
				[]string{"revision:wrong_type"},
			},
			{
				"settings missing a method", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": retention, "methods": map[string]any{"password": true, "passkeys": true}},
				[]string{"methods.oidc:required"},
			},
			{
				"a mark naming a text post", "markConversationRead", conversationPath(s.userThread, "/read"),
				map[string]any{"up_to": "x"},
				[]string{"up_to:wrong_type"},
			},
			{
				"a post with a number subject", "createPost", "/v1/posts",
				map[string]any{"subject": 3, "body": "a body", "to": map[string]any{"path": repoPath}},
				[]string{"subject:wrong_type"},
			},
			{
				"a post with no to", "createPost", "/v1/posts",
				map[string]any{"subject": "s", "body": "a body"},
				[]string{"to:required"},
			},
		}
		for _, tc := range refused {
			r := p.call(http.StatusBadRequest, tc.row, tc.path, tc.body)
			if r.str("code") != "invalid" || !slices.Equal(fieldsOf(r), tc.want) {
				t.Errorf("%s, as the %s: %s, want invalid with fields %v", tc.what, p.label, r.raw, tc.want)
			}
		}
		if r := p.call(http.StatusOK, "getSettings", "/v1/settings", nil); num(r.body, "revision") != revision || num(r.body, "retention_ms") != retention {
			t.Errorf("the settings after the refused saves, as the %s: %s, want revision %d and retention_ms %d unchanged", p.label, r.raw, revision, retention)
		}
		if n := walkPerson(p, "listConversations", "/v1/conversations", 50).total; n != posts {
			t.Errorf("conversations after the refused posts, as the %s: %d, want %d", p.label, n, posts)
		}
	}
	for _, tc := range []struct {
		what, row, path string
		body            map[string]any
		want            []string
	}{
		{
			"a post with a number subject", "createPost", "/v1/posts",
			map[string]any{"subject": 3, "body": "a body", "to": map[string]any{"path": repoPath}, "identity": identity},
			[]string{"subject:wrong_type"},
		},
		{
			"a post with a null body", "createPost", "/v1/posts",
			map[string]any{"subject": "s", "body": nil, "to": map[string]any{"path": repoPath}, "identity": identity},
			[]string{"body:wrong_type"},
		},
		{"a post with an identity without a description", "createPost", "/v1/posts", map[string]any{
			"subject": "s", "body": "a body", "to": map[string]any{"path": repoPath},
			"identity": map[string]any{"name": "no change", "paths": []string{"no change"}},
		}, []string{"identity.description:required"}},
		{"a post with a checkout with a number repo", "createPost", "/v1/posts", map[string]any{
			"subject": "s", "body": "a body", "to": map[string]any{"path": repoPath}, "identity": identity,
			"where": map[string]any{"checkouts": []any{map[string]any{"repo": 3, "id": strings.Repeat("c", 32), "remote": strings.Repeat("c", 32)}}},
		}, []string{"where.checkouts.0.repo:wrong_type"}},
		{
			"a registration whose checkouts are a number", "register", "/v1/register",
			map[string]any{"description": "d", "where": map[string]any{"checkouts": 5}},
			[]string{"where.checkouts:wrong_type"},
		},
		{
			"a registration with a null checkout", "register", "/v1/register",
			map[string]any{"description": "d", "where": map[string]any{"checkouts": []any{nil}}},
			[]string{"where.checkouts.0:wrong_type"},
		},
		{
			"a registration with a text checkout", "register", "/v1/register",
			map[string]any{"description": "d", "where": map[string]any{"checkouts": []any{"c1"}}},
			[]string{"where.checkouts.0:wrong_type"},
		},
		{
			"a registration with a number description and host", "register", "/v1/register",
			map[string]any{"description": 1, "host": 2},
			[]string{"description:wrong_type", "host:wrong_type"},
		},
		{
			"a registration with a null path", "register", "/v1/register",
			map[string]any{"description": "d", "paths": []any{nil}},
			[]string{"paths.0:wrong_type"},
		},
		{
			"a registration with a number path", "register", "/v1/register",
			map[string]any{"description": "d", "paths": []any{repoPath, 1}},
			[]string{"paths.1:wrong_type"},
		},
		{
			"a registration whose paths are text", "register", "/v1/register",
			map[string]any{"description": "d", "paths": repoPath},
			[]string{"paths:wrong_type"},
		},
		{
			"a grant allowing a null agent", "grantDelegate", "/v1/delegates",
			map[string]any{"label": "helper", "ttl_ms": hourMS, "allow_agents": []any{"beta", nil}},
			[]string{"allow_agents.1:wrong_type"},
		},
		{"a post asking a receipt of a null name", "createPost", "/v1/posts", notifyPost([]any{nil}), []string{"notify_read.0:wrong_type"}},
		{"a post asking a receipt of a number", "createPost", "/v1/posts", notifyPost(5), []string{"notify_read:wrong_type"}},
		{"a post asking a receipt of a word other than all", "createPost", "/v1/posts", notifyPost("everyone"), []string{"notify_read:wrong_type"}},
		{"a post asking a receipt of nobody", "createPost", "/v1/posts", notifyPost([]any{}), []string{"notify_read:required"}},
		{"a post asking a receipt of a name of the wrong form", "createPost", "/v1/posts", notifyPost([]any{"Bad Name"}), []string{"notify_read.0:wrong_type"}},
		{
			"a post asking a receipt of a name, a number and a bad name", "createPost", "/v1/posts",
			notifyPost([]any{"beta", 3, "Bad Name"}),
			[]string{"notify_read.1:wrong_type", "notify_read.2:wrong_type"},
		},
	} {
		r := s.alpha.call(http.StatusBadRequest, tc.row, tc.path, tc.body)
		if r.str("code") != "invalid" || !slices.Equal(fieldsOf(r), tc.want) {
			t.Errorf("alpha's %s: %s, want invalid with fields %v", tc.what, r.raw, tc.want)
		}
	}
	for _, notify := range []any{"all", []any{"beta"}, nil} {
		if r := s.alpha.call(http.StatusCreated, "createPost", "/v1/posts", notifyPost(notify)); r.status != http.StatusCreated {
			t.Errorf("alpha's post asking a receipt of %v: %s, want 201", notify, r.raw)
		}
	}
	for what, body := range map[string]any{"an array": []any{1}, "a string": "x", "null": nil} {
		r := s.session.call(http.StatusBadRequest, "putSettings", "/v1/settings", body)
		if r.str("code") != "invalid" || len(fieldsOf(r)) != 0 {
			t.Errorf("settings as %s: %s, want invalid with no fields", what, r.raw)
		}
	}
}

// The document publishes notify_read as "all" or a list of at least one
// recipient, each an identity name or a delegate handle (name/label).
func TestOpenAPIDeclaresNotifyReadsShape(t *testing.T) {
	raw, err := os.ReadFile(contractDoc)
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		MinItems *int     `json:"minItems"`
		Items    *schema  `json:"items"`
		Type     any      `json:"type"`
		Pattern  string   `json:"pattern"`
		Enum     []string `json:"enum"`
		OneOf    []schema `json:"oneOf"`
		AnyOf    []schema `json:"anyOf"`
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]schema `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	notify := doc.Components.Schemas["PostRequestInput"].Properties["notify_read"]
	cases := notify.OneOf
	for _, s := range notify.AnyOf {
		cases = append(cases, s.OneOf...)
	}
	var word, list *schema
	for _, s := range cases {
		switch s.Type {
		case "string":
			word = &s
		case "array":
			list = &s
		}
	}
	if word == nil || !slices.Equal(word.Enum, []string{"all"}) {
		t.Fatalf("%s: PostRequestInput's notify_read has no string case of \"all\" alone: %+v", contractDoc, word)
	}
	if list == nil || list.MinItems == nil || *list.MinItems != 1 || list.Items == nil || list.Items.Type != "string" {
		t.Fatalf("%s: PostRequestInput's notify_read has no list case of at least one string: %+v", contractDoc, list)
	}
	name, err := regexp.Compile(list.Items.Pattern)
	if err != nil {
		t.Fatalf("%s: notify_read's name pattern %q: %v", contractDoc, list.Items.Pattern, err)
	}
	for _, n := range []string{"beta", "a1", "beta/helper", "my-agent/review-2"} {
		if !name.MatchString(n) {
			t.Errorf("notify_read's pattern %q refuses %q, an identity name or handle", list.Items.Pattern, n)
		}
	}
	for _, n := range []string{"", "b", "Bad Name", "@beta", "beta/", "/helper", "a/b/c", "-beta"} {
		if name.MatchString(n) {
			t.Errorf("notify_read's pattern %q admits %q, neither an identity name nor a handle", list.Items.Pattern, n)
		}
	}
}

// boundsOf is r's refused fields as field:code:min:max, in the answer's
// order.
func boundsOf(r *answer) []string {
	fields, _ := r.body["fields"].([]any)
	out := make([]string, 0, len(fields))
	for _, v := range fields {
		f, _ := v.(map[string]any)
		out = append(out, fmt.Sprint(f["field"], ":", f["code"], ":", f["min"], ":", f["max"]))
	}
	return out
}

// A whole number outside the bounds its member's type publishes, or past
// what an integer type holds, is out_of_range with those bounds, in a body
// and a query alike; an unsigned 64-bit member's max is left out.
func TestContract_aNumberOutsideItsBoundsIsOutOfRange(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	upTo := []string{"up_to:out_of_range:1:9223372036854775807"}
	for _, p := range s.people() {
		for _, n := range []any{0, -1, json.Number("99999999999999999999")} {
			r := p.call(http.StatusBadRequest, "markConversationRead", conversationPath(s.userThread, "/read"), map[string]any{"up_to": n})
			if r.str("code") != "invalid" || !slices.Equal(boundsOf(r), upTo) {
				t.Errorf("a mark up to %v, as the %s: %s, want invalid with %v", n, p.label, r.raw, upTo)
			}
		}
		cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
		r := p.call(http.StatusBadRequest, "putSettings", "/v1/settings", map[string]any{
			"methods": cur.body["methods"], "revision": -1, "retention_ms": json.Number("99999999999999999999"),
		})
		past := []string{"revision:out_of_range:0:<nil>", "retention_ms:out_of_range:3600000:7776000000"}
		if r.str("code") != "invalid" || !slices.Equal(boundsOf(r), past) {
			t.Errorf("settings with numbers past their types, as the %s: %s, want invalid with %v", p.label, r.raw, past)
		}
		limit := []string{"limit:out_of_range:1:200"}
		if r := p.call(http.StatusBadRequest, "getHistory", "/v1/history?from=x&limit=99999999999999999999", nil); r.str("code") != "invalid" || !slices.Equal(boundsOf(r), limit) {
			t.Errorf("a history limit past int64, as the %s: %s, want invalid with %v", p.label, r.raw, limit)
		}
	}
	wait := []string{"wait_ms:out_of_range:1:55000"}
	for _, n := range []any{0, 60000, json.Number("99999999999999999999")} {
		r := s.alpha.call(http.StatusBadRequest, "waitEvent", "/v1/events/wait", map[string]any{"wait_ms": n})
		if r.str("code") != "invalid" || !slices.Equal(boundsOf(r), wait) {
			t.Errorf("alpha's standing wait of %v ms: %s, want invalid with %v", n, r.raw, wait)
		}
	}
	limit := []string{"limit:out_of_range:1:200"}
	if r := s.alpha.call(http.StatusBadRequest, "getHistory", "/v1/history?limit=99999999999999999999", nil); r.str("code") != "invalid" || !slices.Equal(boundsOf(r), limit) {
		t.Errorf("alpha's history limit past int64: %s, want invalid with %v", r.raw, limit)
	}
}

// paramCase is a request with refused parameters and the field errors
// its answer names, as field:code.
type paramCase struct {
	row, path string
	want      []string
}

// A query or path parameter that does not parse as its declared type is
// wrong_type, and one that parses outside its bounds out_of_range, every
// refused parameter of the route's own query named in the document's
// order.
func TestContract_aParameterOfTheWrongTypeIsAFieldError(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	both := []paramCase{
		{"getHistory", "/v1/history?from=x&since=abc", []string{"since:wrong_type"}},
		{"getHistory", "/v1/history?limit=abc", []string{"limit:wrong_type"}},
		{"getHistory", "/v1/history?limit=201", []string{"limit:out_of_range"}},
		{"getHistory", "/v1/history?thread=x&until=2026-11-16&since=x", []string{"since:wrong_type", "until:wrong_type", "thread:wrong_type"}},
		{"getHistory", "/v1/history?thread=1.5", []string{"thread:wrong_type"}},
	}
	for _, p := range s.people() {
		for _, tc := range append(both,
			paramCase{"getConversation", "/v1/conversations/abc", []string{"id:wrong_type"}},
			paramCase{"listConversations", "/v1/conversations?limit=-1", []string{"limit:out_of_range"}}) {
			r := p.call(http.StatusBadRequest, tc.row, tc.path, nil)
			if r.str("code") != "invalid" || !slices.Equal(fieldsOf(r), tc.want) {
				t.Errorf("%s as the %s: %s, want invalid with fields %v", tc.path, p.label, r.raw, tc.want)
			}
		}
	}
	for _, tc := range append(both, paramCase{"readInbox", "/v1/inbox?wait_ms=soon", []string{"wait_ms:wrong_type"}}) {
		r := s.alpha.call(http.StatusBadRequest, tc.row, tc.path, nil)
		if r.str("code") != "invalid" || !slices.Equal(fieldsOf(r), tc.want) {
			t.Errorf("%s as alpha: %s, want invalid with fields %v", tc.path, r.raw, tc.want)
		}
	}
}
