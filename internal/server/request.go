//go:build !windows

package server

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/keyenc"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// maxBody caps every request body.
const maxBody = 128 << 10

// bearer is the key r sends, which its own logged text must not carry.
func bearer(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

// callerMode says what an identity route reads from its request beyond
// the headers.
type callerMode int

const (
	// callerSession requires Grelot-Session.
	callerSession callerMode = iota
	// callerAnyone takes a request with no Grelot-Session as a session with
	// no identity, so an agent can look before it registers.
	callerAnyone
)

// callerOf reads who an identity request acts as from its headers.
func callerOf(r *http.Request, mode callerMode) (store.Caller, error) {
	c := store.Caller{Session: r.Header.Get(wire.HeaderSession), As: r.Header.Get(wire.HeaderAs), Key: keyID(r)}
	if c.Session == "" && (mode != callerAnyone || c.As != "") {
		return c, badRequest("Grelot-Session is required: send <provider>:<host session id>")
	}
	switch r.Header.Get(wire.HeaderSelf) {
	case "":
	case "1":
		c.Self = true
	default:
		return c, badRequest("Grelot-Self must be 1 when sent")
	}
	return c, nil
}

// keyOf reads a keyed write's Idempotency-Key and binds it to the request:
// its route, path, query, Grelot-Self and body, which it reads once under
// maxBody and puts back for decode.
func keyOf(r *http.Request, c store.Caller) (store.Keyed, error) {
	values := r.Header.Values(wire.HeaderIdempotencyKey)
	if len(values) == 0 {
		return store.Keyed{}, badRequest("this route requires an Idempotency-Key: send a new quoted random key with each request, and the same key when you send it again")
	}
	key, ok := parseKey(values)
	if !ok {
		return store.Keyed{}, badRequest(fmt.Sprintf("the Idempotency-Key must be one quoted string of %d to %d letters, digits, - or _",
			wire.IdempotencyKeyMin, wire.IdempotencyKeyMax))
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return store.Keyed{}, bodyError(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	request := sha256.Sum256([]byte(keyenc.Join(r.Pattern, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get(wire.HeaderSelf), string(body))))
	return store.NewKeyed(c, key, request), nil
}

// parseKey reads the one Idempotency-Key value: an RFC 8941 String with no
// escapes, since its characters need none.
func parseKey(values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	v := values[0]
	if len(v) < wire.IdempotencyKeyMin+2 || len(v) > wire.IdempotencyKeyMax+2 || v[0] != '"' || v[len(v)-1] != '"' {
		return "", false
	}
	key := v[1 : len(v)-1]
	if strings.ContainsFunc(key, notKeyChar) {
		return "", false
	}
	return key, true
}

func notKeyChar(ch rune) bool {
	return (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '-' && ch != '_'
}

// bodyError answers a request body that could not be read.
func bodyError(err error) error {
	if errors.As(err, new(*http.MaxBytesError)) {
		e := refusal(wire.ErrTooLarge, "the request body is over 128 KiB")
		e.reason = wire.ReasonRequestBody
		return e
	}
	return badRequest("the request body could not be read: " + err.Error())
}

// decode reads r's JSON body into v under maxBody. It first walks the body
// by membersOf's rule and refuses, in one invalid, every member it cannot
// take; only a body the walk names nothing in is unmarshalled into v.
func decode(r *http.Request, v any) error {
	var raw json.RawMessage
	err := httpserver.DecodeJSONInto(nil, r, &raw, maxBody)
	switch {
	case errors.As(err, new(*http.MaxBytesError)):
		return bodyError(err)
	case err != nil:
		return notObject()
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return notObject()
	}
	if refused := walk(membersOf(reflect.TypeOf(v).Elem()), obj, ""); len(refused) > 0 {
		msgs := make([]string, len(refused))
		var fields []wire.FieldError
		for i, e := range refused {
			msgs[i] = e.msg
			fields = append(fields, e.fields...)
		}
		return fieldRefusal(strings.Join(msgs, "; "), fields...)
	}
	// encoding/json also fills a member from a key that differs from its
	// name only in case, which the walk does not read, so this can still
	// refuse that key's value.
	if err := json.Unmarshal(raw, v); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) && ute.Field != "" {
			return notDeclared(ute.Field)
		}
		return badRequest("a request body member is not of the type the API document declares")
	}
	return nil
}

func notObject() error { return badRequest("the request body must be one JSON object") }

// notDeclared refuses field's value, which is not of the type the
// document declares for it.
func notDeclared(field string) *apiError {
	return fieldRefusal(field+" is not of the type the API document declares", wire.FieldError{Field: field, Code: wire.FieldWrongType})
}

// member is one request body member as the document publishes it.
type member struct {
	// typ is the member's Go type, which walk unmarshals a leaf into.
	typ  reflect.Type
	name string
	// nested are a struct member's members, or a list's element's.
	nested   []member
	required bool
	list     bool
}

var members sync.Map // reflect.Type to []member

// membersOf is struct type t's members by wiregen's request rule: a member
// is required unless it is a pointer or has omitzero, or omitempty on a
// kind encoding/json can find empty; an embedded struct's members are its
// own. A struct, pointer to one or list of them carries its own members.
func membersOf(t reflect.Type) []member {
	if cached, hit := members.Load(t); hit {
		if out, isList := cached.([]member); isList {
			return out
		}
	}
	var out []member
	for f := range t.Fields() {
		out = append(out, fieldMembers(&f)...)
	}
	members.Store(t, out)
	return out
}

// fieldMembers is the members struct field f contributes: an embedded
// struct's own, none for an unexported or "-" field, else f itself.
func fieldMembers(f *reflect.StructField) []member {
	tag := f.Tag.Get("json")
	name, opts, _ := strings.Cut(tag, ",")
	if f.Anonymous && f.Type.Kind() == reflect.Struct && name == "" {
		return membersOf(f.Type)
	}
	if !f.IsExported() || tag == "-" {
		return nil
	}
	options := strings.Split(opts, ",")
	omit := slices.Contains(options, "omitzero") ||
		slices.Contains(options, "omitempty") && f.Type.Kind() != reflect.Struct
	m := member{typ: f.Type, name: cmp.Or(name, f.Name), required: f.Type.Kind() != reflect.Pointer && !omit}
	elem := f.Type
	if elem.Kind() == reflect.Slice && elem.Elem().Kind() == reflect.Struct {
		elem, m.list = elem.Elem(), true
	}
	if elem.Kind() == reflect.Pointer {
		elem = elem.Elem()
	}
	if elem.Kind() == reflect.Struct && !elem.Implements(unmarshaler) && !reflect.PointerTo(elem).Implements(unmarshaler) {
		m.nested = membersOf(elem)
	}
	return []member{m}
}

var unmarshaler = reflect.TypeFor[json.Unmarshaler]()

// walk refuses every member of ms that obj cannot give, one refusal each
// in the order ms lists them: a required member left out is required; a
// required member sent as null, a nested member or list element that is
// not an object, a list that is not an array and a leaf its type cannot
// hold are wrong_type; a whole number outside a ranged leaf's bounds, or
// past an integer leaf's kind, is out_of_range; an optional null is none.
// prefix dots a nested member's name, and a list element's index, as
// encoding/json names them.
func walk(ms []member, obj map[string]json.RawMessage, prefix string) []*apiError {
	var out []*apiError
	for _, m := range ms {
		v, ok := obj[m.name]
		field := prefix + m.name
		switch {
		case !ok && m.required:
			out = append(out, fieldRefusal(field+" is required", wire.FieldError{Field: field, Code: wire.FieldRequired}))
		case !ok:
		case bytes.Equal(bytes.TrimSpace(v), []byte("null")):
			if m.required {
				out = append(out, notDeclared(field))
			}
		default:
			out = append(out, present(m, v, field)...)
		}
	}
	return out
}

// present is what walk refuses in v, member m's value sent as field.
func present(m member, v json.RawMessage, field string) []*apiError {
	switch {
	case m.list:
		var elems []json.RawMessage
		if json.Unmarshal(v, &elems) != nil {
			return []*apiError{notDeclared(field)}
		}
		var out []*apiError
		for i, e := range elems {
			out = append(out, object(m.nested, e, field+"."+strconv.Itoa(i))...)
		}
		return out
	case m.nested != nil:
		return object(m.nested, v, field)
	}
	var refused *apiError
	if rg, ok := rangedOf(m.typ); ok {
		_, refused = wholeIn(rg, field, string(v))
	} else if t := deref(m.typ); t.Kind() >= reflect.Int && t.Kind() <= reflect.Uintptr {
		refused = fitsKind(t, field, string(v))
	} else if json.Unmarshal(v, reflect.New(m.typ).Interface()) != nil {
		refused = notDeclared(field)
	}
	if refused == nil {
		return nil
	}
	return []*apiError{refused}
}

// object walks v, sent as field, as an object of members ms; null or any
// value that is not an object is wrong_type on field itself.
func object(ms []member, v json.RawMessage, field string) []*apiError {
	var sub map[string]json.RawMessage
	if json.Unmarshal(v, &sub) != nil || sub == nil {
		return []*apiError{notDeclared(field)}
	}
	return walk(ms, sub, field+".")
}

// durationMS is a request's _ms duration; 0 is none. A value past
// time.Duration's range saturates, so every later range check refuses it
// rather than reading a wrapped product.
func durationMS(ms int64) time.Duration {
	const limit = math.MaxInt64 / int64(time.Millisecond)
	switch {
	case ms > limit:
		return math.MaxInt64
	case ms < -limit:
		return math.MinInt64
	}
	return time.Duration(ms) * time.Millisecond
}
