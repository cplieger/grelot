package wire

import (
	"testing"
	"time"
)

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
		{Name(""), MaxNameBytes},
		{Handle(""), MaxHandleBytes},
		{Incarnation(""), MaxIncarnationBytes},
		{WorkPath(""), MaxPathBytes},
	}
	for _, c := range cases {
		if got := c.v.MaxBytes(); got != c.want || got <= 0 {
			t.Errorf("%T.MaxBytes() = %d, want %d", c.v, got, c.want)
		}
	}
}
