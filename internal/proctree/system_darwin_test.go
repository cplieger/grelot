package proctree

import (
	"testing"
	"time"
)

// startWindow holds a darwin start time, microseconds since 1970, to the
// window the child was started in, a second either side.
func startWindow(t *testing.T, start uint64, before, after time.Time) {
	t.Helper()
	got := time.UnixMicro(int64(start))
	if got.Before(before.Add(-time.Second)) || got.After(after.Add(time.Second)) {
		t.Errorf("child start %v, want between %v and %v", got, before, after)
	}
}
