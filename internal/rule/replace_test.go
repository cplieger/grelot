package rule

import (
	"slices"
	"testing"
	"time"
)

func TestRearm(t *testing.T) {
	got := Rearm([]Read{{Read: true, Woken: true}, {Read: true}, {Woken: true}, {}})
	want := []Rearmed{{Rearm: true, Wake: true}, {Rearm: true}, {}, {}}
	if !slices.Equal(got, want) {
		t.Errorf("Rearm = %+v; want %+v", got, want)
	}
}

func TestAckMarks(t *testing.T) {
	served := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		replaced time.Time
		name     string
		want     bool
	}{
		{name: "never replaced", want: true},
		{name: "replaced before the page", replaced: served.Add(-time.Second), want: true},
		{name: "replaced at the page's instant", replaced: served, want: true},
		{name: "replaced after the page", replaced: served.Add(time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AckMarks(tc.replaced, served); got != tc.want {
				t.Errorf("AckMarks(%v, %v) = %v; want %v", tc.replaced, served, got, tc.want)
			}
		})
	}
}
