package wire

import (
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

func TestHeadersDerive(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[Identity](), reflect.TypeFor[KeyedIdentity]()} {
		if err := httpwire.CheckHeaders(typ, HeaderVersion); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
	}
}

func TestHeaderNames(t *testing.T) {
	want := map[string]bool{
		"Grelot-Session": false, "Grelot-As": false, "Grelot-Machine": false,
		"Grelot-Environment": false, "Grelot-Self": false,
	}
	check := func(typ reflect.Type, want map[string]bool) {
		t.Helper()
		got := map[string]bool{}
		for f := range typ.Fields() {
			tag := f.Tag.Get("header")
			got[tag] = f.Type.Kind() != reflect.Pointer && !strings.Contains(tag, ",")
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s headers (name: required) = %v, want %v", typ, got, want)
		}
	}
	check(reflect.TypeFor[Identity](), want)
	keyed := map[string]bool{"Grelot-Incarnation": true}
	maps.Copy(keyed, want)
	check(reflect.TypeFor[KeyedIdentity](), keyed)
}

func TestIDBounds(t *testing.T) {
	const maxExact = 1<<53 - 1
	for _, r := range []interface{ Range() (int64, int64) }{MessageID(0), ThreadID(0), ReservationID(0), ProjectID(0), TaskID(0), IdentityID(0)} {
		if lo, hi := r.Range(); lo != 1 || hi != maxExact {
			t.Errorf("%T.Range() = %d..%d, want 1..%d", r, lo, hi, int64(maxExact))
		}
	}
}

func TestByMSBound(t *testing.T) {
	lo, hi := ByMS(0).Range()
	if lo != 1 || time.Duration(hi)*time.Millisecond != MaxBy {
		t.Errorf("ByMS.Range() = %d..%d, want 1..%d", lo, hi, MaxBy.Milliseconds())
	}
	if hi >= 1<<53 {
		t.Errorf("ByMS bound %d is past an exact JSON number", hi)
	}
}

func TestTextBounds(t *testing.T) {
	cases := []struct {
		v    interface{ MaxBytes() int }
		want int
	}{
		{Session(""), MaxSessionBytes},
		{Name(""), MaxNameBytes},
		{Handle(""), MaxHandleBytes},
		{Machine(""), MaxWhereBytes},
		{Environment(""), MaxWhereBytes},
		{Incarnation(""), MaxIncarnationBytes},
		{WorkPath(""), MaxPathBytes},
	}
	for _, c := range cases {
		if got := c.v.MaxBytes(); got != c.want || got <= 0 {
			t.Errorf("%T.MaxBytes() = %d, want %d", c.v, got, c.want)
		}
	}
}

func TestKeyedIdentityDropsOnlyTheIncarnation(t *testing.T) {
	session, as, machine, env, self := Session("kiro:1"), Handle("a/b"), Machine("dmi:x"), Environment("e"), true
	k := KeyedIdentity{Session: &session, As: &as, Machine: &machine, Environment: &env, Self: &self, Incarnation: "i"}
	want := Identity{Session: &session, As: &as, Machine: &machine, Environment: &env, Self: &self}
	if got := k.Identity(); got != want {
		t.Errorf("Identity() = %+v, want %+v", got, want)
	}
}
