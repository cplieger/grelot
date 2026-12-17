package server

import (
	"cmp"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/httpwire"
)

// minMaxBody is the least cap a row gets, httpwire's own default: a
// derived cap counts no whitespace, which a small body may carry.
const minMaxBody = 64 << 10

// escapedByte is the most JSON spends on one byte of a string: \u00XX
// (RFC 8259 section 7), which Go's encoder writes for <, > and &.
const escapedByte = len(`\u00XX`)

// sized caps each row's request body at the longest one its request type
// takes, never below minMaxBody.
func sized(rows []httpwire.Endpoint) ([]httpwire.Endpoint, error) {
	for i := range rows {
		if rows[i].Request == nil {
			continue
		}
		n, err := bodyBytes(rows[i].Request)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rows[i].Name, err)
		}
		rows[i].MaxBody = max(n, minMaxBody)
	}
	return rows, nil
}

// bodyBytes is the longest compact JSON of a t inside the bounds its types
// declare: every member sent, every list at its Count and every string at
// its Bytes or longest value, each byte escaped. A string or list type
// declaring neither is an error, so no request goes uncapped.
func bodyBytes(t reflect.Type) (int, error) {
	if t == reflect.TypeFor[time.Time]() {
		return len(`""`) + len(time.RFC3339Nano), nil
	}
	z := reflect.Zero(t).Interface()
	switch t.Kind() {
	case reflect.Pointer:
		return bodyBytes(t.Elem())
	case reflect.Struct:
		n, err := membersBytes(t)
		return len("{}") + n, err
	case reflect.Slice:
		c, ok := z.(interface{ Count() (lo, hi int) })
		if !ok {
			return 0, fmt.Errorf("the list %s declares no Count", t)
		}
		_, hi := c.Count()
		e, err := bodyBytes(t.Elem())
		return len("[]") + hi*(e+len(",")), err
	case reflect.String:
		hi, err := stringBytes(z, t)
		return len(`""`) + escapedByte*hi, err
	case reflect.Bool:
		return len("false"), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return len(strconv.FormatInt(math.MinInt64, 10)), nil
	default:
		return 0, fmt.Errorf("%s is no request member type", t)
	}
}

func stringBytes(z any, t reflect.Type) (int, error) {
	if v, ok := z.(interface{ Values() []string }); ok {
		hi := 0
		for _, s := range v.Values() {
			hi = max(hi, len(s))
		}
		return hi, nil
	}
	if b, ok := z.(interface{ Bytes() (lo, hi int) }); ok {
		_, hi := b.Bytes()
		return hi, nil
	}
	return 0, fmt.Errorf("the string %s declares no Bytes", t)
}

// membersBytes is struct t's members, keys and commas included, with an
// embedded struct's members counted as t's own, as encoding/json writes
// them.
func membersBytes(t reflect.Type) (int, error) {
	n := 0
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || !f.IsExported() && !f.Anonymous {
			continue
		}
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		var m int
		var err error
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			m, err = membersBytes(ft)
		} else {
			m, err = bodyBytes(f.Type)
			m += len(`"":,`) + len(cmp.Or(name, f.Name))
		}
		if err != nil {
			return 0, err
		}
		n += m
	}
	return n, nil
}
