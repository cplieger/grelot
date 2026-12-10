package wire

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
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
		{WorkPath(""), MaxPathBytes},
	}
	for _, c := range cases {
		if got := c.v.MaxBytes(); got != c.want || got <= 0 {
			t.Errorf("%T.MaxBytes() = %d, want %d", c.v, got, c.want)
		}
	}
}

// TestPageTokenBoundIsCursors keeps PageToken's constant, which wiregen
// needs as a literal, equal to httpwire's sealed-handle bound on this pin.
func TestPageTokenBoundIsCursors(t *testing.T) {
	if got, want := PageToken("").MaxBytes(), httpwire.Cursor("").MaxBytes(); got != want {
		t.Errorf("PageToken.MaxBytes() = %d, want httpwire.Cursor's %d", got, want)
	}
}

func TestClearableReadsAbsentNullAndValue(t *testing.T) {
	type body struct {
		Text Clearable[Text] `json:"text,omitzero"`
	}
	for _, tc := range []struct {
		in   string
		want Clearable[Text]
		out  string
	}{
		{in: `{}`, want: Clearable[Text]{}, out: `{}`},
		{in: `{"text": null}`, want: Clear[Text](), out: `{"text":null}`},
		{in: `{"text": "a"}`, want: To[Text]("a"), out: `{"text":"a"}`},
	} {
		var got body
		if err := json.Unmarshal([]byte(tc.in), &got); err != nil || got.Text != tc.want {
			t.Errorf("Unmarshal(%s) = %+v, %v; want %+v", tc.in, got.Text, err, tc.want)
		}
		b, err := json.Marshal(got)
		if err != nil || string(b) != tc.out {
			t.Errorf("Marshal(%+v) = %s, %v; want %s", got, b, err, tc.out)
		}
	}
	var bad body
	if err := json.Unmarshal([]byte(`{"text": 3}`), &bad); err == nil {
		t.Errorf("Unmarshal of a number into Clearable[Text] = %+v, want an error", bad)
	}
}
