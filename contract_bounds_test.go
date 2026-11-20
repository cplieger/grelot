//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// boundCase is one refused request and the field errors its answer names,
// as field:code:min:max.
type boundCase struct {
	what, row, path string
	body            any
	want            []string
}

// A member outside the form or bound its type declares, or outside a form
// the server holds it to beyond the document, is refused invalid naming
// that member with its code and bounds; a check comparing two members
// names none.
func TestContract_aMemberOutsideItsDeclaredFormIsAFieldError(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	fresh := c.agent(c.mintKey("machine-3"), "kiro-cli:contract-fresh", "c")
	hex := strings.Repeat("c", 32)
	long := repoPath + "/" + strings.Repeat("x", 1024)
	none := "<nil>"
	refused := func(field, code string) string { return field + ":" + code + ":" + none + ":" + none }
	counted := func(field string, lo, hi int64) string { return fmt.Sprint(field, ":out_of_range:", lo, ":", hi) }
	tooLong := func(field string) string { return field + ":too_long:" + none + ":1024" }
	many := func(n int, f func(i int) any) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = f(i)
		}
		return out
	}
	subPaths := many(17, func(i int) any { return repoPath + "/p" + strconv.Itoa(i) })
	checkout := func(repo string) map[string]any { return map[string]any{"repo": repo, "id": hex, "remote": hex} }
	register := func(edit func(b map[string]any)) map[string]any {
		b := fresh.registerBody("fresh", hourMS, repoPath)
		edit(b)
		return b
	}
	where := func(key string, v any) map[string]any {
		return register(func(b map[string]any) { b["where"].(map[string]any)[key] = v })
	}
	post := func(edit func(b map[string]any)) map[string]any {
		b := postBody(map[string]any{"path": repoPath}, "s", "a body")
		edit(b)
		return b
	}
	identity := func(key string, v any) map[string]any {
		return post(func(b map[string]any) { b["identity"].(map[string]any)[key] = v })
	}
	grant := func(key string, v any) map[string]any {
		return map[string]any{"label": "helper", "ttl_ms": hourMS, key: v}
	}
	reserve := func(path string) map[string]any {
		return map[string]any{"path": path, "reason": "a change", "ttl_ms": hourMS}
	}
	holders := "/v1/holders?path=" + strings.Join(slices.Collect(func(yield func(string) bool) {
		for i := range 257 {
			if !yield(repoPath + "/h" + strconv.Itoa(i)) {
				return
			}
		}
	}), "&path=")
	freshCases := []boundCase{
		{
			"a registration under a name of the wrong form", "register", "/v1/register",
			register(func(b map[string]any) { b["name"] = "Fresh Agent" }),
			[]string{refused("name", "wrong_type")},
		},
		{
			"a registration as user", "register", "/v1/register",
			register(func(b map[string]any) { b["name"] = "user" }),
			[]string{refused("name", "person_reserved")},
		},
		{
			"a registration with 17 paths", "register", "/v1/register",
			register(func(b map[string]any) { b["paths"] = subPaths }),
			[]string{counted("paths", 0, 16)},
		},
		{
			"a registration with a path over 1024 bytes", "register", "/v1/register",
			register(func(b map[string]any) { b["paths"] = []any{long} }),
			[]string{tooLong("paths.0")},
		},
		{
			"a registration with a relative path", "register", "/v1/register",
			register(func(b map[string]any) { b["paths"] = []any{repoPath, "relative/path"} }),
			[]string{refused("paths.1", "wrong_type")},
		},
		{
			"a registration with a path through ..", "register", "/v1/register",
			register(func(b map[string]any) { b["paths"] = []any{repoPath + "/a/../b"} }),
			[]string{refused("paths.0", "wrong_type")},
		},
		{
			"a registration without where", "register", "/v1/register",
			register(func(b map[string]any) { delete(b, "where") }),
			[]string{refused("where", "required")},
		},
		{
			"a registration with a machine of the wrong form", "register", "/v1/register",
			where("machine", "dmi:xyz"),
			[]string{refused("where.machine", "wrong_type")},
		},
		{
			"a registration with an environment of the wrong form", "register", "/v1/register",
			where("environment", "XYZ"),
			[]string{refused("where.environment", "wrong_type")},
		},
		{
			"a registration with 17 checkouts", "register", "/v1/register",
			where("checkouts", many(17, func(int) any { return checkout(repoPath) })),
			[]string{counted("where.checkouts", 0, 16)},
		},
		{
			"a registration with a checkout id of the wrong form", "register", "/v1/register",
			where("checkouts", []any{map[string]any{"repo": repoPath, "id": "x", "remote": hex}}),
			[]string{refused("where.checkouts.0.id", "wrong_type")},
		},
		{
			"a registration with a relative checkout repo", "register", "/v1/register",
			where("checkouts", []any{checkout("relative")}),
			[]string{refused("where.checkouts.0.repo", "wrong_type")},
		},
		{
			"a registration with a repeated checkout repo", "register", "/v1/register",
			where("checkouts", []any{checkout(repoPath), checkout(repoPath)}),
			[]string{refused("where.checkouts.1.repo", "wrong_type")},
		},
		{
			"a registration with a checkout no work path lies in", "register", "/v1/register",
			where("checkouts", []any{checkout(otherPath)}),
			[]string{},
		},
		{
			"a revive under a name of the wrong form", "revive", "/v1/revive",
			map[string]any{"name": "Bad Name", "ttl_ms": hourMS, "where": fresh.where()},
			[]string{refused("name", "wrong_type")},
		},
	}
	alphaCases := []boundCase{
		{"a rename to user", "patchMe", "/v1/me", map[string]any{"name": "user"}, []string{refused("name", "person_reserved")}},
		{"a set of 17 paths", "patchMe", "/v1/me", map[string]any{"paths": subPaths, "where": s.alpha.where()}, []string{counted("paths", 0, 16)}},
		{"a post under a name of the wrong form", "createPost", "/v1/posts", identity("name", "Bad Name"), []string{refused("identity.name", "wrong_type")}},
		{"a post renaming to user", "createPost", "/v1/posts", identity("name", "user"), []string{refused("identity.name", "person_reserved")}},
		{"a post with 17 paths", "createPost", "/v1/posts", identity("paths", subPaths), []string{counted("identity.paths", 0, 16)}},
		{
			"a post with a description over 280 characters", "createPost", "/v1/posts",
			identity("description", strings.Repeat("d", 281)),
			[]string{"identity.description:too_long:" + none + ":280"},
		},
		{"a post with a relative path", "createPost", "/v1/posts", identity("paths", []any{"relative"}), []string{refused("identity.paths.0", "wrong_type")}},
		{
			"a post to a relative path", "createPost", "/v1/posts",
			post(func(b map[string]any) { b["to"] = map[string]any{"path": "relative"} }),
			[]string{refused("to.path", "wrong_type")},
		},
		{
			"a post to a path over 1024 bytes", "createPost", "/v1/posts",
			post(func(b map[string]any) { b["to"] = map[string]any{"path": long} }),
			[]string{tooLong("to.path")},
		},
		{
			"a post asking a receipt by a negative time", "createPost", "/v1/posts",
			post(func(b map[string]any) { b["notify_read"], b["by_ms"] = "all", -1 }),
			[]string{counted("by_ms", 0, math.MaxInt64)},
		},
		{"a reservation of a relative path", "reserve", "/v1/reservations", reserve("relative"), []string{refused("path", "wrong_type")}},
		{"a reservation of a path over 1024 bytes", "reserve", "/v1/reservations", reserve(long), []string{tooLong("path")}},
		{
			"a grant under a label of the wrong form", "grantDelegate", "/v1/delegates",
			map[string]any{"label": "Bad Label", "ttl_ms": hourMS},
			[]string{refused("label", "wrong_type")},
		},
		{"a grant allowing 17 threads", "grantDelegate", "/v1/delegates", grant("allow_threads", subPaths), []string{counted("allow_threads", 0, 16)}},
		{
			"a grant denying a relative thread after announce", "grantDelegate", "/v1/delegates",
			grant("deny_threads", []any{"announce", "relative"}),
			[]string{refused("deny_threads.1", "wrong_type")},
		},
		{
			"a grant allowing 17 agents", "grantDelegate", "/v1/delegates",
			grant("allow_agents", many(17, func(i int) any { return "agent-" + strconv.Itoa(i) })),
			[]string{counted("allow_agents", 0, 16)},
		},
		{"a grant denying its own identity", "grantDelegate", "/v1/delegates", grant("deny_agents", []any{"alpha"}), []string{}},
		{"a revoke of a label of the wrong form", "revokeDelegate", "/v1/delegates/Bad", nil, []string{refused("label", "wrong_type")}},
		{"the threads under a relative path", "listThreads", "/v1/threads?path=relative", nil, []string{refused("path", "wrong_type")}},
		{"the threads under a path over 1024 bytes", "listThreads", "/v1/threads?path=" + long, nil, []string{tooLong("path")}},
		{"the agents holding a relative path", "listAgents", "/v1/agents?holds=relative", nil, []string{refused("holds", "wrong_type")}},
		{"the agents in a repo named as a path", "listAgents", "/v1/agents?repo=a/b", nil, []string{refused("repo", "wrong_type")}},
		{"the history of a relative path", "getHistory", "/v1/history?path=relative", nil, []string{refused("path", "wrong_type")}},
		{"the reservations of a relative path", "listReservations", "/v1/reservations?path=relative", nil, []string{refused("path", "wrong_type")}},
		{"a follow of a relative path", "follow", "/v1/follows?path=relative", nil, []string{refused("path", "wrong_type")}},
		{"the holders of a relative path", "listHolders", "/v1/holders?path=relative", nil, []string{refused("path", "wrong_type")}},
		{"the holders of no path", "listHolders", "/v1/holders", nil, []string{refused("path", "required")}},
		{"the holders of 257 paths", "listHolders", holders, nil, []string{counted("path", 1, 256)}},
	}
	for _, set := range []struct {
		a     *agent
		cases []boundCase
	}{{fresh, freshCases}, {s.alpha, alphaCases}} {
		for _, tc := range set.cases {
			r := set.a.call(http.StatusBadRequest, tc.row, tc.path, tc.body)
			if r.str("code") != "invalid" || !slices.Equal(boundsOf(r), tc.want) {
				t.Errorf("%s: %s, want invalid with fields %v", tc.what, r.raw, tc.want)
			}
		}
	}
	if r := fresh.call(http.StatusOK, "getMe", "/v1/me", nil); r.str("state") != "none" {
		t.Errorf("the fresh session after its refused registrations: %s, want state none", r.raw)
	}
	retention := []string{counted("retention_ms", 3_600_000, 7_776_000_000)}
	for _, p := range s.people() {
		cur := p.call(http.StatusOK, "getSettings", "/v1/settings", nil)
		for _, ms := range []any{1, json.Number("7776000001"), json.Number("99999999999999999999")} {
			r := p.call(http.StatusBadRequest, "putSettings", "/v1/settings", map[string]any{
				"methods": cur.body["methods"], "revision": cur.body["revision"], "retention_ms": ms,
			})
			if r.str("code") != "invalid" || !slices.Equal(boundsOf(r), retention) {
				t.Errorf("settings with a retention of %v ms, as the %s: %s, want invalid with %v", ms, p.label, r.raw, retention)
			}
		}
	}
}

// A list of texts counts its distinct entries, so 17 entries naming 16
// paths, threads or agents are taken and stored without the repeat, as a
// v1.1.0 client sending one path twice was.
func TestContract_aListOfTextsCountsItsDistinctEntries(t *testing.T) {
	c := newContract(t)
	s := seedOwner(c)
	var paths, agents []any
	for i := range 16 {
		paths = append(paths, repoPath+"/p"+strconv.Itoa(i))
		name := "agent-" + strconv.Itoa(i)
		a := c.agent(c.mintKey("machine-"+name), "kiro-cli:contract-"+name, "c")
		a.call(http.StatusCreated, "register", "/v1/register", a.registerBody(name, hourMS, repoPath))
		agents = append(agents, name)
	}
	want := strs(paths)
	paths, agents = append(paths, paths[3]), append(agents, agents[3])
	held := func(what string, identity map[string]any) {
		t.Helper()
		if got := strs(identity["paths"]); !slices.Equal(got, want) {
			t.Errorf("%s: paths %v, want the 16 distinct %v", what, got, want)
		}
	}
	fresh := c.agent(c.mintKey("machine-3"), "kiro-cli:contract-fresh", "d")
	body := fresh.registerBody("fresh", hourMS)
	body["paths"] = paths
	held("a registration", obj(fresh.call(http.StatusCreated, "register", "/v1/register", body).body, "identity"))
	held("a set", obj(s.alpha.call(http.StatusOK, "patchMe", "/v1/me", map[string]any{"paths": paths, "where": s.alpha.where()}).body, "identity"))
	post := postBody(map[string]any{"path": repoPath}, "s", "a body")
	post["identity"].(map[string]any)["paths"], post["where"] = paths, s.beta.where()
	held("a post", obj(s.beta.call(http.StatusCreated, "createPost", "/v1/posts", post).body, "identity"))
	s.alpha.call(http.StatusCreated, "grantDelegate", "/v1/delegates", map[string]any{"label": "threads", "ttl_ms": hourMS, "allow_threads": paths})
	s.gamma.call(http.StatusCreated, "grantDelegate", "/v1/delegates", map[string]any{"label": "agents", "ttl_ms": hourMS, "allow_agents": agents})
}

// docSchema is the part of a JSON Schema the bounds test reads.
type docSchema struct {
	MaxLength *int                 `json:"maxLength"`
	MinItems  *int                 `json:"minItems"`
	MaxItems  *int                 `json:"maxItems"`
	Minimum   *int64               `json:"minimum"`
	Maximum   *int64               `json:"maximum"`
	Items     *docSchema           `json:"items"`
	Props     map[string]docSchema `json:"properties"`
	Ref       string               `json:"$ref"`
	Pattern   string               `json:"pattern"`
	AnyOf     []docSchema          `json:"anyOf"`
}

// The document publishes every static form and bound the server holds a
// request member or parameter to: an identity name's and a label's form,
// a work path's 1024 bytes, the 16 paths, scope entries and checkouts,
// the machine, environment and checkout hash forms, a retention of 1 hour
// to 90 days and a receipt deadline from 0.
func TestOpenAPIDeclaresTheMemberBounds(t *testing.T) {
	raw, err := os.ReadFile(contractDoc)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string    `json:"name"`
				In     string    `json:"in"`
				Schema docSchema `json:"schema"`
			} `json:"parameters"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]docSchema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	resolve := func(s docSchema) docSchema {
		for _, c := range s.AnyOf {
			if c.Ref != "" {
				s = c
			}
		}
		if s.Ref != "" {
			return doc.Components.Schemas[strings.TrimPrefix(s.Ref, "#/components/schemas/")]
		}
		return s
	}
	member := func(schema string, path ...string) docSchema {
		s := doc.Components.Schemas[schema]
		for _, p := range path {
			if p == "[]" {
				if s.Items == nil {
					t.Errorf("%s: %s %v has no items", contractDoc, schema, path)
					return docSchema{}
				}
				s = resolve(*s.Items)
				continue
			}
			s = resolve(s.Props[p])
		}
		return s
	}
	param := func(route, in, name string) docSchema {
		for _, op := range doc.Paths[route] {
			for _, prm := range op.Parameters {
				if prm.In == in && prm.Name == name {
					return prm.Schema
				}
			}
		}
		t.Errorf("%s: %s has no %s parameter %s", contractDoc, route, in, name)
		return docSchema{}
	}
	form := func(where string, s docSchema, admits, refuses []string) {
		t.Helper()
		re, err := regexp.Compile(s.Pattern)
		if s.Pattern == "" || err != nil {
			t.Errorf("%s: %s has pattern %q (%v), want one", contractDoc, where, s.Pattern, err)
			return
		}
		for _, v := range admits {
			if !re.MatchString(v) {
				t.Errorf("%s: %s's pattern %q refuses %q", contractDoc, where, s.Pattern, v)
			}
		}
		for _, v := range refuses {
			if re.MatchString(v) {
				t.Errorf("%s: %s's pattern %q admits %q", contractDoc, where, s.Pattern, v)
			}
		}
	}
	bytes := func(where string, s docSchema) {
		t.Helper()
		if s.MaxLength == nil || *s.MaxLength != 1024 {
			t.Errorf("%s: %s maxLength %v, want 1024", contractDoc, where, s.MaxLength)
		}
	}
	count := func(where string, s docSchema) {
		t.Helper()
		if s.MinItems == nil || s.MaxItems == nil || *s.MinItems != 0 || *s.MaxItems != 16 {
			t.Errorf("%s: %s items %v to %v, want 0 to 16", contractDoc, where, s.MinItems, s.MaxItems)
		}
	}
	span := func(where string, s docSchema, lo, hi int64) {
		t.Helper()
		if s.Minimum == nil || s.Maximum == nil || *s.Minimum != lo || *s.Maximum != hi {
			t.Errorf("%s: %s bounds %v to %v, want %d to %d", contractDoc, where, deref(s.Minimum), deref(s.Maximum), lo, hi)
		}
	}
	hex := strings.Repeat("0a", 16)
	names := []string{"alpha", "a1", "my-agent", strings.Repeat("a", 48)}
	notNames := []string{"", "a", "Alpha", "-alpha", "my agent", "a/b", strings.Repeat("a", 49)}
	for _, at := range []struct{ schema, field string }{{"RegisterRequestInput", "name"}, {"ReviveRequestInput", "name"}, {"GrantRequestInput", "label"}} {
		form(at.schema+"'s "+at.field, member(at.schema, at.field), names, append(notNames, "no change"))
	}
	for _, schema := range []string{"PatchMeRequestInput", "IdentityFieldsInput"} {
		form(schema+"'s name", member(schema, "name"), append(names, "no change"), notNames)
	}
	form("revokeDelegate's label", param("/v1/delegates/{label}", "path", "label"), names, notNames)
	for _, schema := range []string{"RegisterRequestInput", "PatchMeRequestInput", "IdentityFieldsInput"} {
		count(schema+"'s paths", member(schema, "paths"))
		bytes(schema+"'s paths item", member(schema, "paths", "[]"))
	}
	for _, list := range []string{"allow_threads", "deny_threads", "allow_agents", "deny_agents"} {
		count("GrantRequestInput's "+list, member("GrantRequestInput", list))
	}
	bytes("GrantRequestInput's allow_threads item", member("GrantRequestInput", "allow_threads", "[]"))
	bytes("GrantRequestInput's deny_threads item", member("GrantRequestInput", "deny_threads", "[]"))
	form("WhereInput's machine", member("WhereInput", "machine"),
		[]string{"", "dmi:" + hex, "macos:" + hex, "windows:" + hex, "machine-id:" + hex},
		[]string{"dmi:xyz", "dmi:" + strings.ToUpper(hex), "other:" + hex, hex})
	form("WhereInput's environment", member("WhereInput", "environment"), []string{"", hex}, []string{"XYZ", hex[1:], strings.ToUpper(hex)})
	count("WhereInput's checkouts", member("WhereInput", "checkouts"))
	for _, field := range []string{"id", "remote"} {
		form("a checkout's "+field, member("WhereInput", "checkouts", "[]", field), []string{hex}, []string{"", "x", strings.ToUpper(hex)})
	}
	bytes("a checkout's repo", member("WhereInput", "checkouts", "[]", "repo"))
	bytes("PostTarget's path", member("PostTarget", "path"))
	bytes("ReserveRequest's path", member("ReserveRequest", "path"))
	span("SettingsRequest's retention_ms", member("SettingsRequest", "retention_ms"), 3_600_000, 7_776_000_000)
	span("PostRequestInput's by_ms", member("PostRequestInput", "by_ms"), 0, math.MaxInt64)
	for _, q := range []struct{ route, name string }{
		{"/v1/threads", "path"},
		{"/v1/history", "path"},
		{"/v1/reservations", "path"},
		{"/v1/follows", "path"},
		{"/v1/agents", "path"},
		{"/v1/agents", "holds"},
		{"/v1/agents", "queued"},
	} {
		bytes(q.route+"'s "+q.name, param(q.route, "query", q.name))
	}
}
