package yamlite

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var durationType = reflect.TypeFor[time.Duration]()

// decimal is the integer form Decode reads: no leading zero, which go-yaml
// would read as octal, and no underscore or other base.
var decimal = regexp.MustCompile(`^[-+]?(0|[1-9]\d*)$`)

// refRe is an environment reference, ${NAME}.
var refRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// null reports whether n is a null: an empty value, "~" or null in any of
// YAML's three spellings, unquoted.
func (n *Node) null() bool {
	if n.Kind != Scalar || !n.Plain {
		return false
	}
	switch n.Value {
	case "", "~", "null", "Null", "NULL":
		return true
	}
	return false
}

// yamlStyleFloat is the float form go-yaml reads past its integer forms.
var yamlStyleFloat = regexp.MustCompile(`^[-+]?(\.\d+|\d+(\.\d*)?)([eE][-+]?\d+)?$`)

// str reports whether n is a string scalar: quoted, a block scalar, or a
// plain one that go-yaml resolves to no null, bool or number. A plain
// timestamp counts as a string, the text a string field takes.
func (n *Node) str() bool {
	if n.Kind != Scalar {
		return false
	}
	if !n.Plain {
		return true
	}
	if n.null() {
		return false
	}
	switch n.Value {
	case "true", "True", "TRUE", "false", "False", "FALSE", ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF",
		"-.inf", "-.Inf", "-.INF", ".nan", ".NaN", ".NAN", "<<":
		return false
	}
	return !number(n.Value)
}

// number reports whether go-yaml resolves the plain text v to a number.
func number(v string) bool {
	switch c := v[0]; {
	case c == '.':
		_, err := strconv.ParseFloat(v, 64)
		return err == nil
	case (c >= '0' && c <= '9') || c == '-' || c == '+':
		plain := strings.ReplaceAll(v, "_", "")
		if _, err := strconv.ParseInt(plain, 0, 64); err == nil {
			return true
		}
		if _, err := strconv.ParseUint(strings.TrimPrefix(plain, "+"), 0, 64); err == nil {
			return true
		}
		_, err := strconv.ParseFloat(plain, 64)
		return yamlStyleFloat.MatchString(plain) && err == nil
	}
	return false
}

// Refs answers the names of the ${NAME} references in n's string values,
// once each, in document order; mapping keys are not read.
func (n *Node) Refs() []string {
	var names []string
	for _, s := range n.strings() {
		for _, m := range refRe.FindAllStringSubmatch(s, -1) {
			if !slices.Contains(names, m[1]) {
				names = append(names, m[1])
			}
		}
	}
	return names
}

// strings answers n's string values in document order, mapping keys left
// out.
func (n *Node) strings() []string {
	switch {
	case n == nil:
		return nil
	case n.Kind == Mapping:
		var out []string
		for i := 1; i < len(n.Content); i += 2 {
			out = append(out, n.Content[i].strings()...)
		}
		return out
	case n.Kind == Sequence:
		var out []string
		for _, c := range n.Content {
			out = append(out, c.strings()...)
		}
		return out
	case n.str():
		return []string{n.Value}
	}
	return nil
}

// Keys answers a mapping's keys in order, nil for any other node.
func (n *Node) Keys() []string {
	if n == nil || n.Kind != Mapping {
		return nil
	}
	keys := make([]string, 0, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		keys = append(keys, n.Content[i].Value)
	}
	return keys
}

// Get answers a mapping's value for key, nil when it has none.
func (n *Node) Get(key string) *Node {
	if n == nil || n.Kind != Mapping {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// IsNull reports whether n is absent or a null.
func (n *Node) IsNull() bool { return n == nil || n.null() }

// Decode fills out, a non-nil pointer, from n as go-yaml v4 does for
// structs with yaml tags (",inline" included), pointers, slices, maps
// with string keys, strings, bools, ints and time.Duration. A key that
// names no field is refused. Every error names the line and the key path,
// never a value. A nil n leaves out as it is.
func (n *Node) Decode(out any) error {
	v := reflect.ValueOf(out)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return errors.New("yamlite: Decode needs a non-nil pointer")
	}
	if n == nil {
		return nil
	}
	return decode(n, v.Elem(), "")
}

func decode(n *Node, v reflect.Value, path string) error {
	if n.null() {
		switch v.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
			v.SetZero()
		}
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return decode(n, v.Elem(), path)
	case reflect.Struct:
		return decodeStruct(n, v, path)
	case reflect.Map:
		return decodeMap(n, v, path)
	case reflect.Slice:
		return decodeSlice(n, v, path)
	case reflect.String:
		if n.Kind != Scalar {
			return typeError(n, path, "a string")
		}
		v.SetString(n.Value)
		return nil
	case reflect.Bool:
		return decodeBool(n, v, path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Type() == durationType {
			return decodeDuration(n, v, path)
		}
		return decodeInt(n, v, path)
	}
	return &Error{Line: n.Line, Problem: fmt.Sprintf("%s: yamlite cannot decode into %s", where(path), v.Type())}
}

func where(path string) string {
	if path == "" {
		return "the document"
	}
	return path
}

func typeError(n *Node, path, want string) error {
	return &Error{Line: n.Line, Problem: fmt.Sprintf("%s must be %s", where(path), want)}
}

func decodeBool(n *Node, v reflect.Value, path string) error {
	if n.Kind == Scalar {
		switch n.Value {
		case "y", "Y", "yes", "Yes", "YES", "on", "On", "ON":
			v.SetBool(true)
			return nil
		case "n", "N", "no", "No", "NO", "off", "Off", "OFF":
			v.SetBool(false)
			return nil
		}
		if n.Plain {
			switch n.Value {
			case "true", "True", "TRUE":
				v.SetBool(true)
				return nil
			case "false", "False", "FALSE":
				v.SetBool(false)
				return nil
			}
		}
	}
	return typeError(n, path, "true or false")
}

func decodeInt(n *Node, v reflect.Value, path string) error {
	if n.Kind != Scalar || !n.Plain || !decimal.MatchString(n.Value) {
		return typeError(n, path, "a whole number")
	}
	i, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil || v.OverflowInt(i) {
		return typeError(n, path, "a whole number in range")
	}
	v.SetInt(i)
	return nil
}

func decodeDuration(n *Node, v reflect.Value, path string) error {
	if n.Kind != Scalar {
		return typeError(n, path, "a duration with its unit (30s, 1m, 2h)")
	}
	if n.Plain && decimal.MatchString(n.Value) {
		if i, err := strconv.ParseInt(n.Value, 10, 64); err == nil && i == 0 {
			v.SetInt(0)
			return nil
		}
		return typeError(n, path, "a duration with its unit (30s, 1m, 2h)")
	}
	if !n.str() {
		return typeError(n, path, "a duration with its unit (30s, 1m, 2h)")
	}
	d, err := time.ParseDuration(n.Value)
	if err != nil {
		return typeError(n, path, "a duration with its unit (30s, 1m, 2h)")
	}
	v.SetInt(int64(d))
	return nil
}

func decodeSlice(n *Node, v reflect.Value, path string) error {
	if n.Kind != Sequence {
		return typeError(n, path, "a list")
	}
	s := reflect.MakeSlice(v.Type(), len(n.Content), len(n.Content))
	for i, item := range n.Content {
		if err := decode(item, s.Index(i), fmt.Sprintf("%s[%d]", path, i)); err != nil {
			return err
		}
	}
	v.Set(s)
	return nil
}

func decodeMap(n *Node, v reflect.Value, path string) error {
	if n.Kind != Mapping {
		return typeError(n, path, "a mapping")
	}
	if v.Type().Key().Kind() != reflect.String {
		return &Error{Line: n.Line, Problem: fmt.Sprintf("%s: yamlite decodes only string keys", where(path))}
	}
	if v.IsNil() {
		v.Set(reflect.MakeMap(v.Type()))
	}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		k := reflect.New(v.Type().Key()).Elem()
		if !key.null() {
			k.SetString(key.Value)
		}
		e := reflect.New(v.Type().Elem()).Elem()
		if err := decode(value, e, join(path, key.Value)); err != nil {
			return err
		}
		v.SetMapIndex(k, e)
	}
	return nil
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// field is a struct field a key fills: its index path, through inline
// structs.
type field struct {
	index []int
}

// fields maps each key of t to its field, as go-yaml reads tags: the tag's
// name, or the field's name lowercased; "-" and unexported fields are left
// out; an ",inline" struct's keys are its parent's.
func fields(t reflect.Type) map[string]field {
	out := map[string]field{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if strings.Contains(","+opts+",", ",inline,") {
			inline(out, i, f.Type)
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		out[name] = field{index: []int{i}}
	}
	return out
}

// inline adds the keys of the inline struct type t, field i of its
// parent, to out.
func inline(out map[string]field, i int, t reflect.Type) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for k, sub := range fields(t) {
		out[k] = field{index: append([]int{i}, sub.index...)}
	}
}

// fieldOf answers the field of v at index, through inline structs, making
// each nil pointer on the way.
func fieldOf(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

func decodeStruct(n *Node, v reflect.Value, path string) error {
	if n.Kind != Mapping {
		return typeError(n, path, "a mapping")
	}
	byKey := fields(v.Type())
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		f, ok := byKey[key.Value]
		if !ok {
			msg := fmt.Sprintf("unknown configuration key %q", key.Value)
			if path != "" {
				msg += " in " + path
			}
			return &Error{Line: key.Line, Problem: msg}
		}
		if err := decode(value, fieldOf(v, f.index), join(path, key.Value)); err != nil {
			return err
		}
	}
	return nil
}
