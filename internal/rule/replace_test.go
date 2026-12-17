package rule

import (
	"testing"
	"time"
)

func TestRearm(t *testing.T) {
	for _, tc := range []struct {
		name         string
		read, woken  bool
		rearm, wakes bool
	}{
		{name: "read and woken", read: true, woken: true, rearm: true, wakes: true},
		{name: "read and quiet", read: true, rearm: true},
		{name: "unread and woken", woken: true},
		{name: "unread and quiet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rearm, wake := Rearm(tc.read, tc.woken)
			if rearm != tc.rearm || wake != tc.wakes {
				t.Errorf("Rearm(%v, %v) = %v, %v; want %v, %v", tc.read, tc.woken, rearm, wake, tc.rearm, tc.wakes)
			}
		})
	}
}

func TestAckMarks(t *testing.T) {
	head := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		replaced time.Time
		name     string
		marks    bool
	}{
		{name: "never replaced", marks: true},
		{name: "replaced by a commit the page's read saw", replaced: head.Add(-time.Second), marks: true},
		{name: "replaced by the newest commit the read saw", replaced: head, marks: true},
		{name: "replaced by a commit after the read", replaced: head.Add(time.Millisecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AckMarks(tc.replaced, head); got != tc.marks {
				t.Errorf("AckMarks(%v, %v) = %v, want %v", tc.replaced, head, got, tc.marks)
			}
		})
	}
}
