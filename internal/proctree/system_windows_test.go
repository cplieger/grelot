package proctree

import (
	"testing"
	"time"
)

// startWindow holds a Windows start time, 100-ns intervals since 1601, to
// the window the child was started in, a second either side.
func startWindow(t *testing.T, start uint64, before, after time.Time) {
	t.Helper()
	const epochDelta = 116444736000000000 // 1601 to 1970 in 100 ns
	got := time.Unix(0, (int64(start)-epochDelta)*100)
	if got.Before(before.Add(-time.Second)) || got.After(after.Add(time.Second)) {
		t.Errorf("child start %v, want between %v and %v", got, before, after)
	}
}
