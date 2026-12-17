package server

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/v2/internal/wire"
)

// Every row's cap holds the longest request its types take, as
// encoding/json writes it: each string at its bound of <, which it
// escapes to six bytes, and each list at its count bound.
func TestEveryRowTakesItsLargestRequest(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range tb.Endpoints {
		if ep.Request == nil {
			continue
		}
		b, err := json.Marshal(largest(ep.Request).Interface())
		if err != nil {
			t.Fatalf("%s: %v", ep.Name, err)
		}
		if len(b) > ep.MaxBody {
			t.Errorf("%s: its largest request is %d bytes, over its cap of %d", ep.Name, len(b), ep.MaxBody)
		}
	}
}

// largest is the longest value of t its bound methods let a client send.
func largest(t reflect.Type) reflect.Value {
	v := reflect.New(t).Elem()
	z := v.Interface()
	switch t.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(t.Elem()))
		v.Elem().Set(largest(t.Elem()))
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return v
		}
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() && f.Tag.Get("json") != "-" {
				v.Field(i).Set(largest(f.Type))
			}
		}
	case reflect.Slice:
		_, n := z.(interface{ Count() (lo, hi int) }).Count()
		s := reflect.MakeSlice(t, n, n)
		for i := range n {
			s.Index(i).Set(largest(t.Elem()))
		}
		v.Set(s)
	case reflect.String:
		if e, ok := z.(interface{ Values() []string }); ok {
			for _, s := range e.Values() {
				if len(s) > v.Len() {
					v.SetString(s)
				}
			}
			return v
		}
		_, n := z.(interface{ Bytes() (lo, hi int) }).Bytes()
		v.SetString(strings.Repeat("<", n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(math.MinInt64)
	default:
		panic("no largest value of " + t.String())
	}
	return v
}

func TestBodyBytesRefusesAnUnboundedMember(t *testing.T) {
	type loose struct {
		S string `json:"s"`
	}
	for name, typ := range map[string]reflect.Type{
		"a plain string": reflect.TypeFor[loose](),
		"a list with no Count": reflect.TypeFor[struct {
			L []wire.Name `json:"l"`
		}](),
		"a nested struct's plain string": reflect.TypeFor[struct {
			Inner *loose `json:"inner"`
		}](),
		"an embedded struct's plain string": reflect.TypeFor[struct {
			wire.Checkout
			loose
		}](),
	} {
		if n, err := bodyBytes(typ); err == nil {
			t.Errorf("%s answered %d bytes, want an error", name, n)
		}
	}
}
