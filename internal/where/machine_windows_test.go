package where

import (
	"syscall"
	"testing"
)

// MachineGuid is read from either string type, a REG_EXPAND_SZ as written,
// and from no other type.
func TestRegString(t *testing.T) {
	const guid = "01234567-89ab-cdef-0123-456789abcdef"
	buf, err := syscall.UTF16FromString(guid)
	if err != nil {
		t.Fatal(err)
	}
	expand, err := syscall.UTF16FromString("%SystemRoot%")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		want string
		buf  []uint16
		kind uint32
		ok   bool
	}{
		{name: "REG_SZ", kind: syscall.REG_SZ, buf: buf, want: guid, ok: true},
		{name: "REG_EXPAND_SZ", kind: syscall.REG_EXPAND_SZ, buf: buf, want: guid, ok: true},
		{name: "REG_EXPAND_SZ unexpanded", kind: syscall.REG_EXPAND_SZ, buf: expand, want: "%SystemRoot%", ok: true},
		{name: "REG_MULTI_SZ", kind: syscall.REG_MULTI_SZ, buf: buf},
		{name: "REG_BINARY", kind: syscall.REG_BINARY, buf: buf},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := regString(c.kind, c.buf); got != c.want || ok != c.ok {
				t.Errorf("regString = %q, %v; want %q, %v", got, ok, c.want, c.ok)
			}
		})
	}
}
