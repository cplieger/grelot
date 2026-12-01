//go:build !windows

package server

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/internal/wirespec"
)

// routeInputs is every Params and Query type the wire.Routes rows' specs
// declare, by route and role.
func routeInputs() map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := range wire.Routes {
		name := wire.Routes[i].Name
		s, _ := wirespec.Lookup(name)
		if s.Params != nil {
			out[name+"_params"] = s.Params
		}
		if s.Query != nil {
			out[name+"_query"] = s.Query
		}
	}
	return out
}

// instant is the type the document writes as an optional RFC 3339
// date-time.
var instant = reflect.TypeFor[*time.Time]()

// sent is the text the test sends for a field of type t: an RFC 3339
// instant for a date-time, 7 for the rest.
func sent(t reflect.Type) string {
	if t == instant {
		return "2026-11-16T14:28:30+01:00"
	}
	return "77"
}

// asSent is a bound field's value in the form sent wrote it.
func asSent(fv reflect.Value) string {
	if t, ok := reflect.TypeAssert[*time.Time](fv); ok && t != nil {
		return t.Format(time.RFC3339)
	}
	return fmt.Sprint(fv.Interface())
}

// leafFields is typ's fields as the document publishes them, an embedded
// struct's fields in its place.
func leafFields(typ reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for _, f := range reflect.VisibleFields(typ) {
		if !f.Anonymous {
			out = append(out, f)
		}
	}
	return out
}

// jsonName is the name the generated client sends a field under.
func jsonName(f *reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	return name
}

func TestBind_everyRouteInputIsFilledByItsJSONTags(t *testing.T) {
	for name, typ := range routeInputs() {
		t.Run(name, func(t *testing.T) {
			query := map[string]string{}
			for _, f := range leafFields(typ) {
				query[jsonName(&f)] = sent(f.Type)
			}
			v := reflect.New(typ).Elem()
			if err := bindFields(v, func(k string) string { return query[k] }); err != nil {
				t.Fatalf("bind %v: %v", query, err)
			}
			for _, f := range leafFields(typ) {
				if got, want := asSent(v.FieldByIndex(f.Index)), sent(f.Type); got != want {
					t.Errorf("%s (sent as %q) = %q, want %q", f.Name, jsonName(&f), got, want)
				}
			}
		})
	}
}

// rangedType is the wire integer types that publish their bounds.
var rangedType = reflect.TypeFor[ranged]()

// refusedAs binds typ with only tag sent, as v, and checks the answer is
// one field error naming tag with code; it returns that error.
func refusedAs(t *testing.T, typ reflect.Type, tag, v string, code wire.FieldCode) wire.FieldError {
	t.Helper()
	err := bindFields(reflect.New(typ).Elem(), func(k string) string {
		if k == tag {
			return v
		}
		return ""
	})
	var ae *apiError
	if !errors.As(err, &ae) || string(ae.code) != wire.ErrInvalid.Code || len(ae.fields) != 1 {
		t.Fatalf("err %v, want invalid with one field error", err)
	}
	if fe := ae.fields[0]; fe.Field != tag || fe.Code != code {
		t.Errorf("field error %s %s, want %s %s", fe.Field, fe.Code, tag, code)
	}
	return ae.fields[0]
}

func TestBind_anInstantThatIsNotRFC3339IsWrongType(t *testing.T) {
	cases := 0
	for name, typ := range routeInputs() {
		for _, f := range leafFields(typ) {
			if f.Type != instant {
				continue
			}
			cases++
			tag := jsonName(&f)
			t.Run(name+"_"+tag, func(t *testing.T) {
				refusedAs(t, typ, tag, "2026-11-16", wire.FieldWrongType)
			})
		}
	}
	if cases == 0 {
		t.Fatal("no route input declares a date-time field; delete this test with setField's *time.Time arm")
	}
}

func TestBind_aRangedValueThatIsNotAWholeNumberIsWrongType(t *testing.T) {
	cases := 0
	for name, typ := range routeInputs() {
		for _, f := range leafFields(typ) {
			if !f.Type.Implements(rangedType) {
				continue
			}
			tag := jsonName(&f)
			for _, v := range []string{"x", "1.5", "1e2"} {
				cases++
				t.Run(name+"_"+tag+"="+v, func(t *testing.T) {
					if fe := refusedAs(t, typ, tag, v, wire.FieldWrongType); fe.Min != nil || fe.Max != nil {
						t.Errorf("field error bounds %s..%s, want none on a value that is not a number", boundText(fe.Min), boundText(fe.Max))
					}
				})
			}
		}
	}
	if cases == 0 {
		t.Fatal("no route input declares a ranged field; delete this test with setField's ranged arm")
	}
}

func TestBind_aRangedNumberOutsideItsBoundsIsOutOfRange(t *testing.T) {
	cases := 0
	for name, typ := range routeInputs() {
		for _, f := range leafFields(typ) {
			if !f.Type.Implements(rangedType) {
				continue
			}
			lo, hi := reflect.Zero(f.Type).Interface().(ranged).Range()
			tag := jsonName(&f)
			outside := []string{strconv.FormatInt(lo-1, 10), "9223372036854775808", "99999999999999999999", "-9223372036854775809"}
			if hi < math.MaxInt64 {
				outside = append(outside, strconv.FormatInt(hi+1, 10))
			}
			for _, v := range outside {
				cases++
				t.Run(name+"_"+tag+"="+v, func(t *testing.T) {
					fe := refusedAs(t, typ, tag, v, wire.FieldOutOfRange)
					if fe.Min == nil || fe.Max == nil || *fe.Min != lo || *fe.Max != hi {
						t.Errorf("field error bounds %s..%s, want %d..%d", boundText(fe.Min), boundText(fe.Max), lo, hi)
					}
				})
			}
		}
	}
	if cases == 0 {
		t.Fatal("no route input declares a ranged field; delete this test with setField's ranged arm")
	}
}

func TestBind_namesEveryRefusedFieldInTheDocumentsOrder(t *testing.T) {
	query := map[string]string{"thread": "0", "until": "x", "limit": "abc", "since": "2026-11-16"}
	err := bindFields(reflect.New(reflect.TypeFor[wire.HistoryQuery]()).Elem(), func(k string) string { return query[k] })
	var ae *apiError
	if !errors.As(err, &ae) {
		t.Fatalf("err %v, want an invalid naming its fields", err)
	}
	got := make([]string, len(ae.fields))
	for i, fe := range ae.fields {
		got[i] = fe.Field + ":" + string(fe.Code)
	}
	want := []string{"since:wrong_type", "until:wrong_type", "limit:wrong_type", "thread:out_of_range"}
	if !slices.Equal(got, want) {
		t.Errorf("fields %v, want %v", got, want)
	}
}

func TestRangeRefusal_namesBothBounds(t *testing.T) {
	for _, tc := range []struct {
		lo, hi int64
		want   string
	}{{1, 200, "limit must be 1 to 200"}, {1, math.MaxInt64, "limit must be 1 to 9223372036854775807"}} {
		if got := rangeRefusal("limit", tc.lo, tc.hi).Error(); got != tc.want {
			t.Errorf("rangeRefusal(%d, %d) = %q, want %q", tc.lo, tc.hi, got, tc.want)
		}
	}
}

func TestPathIDs_refuse0WithItsFieldError(t *testing.T) {
	h := newSignedIn(t)
	h.mustRegister(sessA, "alpha")
	for _, c := range []struct {
		method, path string
		web          bool
	}{
		{http.MethodGet, "/v1/messages/0/receipts", false},
		{http.MethodPatch, "/v1/reservations/0", false},
		{http.MethodDelete, "/v1/reservations/0", false},
		{http.MethodGet, "/v1/conversations/0", true},
		{http.MethodGet, "/v1/conversations/0/posts", true},
		{http.MethodPost, "/v1/conversations/0/read", true},
		{http.MethodGet, "/v1/messages/0/receipts", true},
	} {
		t.Run(c.method+strings.ReplaceAll(c.path, "/", "_"), func(t *testing.T) {
			var r *response
			if c.web {
				r = h.person(c.method, c.path, map[string]any{}, noKey)
			} else {
				r = h.as(sessA, c.method, c.path, map[string]any{})
			}
			fields, _ := r.body["fields"].([]any)
			var f map[string]any
			if len(fields) == 1 {
				f, _ = fields[0].(map[string]any)
			}
			if r.status != http.StatusBadRequest || r.str("code") != "invalid" || f["field"] != "id" ||
				f["code"] != "out_of_range" || fmt.Sprint(f["min"]) != "1" {
				t.Errorf("%d %s, want 400 invalid naming id out_of_range from 1", r.status, r.raw)
			}
		})
	}
}
