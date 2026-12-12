package wire

import (
	"slices"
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
		v    interface{ Bytes() (int, int) }
		want int
	}{
		{Name(""), MaxNameBytes},
		{Handle(""), MaxHandleBytes},
		{WorkPath(""), MaxPathBytes},
	}
	for _, c := range cases {
		if lo, hi := c.v.Bytes(); lo != 0 || hi != c.want || hi <= 0 {
			t.Errorf("%T.Bytes() = %d..%d, want 0..%d", c.v, lo, hi, c.want)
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

func TestMessageKindValues(t *testing.T) {
	if got, want := MessageKind("").Values(), []string{"post", "announcement", "poll"}; !slices.Equal(got, want) {
		t.Errorf("Values() = %q, want %q", got, want)
	}
	if got := (MessageRef{Kind: MessagePoll, ID: 10560}).String(); got != "poll:10560" {
		t.Errorf("String() = %q, want poll:10560", got)
	}
}
