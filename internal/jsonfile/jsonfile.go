// Package jsonfile reads the JSON that a person writes: the settings of the program, and the
// file of each tool. What it says of a mistake names the place and never what stands there,
// which can be a key.
package jsonfile

import (
	"bytes"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
)

// Decode reads one JSON value into v. A field that v does not have is refused, and so is one
// that stands there twice. A length of time is written as 45s or 1h30m.
func Decode(data []byte, v any) error {
	data = Text(data)
	err := json.Unmarshal(data, v, json.RejectUnknownMembers(true), json.WithUnmarshalers(json.UnmarshalFunc(length)))
	if wrong, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		if errors.Is(err, jsontext.ErrDuplicateName) {
			return fmt.Errorf("%s stands there twice", place(wrong.JSONPointer))
		}
		return fmt.Errorf("line %d is not JSON", 1+bytes.Count(data[:min(int(wrong.ByteOffset), len(data))], []byte("\n")))
	}
	if wrong, ok := errors.AsType[*json.SemanticError](err); ok {
		if errors.Is(err, json.ErrUnknownName) {
			return fmt.Errorf("%s is no field", place(wrong.JSONPointer))
		}
		return fmt.Errorf("%s holds something else than what belongs there", place(wrong.JSONPointer))
	}
	return err
}

// Text is a file without its byte order mark, and in UTF-8 when it was in UTF-16: so
// Windows PowerShell 5.1 writes one.
func Text(data []byte) []byte {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		order = binary.BigEndian
	default:
		return bytes.TrimPrefix(data, []byte("\ufeff"))
	}
	units := make([]uint16, len(data)/2-1)
	for i := range units {
		units[i] = order.Uint16(data[2+2*i:])
	}
	return []byte(string(utf16.Decode(units)))
}

// Keys are the names of the fields that an object holds, so that one left out and one that is
// empty stay two things.
func Keys(object jsontext.Value) map[string]bool {
	var all map[string]jsontext.Value
	if json.Unmarshal(object, &all) != nil {
		return nil
	}
	keys := make(map[string]bool, len(all))
	for name, v := range all {
		keys[name] = v.Kind() != jsontext.KindNull
	}
	return keys
}

func length(data []byte, d *time.Duration) error {
	var s string
	err := json.Unmarshal(data, &s)
	if err == nil {
		*d, err = time.ParseDuration(s)
	}
	return err
}

// place is where in the file something stands, as doors[0].hold.
func place(p jsontext.Pointer) string {
	var b strings.Builder
	for token := range p.Tokens() {
		switch {
		case strings.Trim(token, "0123456789") == "" && token != "":
			b.WriteString("[" + token + "]")
		case b.Len() > 0:
			b.WriteString("." + token)
		default:
			b.WriteString(token)
		}
	}
	if b.Len() == 0 {
		return "the file"
	}
	return b.String()
}
