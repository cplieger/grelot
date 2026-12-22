package wire

import (
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
)

func TestIDBounds(t *testing.T) {
	const maxExact = 1<<53 - 1
	for _, r := range []interface{ Range() (int64, int64) }{MessageID(0), ThreadID(0), ReservationID(0), ProjectID(0), TaskID(0), IdentityID(0), RootID(0)} {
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
		v      interface{ Bytes() (int, int) }
		lo, hi int
	}{
		{Name(""), 0, MaxHandleBytes},
		{Handle(""), 0, MaxHandleBytes},
		{WorkPath(""), 1, MaxPathBytes},
	}
	for _, c := range cases {
		if lo, hi := c.v.Bytes(); lo != c.lo || hi != c.hi {
			t.Errorf("%T.Bytes() = %d..%d, want %d..%d", c.v, lo, hi, c.lo, c.hi)
		}
	}
}

func TestWorkPathTakesOnlyCanonicalPaths(t *testing.T) {
	for p, want := range map[string]bool{
		"/":                      true,
		"/workspace/toolbelt/x":  true,
		"/c/Users/u/notes.md":    true,
		"/workspace/a b,c&d":     true,
		`/workspace/a\b`:         true, // a backslash is a name byte, never a separator
		"":                       false,
		"workspace":              false,
		"/workspace/":            false,
		"/workspace//x":          false,
		"/workspace/./x":         false,
		"/workspace/../etc":      false,
		"/workspace/toolbelt/..": false,
		"/..":                    false,
		`C:\workspace`:           false,
		"C:/workspace":           false,
	} {
		var got WorkPath
		err := got.UnmarshalText([]byte(p))
		if (err == nil) != want || want && string(got) != p {
			t.Errorf("UnmarshalText(%q) = %q, %v; want ok %v", p, got, err, want)
		}
	}
}

func TestOneLineValues(t *testing.T) {
	for _, c := range []struct {
		v    interface{ UnmarshalText([]byte) error }
		text string
		ok   bool
	}{
		{new(Subject), "one line, with <tags> & tabs\t", true},
		{new(Subject), "two\nlines", false},
		{new(Title), "two\rlines", false},
		{new(Note), "a\r\nb", false},
		{new(Note), "", true},
		{new(Subject), "line\u2028separator", false},
		{new(Title), "paragraph\u2029separator", false},
		{new(Note), "next\u0085line", false},
		{new(Subject), "vertical\vtab", false},
		{new(Title), "form\ffeed", false},
		{new(Title), "no break\u00a0space, \u2027 and \u202f", true},
	} {
		if err := c.v.UnmarshalText([]byte(c.text)); (err == nil) != c.ok {
			t.Errorf("%T.UnmarshalText(%q) = %v, want ok %v", c.v, c.text, err, c.ok)
		}
	}
}

func TestPlaceValuesAreKeyedHashes(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef"
	for _, c := range []struct {
		v    interface{ UnmarshalText([]byte) error }
		text string
		ok   bool
	}{
		{new(MachineID), "", true},
		{new(MachineID), "dmi:" + hash, true},
		{new(MachineID), "machine-id:" + hash, true},
		{new(MachineID), "macos:" + hash, true},
		{new(MachineID), "windows:" + hash, true},
		{new(MachineID), "host:" + hash, false},
		{new(MachineID), "dmi:" + hash + ":" + hash, false},
		{new(MachineID), hash, false},
		{new(MachineID), ":" + hash, false},
		{new(MachineID), "DMI:" + hash, false},
		{new(MachineID), "dmi:" + hash[1:], false},
		{new(MachineID), "4c4c4544-0042-3510-8051-b4c04f4e4d32", false},
		{new(PlaceHash), "", true},
		{new(PlaceHash), hash, true},
		{new(PlaceHash), "0123456789ABCDEF0123456789ABCDEF", false},
		{new(PlaceHash), hash + "0", false},
		{new(PlaceHash), "host", false},
	} {
		if err := c.v.UnmarshalText([]byte(c.text)); (err == nil) != c.ok {
			t.Errorf("%T.UnmarshalText(%q) = %v, want ok %v", c.v, c.text, err, c.ok)
		}
	}
}

// The list bounds behind the body caps, pinned so a change is a decision:
// 16 work paths, checkouts, project paths and task refs.
func TestListBoundsAreSixteen(t *testing.T) {
	for _, c := range []interface{ Count() (lo, hi int) }{Paths(nil), Checkouts(nil), ProjectPaths(nil), Refs(nil)} {
		if _, hi := c.Count(); hi != 16 {
			t.Errorf("%T.Count() hi = %d, want 16", c, hi)
		}
	}
}

// TestPageTokenBoundIsCursors keeps PageToken's constant, which wiregen
// needs as a literal, equal to httpwire's sealed-handle bound on this pin.
func TestPageTokenBoundIsCursors(t *testing.T) {
	_, got := PageToken("").Bytes()
	if _, want := httpwire.Cursor("").Bytes(); got != want {
		t.Errorf("PageToken.Bytes() hi = %d, want httpwire.Cursor's %d", got, want)
	}
}
