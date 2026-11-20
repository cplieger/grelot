//go:build !windows

package server

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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
	// Exact names only: v1's case-insensitive match would fill a member
	// from a key the walk never read.
	if jsonv2.Unmarshal(raw, v, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false)) != nil {
		return badRequest("the request body could not be decoded")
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
	typ reflect.Type
	// elem is a list's element, walked as a member of its own.
	elem *member
	name string
	// nested are a struct member's members.
	nested   []member
	required bool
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
	return []member{shaped(member{typ: f.Type, name: cmp.Or(name, f.Name), required: f.Type.Kind() != reflect.Pointer && !omit})}
}

// shaped is m with what walk descends into: a struct's members, or a
// list's element. A type that unmarshals itself stays a leaf, as does
// []byte, which encoding/json reads as one base64 string.
func shaped(m member) member {
	t := deref(m.typ)
	if t.Implements(unmarshaler) || reflect.PointerTo(t).Implements(unmarshaler) ||
		t.Implements(textUnmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return m
	}
	switch {
	case t.Kind() == reflect.Slice && t.Elem().Kind() != reflect.Uint8:
		elem := shaped(member{typ: t.Elem()})
		m.elem = &elem
	case t.Kind() == reflect.Struct:
		m.nested = membersOf(t)
	}
	return m
}

var (
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// walk refuses every member of ms that obj cannot give, one refusal each
// in the order ms lists them: a required member left out is required; a
// required member or any list element sent as null, a nested member that
// is not an object and a list that is not an array are wrong_type; a
// list whose entries are outside its type's Count is out_of_range; leaf
// refuses a leaf; an optional null is none. prefix dots a nested member's
// name, and a list element's index, as encoding/json names them.
func walk(ms []member, obj map[string]json.RawMessage, prefix string) []*apiError {
	var out []*apiError
	for _, m := range ms {
		v, ok := obj[m.name]
		field := prefix + m.name
		switch {
		case !ok && m.required:
			out = append(out, fieldRefusal(field+" is required", wire.FieldError{Field: field, Code: wire.FieldRequired}))
		case !ok:
		case isNull(v):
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
	case m.elem != nil:
		var elems []json.RawMessage
		if json.Unmarshal(v, &elems) != nil {
			return []*apiError{notDeclared(field)}
		}
		var out []*apiError
		if c, ok := boundOf[counted](m.typ); ok {
			lo, hi := c.Count()
			if n := distinctEntries(*m.elem, elems); n < lo || n > hi {
				out = append(out, countRefusal(field, lo, hi))
			}
		}
		for i, e := range elems {
			at := field + "." + strconv.Itoa(i)
			if isNull(e) {
				out = append(out, notDeclared(at))
				continue
			}
			out = append(out, present(*m.elem, e, at)...)
		}
		return out
	case m.nested != nil:
		return object(m.nested, v, field)
	}
	return leaf(m.typ, v, field)
}

// distinctEntries is how many entries elems, a list of elem, counts
// against its Count: a list of leaves its distinct values, since the
// store drops repeats before it counts, and a list of structs every
// element. An element elem cannot hold counts as its own entry.
func distinctEntries(elem member, elems []json.RawMessage) int {
	if elem.nested != nil || elem.elem != nil {
		return len(elems)
	}
	type unread int
	seen := map[any]bool{}
	for i, e := range elems {
		var key any = unread(i)
		if v := reflect.New(elem.typ); !isNull(e) && json.Unmarshal(e, v.Interface()) == nil && v.Elem().Comparable() {
			key = v.Elem().Interface()
		}
		seen[key] = true
	}
	return len(seen)
}

// leaf is what walk refuses in v, a value of leaf type t sent as field:
// wrong_type for a value t cannot hold, out_of_range for a whole number
// outside a ranged t's bounds or past an integer kind's, textIn's
// refusals of a text, and each part a *wire.ValueError names.
func leaf(t reflect.Type, v json.RawMessage, field string) []*apiError {
	var refused *apiError
	into := reflect.New(t)
	if rg, ok := boundOf[ranged](t); ok {
		_, refused = wholeIn(rg, field, string(v))
	} else if k := deref(t); k.Kind() >= reflect.Int && k.Kind() <= reflect.Uintptr {
		refused = fitsKind(k, field, string(v))
	} else if err := json.Unmarshal(v, into.Interface()); err != nil {
		if ve, ok := errors.AsType[*wire.ValueError](err); ok {
			return partsRefused(field, ve)
		}
		refused = notDeclared(field)
	} else if s := reflect.Indirect(into.Elem()); s.Kind() == reflect.String {
		refused = textIn(t, field, s.String())
	}
	if refused == nil {
		return nil
	}
	return []*apiError{refused}
}

// partsRefused is one refusal per part of field's value that ve names.
func partsRefused(field string, ve *wire.ValueError) []*apiError {
	out := make([]*apiError, len(ve.Parts))
	for i, p := range ve.Parts {
		at := field
		if p.At != "" {
			at += "." + p.At
		}
		out[i] = fieldRefusal(at+" "+p.Reason, wire.FieldError{Field: at, Code: p.Code})
	}
	return out
}

func isNull(v json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(v), []byte("null")) }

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
