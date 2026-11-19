//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"slices"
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
	for _, p := range s.people() {
		cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
		posts := walkPerson(p, "listConversations", "/v1/conversations", 50).total
		methods, retention, revision := cur.body["methods"], num(cur.body, "retention_ms"), num(cur.body, "revision")
		refused := []struct {
			what, row, path string
			body            any
			want            []string
		}{
			{"settings without methods", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": retention}, []string{"methods:required"}},
			{"settings with nothing", "putSettings", "/v1/settings",
				map[string]any{}, []string{"methods:required", "revision:required", "retention_ms:required"}},
			{"settings with a text retention", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": "abc", "methods": methods}, []string{"retention_ms:wrong_type"}},
			{"settings with a null revision", "putSettings", "/v1/settings",
				map[string]any{"revision": nil, "retention_ms": retention, "methods": methods}, []string{"revision:wrong_type"}},
			{"settings missing a method", "putSettings", "/v1/settings",
				map[string]any{"revision": revision, "retention_ms": retention, "methods": map[string]any{"password": true, "passkeys": true}},
				[]string{"methods.oidc:required"}},
			{"a mark naming a text post", "markConversationRead", conversationPath(s.userThread, "/read"),
				map[string]any{"up_to": "x"}, []string{"up_to:wrong_type"}},
			{"a post with a number subject", "createPost", "/v1/posts",
				map[string]any{"subject": 3, "body": "a body", "to": map[string]any{"path": repoPath}}, []string{"subject:wrong_type"}},
			{"a post with no to", "createPost", "/v1/posts",
				map[string]any{"subject": "s", "body": "a body"}, []string{"to:required"}},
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
		what string
		body map[string]any
		want []string
	}{
		{"a number subject", map[string]any{"subject": 3, "body": "a body", "to": map[string]any{"path": repoPath}, "identity": identity},
			[]string{"subject:wrong_type"}},
		{"a null body", map[string]any{"subject": "s", "body": nil, "to": map[string]any{"path": repoPath}, "identity": identity},
			[]string{"body:wrong_type"}},
		{"an identity without a description", map[string]any{"subject": "s", "body": "a body", "to": map[string]any{"path": repoPath},
			"identity": map[string]any{"name": "no change", "paths": []string{"no change"}}}, []string{"identity.description:required"}},
		{"a checkout with a number repo", map[string]any{"subject": "s", "body": "a body", "to": map[string]any{"path": repoPath}, "identity": identity,
			"where": map[string]any{"checkouts": []any{map[string]any{"repo": 3}}}}, []string{"where.checkouts.0.repo:wrong_type"}},
	} {
		r := s.alpha.call(http.StatusBadRequest, "createPost", "/v1/posts", tc.body)
		if r.str("code") != "invalid" || !slices.Equal(fieldsOf(r), tc.want) {
			t.Errorf("alpha's post with %s: %s, want invalid with fields %v", tc.what, r.raw, tc.want)
		}
	}
	for what, body := range map[string]any{"an array": []any{1}, "a string": "x", "null": nil} {
		r := s.session.call(http.StatusBadRequest, "putSettings", "/v1/settings", body)
		if r.str("code") != "invalid" || len(fieldsOf(r)) != 0 {
			t.Errorf("settings as %s: %s, want invalid with no fields", what, r.raw)
		}
	}
}
