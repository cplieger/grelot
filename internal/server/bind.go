//go:build !windows

package server

import (
	"errors"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// ranged is a wire integer type that publishes its bounds.
type ranged interface{ Range() (lo, hi int64) }

// rangedOf is t's bounds, or those of the type t points to.
func rangedOf(t reflect.Type) (ranged, bool) {
	return reflect.TypeAssert[ranged](reflect.Zero(deref(t)))
}

// deref is the type t points to, or t.
func deref(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		return t.Elem()
	}
	return t
}

// pathParams reads a route's Params struct from r's path wildcards, each
// field by its json tag, the name the document publishes.
func pathParams[T any](r *http.Request) (T, error) { return bind[T](r.PathValue) }

// queryParams reads a route's Query struct from r's query string, each
// field by its json tag, the name the document publishes.
func queryParams[T any](r *http.Request) (T, error) { return bind[T](r.URL.Query().Get) }

func bind[T any](get func(string) string) (T, error) {
	var out T
	err := bindFields(reflect.ValueOf(&out).Elem(), get)
	return out, err
}

// bindFields fills each field of the struct v from get, keyed by the
// field's json tag name, and an embedded struct's fields as its own, as
// encoding/json and the document flatten them; an empty value leaves the
// field zero, so an optional instant is a pointer that stays nil. It
// refuses every value it cannot take with one invalid naming each, in
// field order. It panics on a field kind setField cannot fill, so a wire
// type it misses fails the server's tests rather than a request.
func bindFields(v reflect.Value, get func(string) string) error {
	var msgs []string
	var fields []wire.FieldError
	collect(v, get, &msgs, &fields)
	if len(fields) == 0 {
		return nil
	}
	return fieldRefusal(strings.Join(msgs, "; "), fields...)
}

func collect(v reflect.Value, get func(string) string, msgs *[]string, fields *[]wire.FieldError) {
	for f, fv := range v.Fields() {
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			collect(fv, get, msgs, fields)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		s := get(name)
		if s == "" {
			continue
		}
		ok, refused := setField(fv, name, s)
		if !ok {
			panic("server: cannot bind " + v.Type().Name() + "." + f.Name + " of kind " + f.Type.Kind().String())
		}
		if refused != nil {
			*msgs = append(*msgs, refused.msg)
			*fields = append(*fields, refused.fields...)
		}
	}
}

// setField fills fv from s, the value sent under name: a *time.Time from
// an RFC 3339 instant, a ranged type from a whole number within its
// bounds, a string kind as sent. It reports false for a kind it cannot
// fill, and refuses a value it cannot take.
func setField(fv reflect.Value, name, s string) (bool, *apiError) {
	if fv.Type() == reflect.TypeFor[*time.Time]() {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return true, wrongType(name, "an RFC 3339 instant")
		}
		fv.Set(reflect.ValueOf(&at))
		return true, nil
	}
	if rg, ok := reflect.TypeAssert[ranged](fv); ok && (fv.CanInt() || fv.CanUint()) {
		return true, setRanged(fv, rg, name, s)
	}
	if fv.Kind() != reflect.String {
		return false, nil
	}
	fv.SetString(s)
	return true, nil
}

// setRanged fills fv, of a ranged type, from s, a whole number within
// the type's bounds. Convert, rather than SetUint, fills an unsigned type,
// whose bounds start at 1, so n is never negative there.
func setRanged(fv reflect.Value, rg ranged, name, s string) *apiError {
	n, refused := wholeIn(rg, name, s)
	if refused != nil {
		return refused
	}
	fv.Set(reflect.ValueOf(n).Convert(fv.Type()))
	return nil
}

// wholeIn reads s, sent as name, as a whole number within rg's bounds;
// one past int64 is outside them too.
func wholeIn(rg ranged, name, s string) (int64, *apiError) {
	lo, hi := rg.Range()
	n, err := strconv.ParseInt(s, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		return 0, rangeRefusal(name, lo, hi)
	case err != nil:
		return 0, wrongType(name, "a whole number")
	case n < lo || n > hi:
		return 0, rangeRefusal(name, lo, hi)
	}
	return n, nil
}

// fitsKind refuses s, sent as name for a member of integer kind t, unless
// it is a whole number t holds; one past t's bounds is out_of_range with
// them. An unsigned kind takes no minus sign, -0 included, as
// encoding/json reads it.
func fitsKind(t reflect.Type, name, s string) *apiError {
	short := 64 - t.Bits()
	if t.Kind() < reflect.Uint || t.Kind() > reflect.Uintptr {
		_, err := strconv.ParseInt(s, 10, t.Bits())
		switch {
		case errors.Is(err, strconv.ErrRange):
			return rangeRefusal(name, math.MinInt64>>short, math.MaxInt64>>short)
		case err != nil:
			return wrongType(name, "a whole number")
		}
		return nil
	}
	_, err := strconv.ParseUint(s, 10, t.Bits())
	if err == nil {
		return nil
	}
	if n, nerr := strconv.ParseInt(s, 10, 64); errors.Is(err, strconv.ErrRange) || n < 0 || errors.Is(nerr, strconv.ErrRange) {
		return unsignedRefusal(name, uint64(math.MaxUint64)>>short)
	}
	return wrongType(name, "a whole number")
}

// wrongType refuses name's value, which is not what the document
// declares.
func wrongType(name, want string) *apiError {
	return fieldRefusal(name+" must be "+want, wire.FieldError{Field: name, Code: wire.FieldWrongType})
}

// rangeRefusal refuses name's value outside lo to hi, the bounds the
// document publishes for it.
func rangeRefusal(name string, lo, hi int64) *apiError {
	return fieldRefusal(name+" must be "+strconv.FormatInt(lo, 10)+" to "+strconv.FormatInt(hi, 10),
		wire.FieldError{Field: name, Code: wire.FieldOutOfRange, Min: new(lo), Max: new(hi)})
}

// unsignedRefusal refuses name's value outside 0 to hi; a hi past int64's
// is left out of the field error, which carries max as an int64.
func unsignedRefusal(name string, hi uint64) *apiError {
	if hi <= math.MaxInt64 {
		return rangeRefusal(name, 0, int64(hi))
	}
	return fieldRefusal(name+" must be 0 to "+strconv.FormatUint(hi, 10),
		wire.FieldError{Field: name, Code: wire.FieldOutOfRange, Min: new(int64(0))})
}
