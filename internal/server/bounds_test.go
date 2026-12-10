//go:build fixture

package server

import (
	"encoding"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
	"github.com/cplieger/grelot/v2/internal/wire"
)

type (
	ranger    interface{ Range() (lo, hi int64) }
	byteBound interface{ MaxBytes() int }
	counter   interface{ Count() (lo, hi int) }
	itemBound interface{ MaxItems() int }
)

// bound is one statically bounded member of a row's request.
type bound struct {
	t    reflect.Type
	path []string
}

func (b bound) name() string { return strings.Join(b.path, ".") }

func isBounded(t reflect.Type) bool {
	return slices.ContainsFunc([]reflect.Type{reflect.TypeFor[ranger](), reflect.TypeFor[byteBound](), reflect.TypeFor[counter](), reflect.TypeFor[itemBound]()}, t.Implements)
}

// bounds walks t's JSON members, embedded structs flattened and nested
// structs followed, answering each bounded one.
func bounds(t reflect.Type, prefix []string) []bound {
	var out []bound
	for f := range t.Fields() {
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && ft.Kind() == reflect.Struct {
			out = append(out, bounds(ft, prefix)...)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" || name == "" {
			continue
		}
		path := append(append([]string{}, prefix...), name)
		if v, ok := clearableValue(ft); ok {
			ft = v
		}
		switch {
		case isBounded(ft):
			out = append(out, bound{t: ft, path: path})
		case ft.Kind() == reflect.Struct && !reflect.PointerTo(ft).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) &&
			!reflect.PointerTo(ft).Implements(reflect.TypeFor[json.Unmarshaler]()):
			out = append(out, bounds(ft, path)...)
		}
	}
	return out
}

// clearableValue answers the type a wire.Clearable field holds, whose
// bound the document publishes and the binder holds on the field itself.
func clearableValue(t reflect.Type) (reflect.Type, bool) {
	if t.PkgPath() != reflect.TypeFor[wire.Text]().PkgPath() || !strings.HasPrefix(t.Name(), "Clearable[") {
		return nil, false
	}
	f, _ := t.FieldByName("Value")
	return f.Type, true
}

// past answers a JSON value past b's bound, false when b's bound has none
// a test can build (a count of struct items).
func past(b bound) (any, bool) {
	v := reflect.New(b.t).Elem().Interface()
	switch x := v.(type) {
	case ranger:
		_, hi := x.Range()
		return hi + 1, true
	case byteBound:
		return strings.Repeat("a", x.MaxBytes()+1), true
	case counter:
		_, hi := x.Count()
		items := make([]any, hi+1)
		switch b.t.Elem().Kind() {
		case reflect.String:
			for i := range items {
				items[i] = "/workspace/a" + strconv.Itoa(i)
			}
		case reflect.Uint64:
			for i := range items {
				items[i] = i + 1
			}
		default:
			return nil, false
		}
		return items, true
	}
	return nil, false
}

// docSchema follows a schema's $ref and its nullable wrapper.
func docSchema(doc, s map[string]any) map[string]any {
	for {
		if ref, ok := s["$ref"].(string); ok {
			name := strings.TrimPrefix(ref, "#/components/schemas/")
			s = doc["components"].(map[string]any)["schemas"].(map[string]any)[name].(map[string]any)
			continue
		}
		for _, k := range []string{"anyOf", "oneOf", "allOf"} {
			if alts, ok := s[k].([]any); ok {
				for _, a := range alts {
					if m := a.(map[string]any); m["type"] != "null" {
						s = m
						break
					}
				}
			}
		}
		if _, ok := s["$ref"]; !ok {
			return s
		}
	}
}

func number(s map[string]any, k string) (int64, bool) {
	f, ok := s[k].(float64)
	return int64(f), ok
}

// published checks that schema s publishes b's bound.
func published(t *testing.T, at string, b bound, s map[string]any) {
	t.Helper()
	v := reflect.New(b.t).Elem().Interface()
	want := map[string]int64{}
	switch x := v.(type) {
	case ranger:
		want["minimum"], want["maximum"] = x.Range()
	case byteBound:
		want["maxLength"] = int64(x.MaxBytes())
	case counter:
		lo, hi := x.Count()
		want["minItems"], want["maxItems"] = int64(lo), int64(hi)
		if lo == 0 {
			delete(want, "minItems")
		}
	case itemBound:
		want["maxItems"] = int64(x.MaxItems())
	}
	if s["type"] == "array" && b.t.Kind() != reflect.Slice {
		s = s["items"].(map[string]any)
	}
	// An enum's members are its bound: the document lists them.
	if members, ok := s["enum"].([]any); ok && want["maxLength"] > 0 {
		for _, m := range members {
			if int64(len(m.(string))) > want["maxLength"] {
				t.Errorf("%s: enum member %q is past the %d bytes the type takes", at, m, want["maxLength"])
			}
		}
		delete(want, "maxLength")
	}
	for k, w := range want {
		if got, ok := number(s, k); !ok || got != w {
			t.Errorf("%s: %s %v in the document, want %d", at, k, s[k], w)
		}
	}
}

var pathParam = regexp.MustCompile(`\{[^}]+\}`)

// boundRequest answers a request to ep whose only member set is value at
// b, as a principal ep admits.
func boundRequest(t *testing.T, ep *httpwire.Endpoint, part string, b bound, value any, n int) *http.Request {
	target := "/api/v1" + pathParam.ReplaceAllString(ep.Path, "1")
	var body any
	switch part {
	case "query":
		q := url.Values{}
		if items, ok := value.([]any); ok {
			for _, it := range items {
				q.Add(b.name(), fmt.Sprint(it))
			}
		} else {
			q.Set(b.name(), fmt.Sprint(value))
		}
		target += "?" + q.Encode()
	case "body":
		m := map[string]any{}
		at := m
		for _, p := range b.path[:len(b.path)-1] {
			next := map[string]any{}
			at[p], at = next, next
		}
		at[b.path[len(b.path)-1]] = value
		body = m
	}
	// Each request is its own key, so the key rate refuses none.
	p, session := "key b"+strconv.Itoa(n), "s-ada"
	if ep.Access.Class == httpwire.Session {
		p, session = "session s1", ""
	}
	r := req(t, ep.Method, target, p, session, body)
	if ep.Keyed {
		r = keyed(r, "bound")
	}
	if ep.IfMatch {
		r.Header.Set("If-Match", `"`+httpwire.Tag{Open: testOpen, Rev: 1}.String()+`"`)
	}
	return r
}

// PR-6's train-1 half: every static bound of every row is published in
// the document and refused at decode as a fields[] item; a path bound is
// published only, since a path past it matches no row.
func TestStaticBounds(t *testing.T) {
	h := newTaskHarness(t)
	var doc map[string]any
	if err := json.Unmarshal(docs.OpenAPI, &doc); err != nil {
		t.Fatal(err)
	}
	tb := h.api.Table()
	seen := 0
	for i := range tb.Endpoints {
		ep := &tb.Endpoints[i]
		op := doc["paths"].(map[string]any)[tb.Prefix+ep.Path].(map[string]any)[strings.ToLower(ep.Method)].(map[string]any)
		parts := map[string]reflect.Type{"path": ep.Params, "query": ep.Query, "body": ep.Request}
		for part, typ := range parts {
			if typ == nil {
				continue
			}
			for _, b := range bounds(typ, nil) {
				seen++
				at := fmt.Sprintf("%s %s %s", ep.Name, part, b.name())
				t.Run(strings.ReplaceAll(at, " ", "_"), func(t *testing.T) {
					published(t, at, b, memberSchema(t, doc, op, part, b))
					value, ok := past(b)
					if part == "path" || !ok {
						return
					}
					h.ids.acts[binding{"b" + strconv.Itoa(seen), "s-ada"}] = 2
					rec := h.serve(boundRequest(t, ep, part, b, value, seen))
					env := envelope(t, rec)
					if ep.List && b.name() == "cursor" {
						// httpwire refuses a cursor past its length before
						// opening it (docs/wire.md "Lists").
						if rec.Code != http.StatusBadRequest || env.Code != "cursor_invalid" {
							t.Errorf("%s past its bound answered %d %s, want 400 cursor_invalid", at, rec.Code, env.Code)
						}
						return
					}
					if rec.Code != http.StatusBadRequest || !hasField(env, b.name(), FieldRange) {
						t.Errorf("%s past its bound answered %d %s %+v, want 400 with a %s range field", at, rec.Code, env.Code, env.Fields, b.name())
					}
				})
			}
		}
	}
	if seen < 30 {
		t.Errorf("%d bounded members found, want every row's", seen)
	}
}

// memberSchema answers the document's schema for b in op's part.
func memberSchema(t *testing.T, doc, op map[string]any, part string, b bound) map[string]any {
	t.Helper()
	if part == "body" {
		s := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		for _, p := range b.path {
			s = docSchema(doc, s)
			m, ok := s["properties"].(map[string]any)[p].(map[string]any)
			if !ok {
				t.Fatalf("the document has no body member %s", b.name())
			}
			s = m
		}
		return docSchema(doc, s)
	}
	in := part
	for _, p := range op["parameters"].([]any) {
		m := p.(map[string]any)
		if m["in"] == in && m["name"] == b.name() {
			return docSchema(doc, m["schema"].(map[string]any))
		}
	}
	t.Fatalf("the document has no %s parameter %s", in, b.name())
	return nil
}
