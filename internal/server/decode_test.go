//go:build !windows

package server

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/internal/wirespec"
)

// docSchemas is docs/openapi.json's components.schemas.
func docSchemas(t *testing.T) (doc, schemas map[string]any) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, doc["components"].(map[string]any)["schemas"].(map[string]any)
}

// schemaRef is the component a property's schema names, through a
// nullable anyOf or an array's items; "" for none.
func schemaRef(s map[string]any) string {
	if ref, ok := s["$ref"].(string); ok {
		return strings.TrimPrefix(ref, "#/components/schemas/")
	}
	if items, ok := s["items"].(map[string]any); ok {
		return schemaRef(items)
	}
	if alts, ok := s["anyOf"].([]any); ok {
		for _, a := range alts {
			if r := schemaRef(a.(map[string]any)); r != "" {
				return r
			}
		}
	}
	return ""
}

func isArray(s map[string]any) bool {
	_, ok := s["items"]
	return ok
}

// docRequired is every required member of the object schema named name,
// and of each object schema below it, dotted, a list element as *.
func docRequired(schemas map[string]any, name, prefix string, out map[string]bool) {
	s, _ := schemas[name].(map[string]any)
	props, _ := s["properties"].(map[string]any)
	req, _ := s["required"].([]any)
	for _, r := range req {
		out[prefix+r.(string)] = true
	}
	for _, key := range slices.Sorted(maps.Keys(props)) {
		p := props[key].(map[string]any)
		ref := schemaRef(p)
		if ref == "" {
			continue
		}
		next := prefix + key + "."
		if isArray(p) {
			next += "*."
		}
		docRequired(schemas, ref, next, out)
	}
}

// serverRequired is what decode refuses as left out of t, in the same
// form.
func serverRequired(ms []member, prefix string, out map[string]bool) {
	for _, m := range ms {
		if m.required {
			out[prefix+m.name] = true
		}
		next := prefix + m.name + "."
		for m.elem != nil {
			m, next = *m.elem, next+"*."
		}
		serverRequired(m.nested, next, out)
	}
}

// Every row's request body: the members decode refuses as left out are
// the members the document marks required, at every depth.
func TestRequestMembers_matchTheDocument(t *testing.T) {
	doc, schemas := docSchemas(t)
	paths := doc["paths"].(map[string]any)
	for i := range wire.Routes {
		row := wire.Routes[i]
		s, _ := wirespec.Lookup(row.Name)
		if s.Request == nil {
			continue
		}
		op := paths[row.Path].(map[string]any)[strings.ToLower(row.Method)].(map[string]any)
		body := op["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)
		ref := schemaRef(body["schema"].(map[string]any))
		want, got := map[string]bool{}, map[string]bool{}
		docRequired(schemas, ref, "", want)
		serverRequired(membersOf(s.Request), "", got)
		if !maps.Equal(got, want) {
			t.Errorf("%s (%s): decode requires %v, the document %v", row.Name, s.Request, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
		}
	}
}

type decodeLeaf struct {
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`
}

type decodeBase struct {
	Base string `json:"base"`
}

type decodeBody struct {
	decodeBase
	Opt    *decodeLeaf           `json:"opt"`
	Name   string                `json:"name"`
	Leaves []decodeLeaf          `json:"leaves,omitempty"`
	Tags   []string              `json:"tags,omitempty"`
	Waits  []wire.StandingWaitMS `json:"waits,omitempty"`
	Raw    json.RawMessage       `json:"raw,omitempty"`
	Count  int64                 `json:"count"`
	Inner  decodeLeaf            `json:"inner"`
	Maybe  bool                  `json:"maybe,omitempty"`
	Wait   wire.StandingWaitMS   `json:"wait,omitempty"`
	Rev    uint64                `json:"rev,omitempty"`
}

// fieldList is err's refused fields as field:code.
func fieldList(t *testing.T, err error) []string {
	t.Helper()
	var ae *apiError
	if !errors.As(err, &ae) {
		t.Fatalf("%v is no refusal", err)
	}
	out := []string{}
	for _, f := range ae.fields {
		out = append(out, f.Field+":"+string(f.Code))
	}
	return out
}

func TestDecode_refusesAMemberOfTheWrongTypeOrLeftOut(t *testing.T) {
	const whole = `"base":"b","name":"n","count":1,"inner":{"id":"i"}`
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"every required member sent", `{` + whole + `}`, nil},
		{"nothing sent", `{}`, []string{"base:required", "name:required", "count:required", "inner:required"}},
		{"an embedded member left out", `{"name":"n","count":1,"inner":{"id":"i"}}`, []string{"base:required"}},
		{"a nested member left out", `{"base":"b","name":"n","count":1,"inner":{}}`, []string{"inner.id:required"}},
		{"an absent optional parent", `{` + whole + `,"opt":null}`, nil},
		{"a present optional parent", `{` + whole + `,"opt":{"note":"x"}}`, []string{"opt.id:required"}},
		{"a list element's member", `{` + whole + `,"leaves":[{"id":"a"},{}]}`, []string{"leaves.1.id:required"}},
		{"a required member sent as null", `{"base":"b","name":null,"count":1,"inner":{"id":"i"}}`, []string{"name:wrong_type"}},
		{"a text count", `{"base":"b","name":"n","count":"1","inner":{"id":"i"}}`, []string{"count:wrong_type"}},
		{"a number in a list element", `{` + whole + `,"leaves":[{"id":3}]}`, []string{"leaves.0.id:wrong_type"}},
		{"every refused member at once", `{"name":3,"count":"x"}`, []string{"base:required", "name:wrong_type", "count:wrong_type", "inner:required"}},
		{"two wrong members and a nested one", `{"base":1,"name":"n","count":true,"inner":{"id":2}}`, []string{"base:wrong_type", "count:wrong_type", "inner.id:wrong_type"}},
		{"a nested member that is not an object", `{"base":"b","name":"n","count":1,"inner":5}`, []string{"inner:wrong_type"}},
		{"a list that is not an array", `{` + whole + `,"leaves":{"id":"a"}}`, []string{"leaves:wrong_type"}},
		{"a null list element", `{` + whole + `,"leaves":[null]}`, []string{"leaves.0:wrong_type"}},
		{"a list element that is not an object", `{` + whole + `,"leaves":[{"id":"a"},5,{}]}`, []string{"leaves.1:wrong_type", "leaves.2.id:required"}},
		{"a text list", `{` + whole + `,"tags":["a","b"]}`, nil},
		{"an empty text list", `{` + whole + `,"tags":[]}`, nil},
		{"a null text list element", `{` + whole + `,"tags":[null]}`, []string{"tags.0:wrong_type"}},
		{"a text list element of another type", `{` + whole + `,"tags":["a",1,{}]}`, []string{"tags.1:wrong_type", "tags.2:wrong_type"}},
		{"a text list that is not an array", `{` + whole + `,"tags":"a"}`, []string{"tags:wrong_type"}},
		{"ranged list elements outside their bounds", `{` + whole + `,"waits":[5000,0,1.5]}`, []string{"waits.1:out_of_range", "waits.2:wrong_type"}},
		{"a raw member holding a null element", `{` + whole + `,"raw":[null]}`, nil},
		{"an optional member of the wrong type", `{` + whole + `,"maybe":"yes"}`, []string{"maybe:wrong_type"}},
		{"a member's key in another case", `{` + whole + `,"Maybe":"yes"}`, nil},
		{"a ranged member at its bounds", `{` + whole + `,"wait":55000}`, nil},
		{"a ranged member under its bounds", `{` + whole + `,"wait":0}`, []string{"wait:out_of_range"}},
		{"a ranged member over its bounds", `{` + whole + `,"wait":55001}`, []string{"wait:out_of_range"}},
		{"a ranged member with spaces around it", `{` + whole + `,"wait": 0 }`, []string{"wait:out_of_range"}},
		{"a negative ranged member", `{` + whole + `,"wait":-1}`, []string{"wait:out_of_range"}},
		{"a ranged member that is not whole", `{` + whole + `,"wait":1.5}`, []string{"wait:wrong_type"}},
		{"a ranged member sent as text", `{` + whole + `,"wait":"5"}`, []string{"wait:wrong_type"}},
		{"a ranged member with another refused", `{"base":"b","name":3,"count":1,"inner":{"id":"i"},"wait":0}`, []string{"name:wrong_type", "wait:out_of_range"}},
		{"a count at its type's bounds", `{"base":"b","name":"n","count":-9223372036854775808,"inner":{"id":"i"},"rev":18446744073709551615}`, nil},
		{"a count past its type", `{"base":"b","name":"n","count":9223372036854775808,"inner":{"id":"i"}}`, []string{"count:out_of_range"}},
		{"a count under its type", `{"base":"b","name":"n","count":-99999999999999999999,"inner":{"id":"i"}}`, []string{"count:out_of_range"}},
		{"a count in exponent form", `{"base":"b","name":"n","count":1e2,"inner":{"id":"i"}}`, []string{"count:wrong_type"}},
		{"a ranged member past int64", `{` + whole + `,"wait":99999999999999999999}`, []string{"wait:out_of_range"}},
		{"an unsigned member past its type", `{` + whole + `,"rev":18446744073709551616}`, []string{"rev:out_of_range"}},
		{"a negative unsigned member", `{` + whole + `,"rev":-1}`, []string{"rev:out_of_range"}},
		{"an unsigned member sent as -0", `{` + whole + `,"rev":-0}`, []string{"rev:wrong_type"}},
		{"an array body", `[1]`, []string{}},
		{"a null body", `null`, []string{}},
		{"a string body", `"x"`, []string{}},
		{"a malformed body", `{"name":`, []string{}},
		{"a second value", `{` + whole + `} {}`, []string{}},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			var v decodeBody
			err := decode(r, &v)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("decode: %v, want none", err)
				}
				return
			}
			if got := fieldList(t, err); !slices.Equal(got, tc.want) {
				t.Errorf("fields %v, want %v", got, tc.want)
			}
			var ae *apiError
			if errors.As(err, &ae); ae.code != "invalid" || strings.Contains(ae.msg, "decodeBody") || strings.Contains(ae.msg, "int64") {
				t.Errorf("refusal %s %q, want invalid naming no Go type", ae.code, ae.msg)
			}
		})
	}
}

// A key that matches a member only in another case is an unknown key,
// so the member keeps the value sent under its own name.
func TestDecode_readsAMemberByItsExactName(t *testing.T) {
	const whole = `"base":"b","name":"n","inner":{"id":"i"}`
	for _, tc := range []struct {
		name, body  string
		count, wait int64
	}{
		{"a ranged member and its cased key", `{` + whole + `,"count":1,"wait":5000,"WAIT":0}`, 1, 5000},
		{"an integer member and its cased key", `{` + whole + `,"count":1,"COUNT":"x"}`, 1, 0},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			var v decodeBody
			if err := decode(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), &v); err != nil {
				t.Fatalf("decode: %v, want none", err)
			}
			if v.Count != tc.count || int64(v.Wait) != tc.wait {
				t.Errorf("count %d, wait %d; want %d, %d", v.Count, v.Wait, tc.count, tc.wait)
			}
		})
	}
}

// A list of leaves the walk takes decodes element for element.
func TestDecode_keepsEveryElementOfAListOfLeaves(t *testing.T) {
	body := `{"base":"b","name":"n","count":1,"inner":{"id":"i"},"tags":["/workspace/a",""],"waits":[1,55000]}`
	var v decodeBody
	if err := decode(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), &v); err != nil {
		t.Fatalf("decode: %v, want none", err)
	}
	if !slices.Equal(v.Tags, []string{"/workspace/a", ""}) || !slices.Equal(v.Waits, []wire.StandingWaitMS{1, wire.MaxWaitMS}) {
		t.Errorf("tags %q, waits %v; want [/workspace/a \"\"], [1 %d]", v.Tags, v.Waits, wire.MaxWaitMS)
	}
}

// A ranged member outside its bounds carries the bounds its type
// declares, which its sentence names too.
func TestDecode_refusesARangedMemberWithItsBounds(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"base":"b","name":"n","count":1,"inner":{"id":"i"},"wait":0}`))
	var v decodeBody
	var ae *apiError
	if !errors.As(decode(r, &v), &ae) || len(ae.fields) != 1 {
		t.Fatalf("decode refused %+v, want one field", ae)
	}
	f := ae.fields[0]
	if f.Min == nil || f.Max == nil || *f.Min != 1 || *f.Max != wire.MaxWaitMS {
		t.Errorf("wait's bounds %s to %s, want 1 to %d", boundText(f.Min), boundText(f.Max), wire.MaxWaitMS)
	}
	if want := "wait must be 1 to 55000"; ae.msg != want {
		t.Errorf("sentence %q, want %q", ae.msg, want)
	}
}

func boundText(p *int64) string {
	if p == nil {
		return "none"
	}
	return strconv.FormatInt(*p, 10)
}

// A whole number past what its member's type holds is out_of_range with
// that type's bounds: a ranged type's own, else its integer kind's, with
// max left out where it is past int64's.
func TestDecode_refusesANumberPastItsTypeWithTheTypesBounds(t *testing.T) {
	const whole = `"base":"b","name":"n","inner":{"id":"i"}`
	for _, tc := range []struct {
		name, body, sentence string
		lo                   int64
		hi                   *int64
	}{
		{"a count past int64", `{` + whole + `,"count":99999999999999999999}`, "count must be -9223372036854775808 to 9223372036854775807", math.MinInt64, new(int64(math.MaxInt64))},
		{"a ranged wait past int64", `{` + whole + `,"count":1,"wait":99999999999999999999}`, "wait must be 1 to 55000", 1, new(int64(wire.MaxWaitMS))},
		{"a negative unsigned rev", `{` + whole + `,"count":1,"rev":-1}`, "rev must be 0 to 18446744073709551615", 0, nil},
		{"an unsigned rev past uint64", `{` + whole + `,"count":1,"rev":18446744073709551616}`, "rev must be 0 to 18446744073709551615", 0, nil},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			var v decodeBody
			var ae *apiError
			if !errors.As(decode(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), &v), &ae) || len(ae.fields) != 1 {
				t.Fatalf("decode refused %+v, want one field", ae)
			}
			f := ae.fields[0]
			if f.Code != wire.FieldOutOfRange || f.Min == nil || *f.Min != tc.lo {
				t.Errorf("field error %s %s min %s, want out_of_range with min %d", f.Field, f.Code, boundText(f.Min), tc.lo)
			}
			if got, want := boundText(f.Max), boundText(tc.hi); got != want {
				t.Errorf("max %s, want %s", got, want)
			}
			if ae.msg != tc.sentence {
				t.Errorf("sentence %q, want %q", ae.msg, tc.sentence)
			}
		})
	}
}
