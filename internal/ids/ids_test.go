package ids

import (
	"slices"
	"testing"
)

func TestMessageKindValues(t *testing.T) {
	if got, want := MessageKind("").Values(), []string{"post", "announcement", "poll"}; !slices.Equal(got, want) {
		t.Errorf("Values() = %q, want %q", got, want)
	}
}

func TestMessageRefString(t *testing.T) {
	if got := (MessageRef{Kind: MessagePoll, ID: 10560}).String(); got != "poll:10560" {
		t.Errorf("String() = %q, want poll:10560", got)
	}
}

func TestIDBounds(t *testing.T) {
	const maxExact = 1<<53 - 1
	for _, r := range []interface{ Range() (int64, int64) }{Message(0), Root(0)} {
		if lo, hi := r.Range(); lo != 1 || hi != maxExact {
			t.Errorf("%T.Range() = %d..%d, want 1..%d", r, lo, hi, int64(maxExact))
		}
	}
}
