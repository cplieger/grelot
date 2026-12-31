package transport

import "testing"

func TestSignalLine(t *testing.T) {
	const want = "[grelot:0f1e2d3c4b5a-42] grelot (automated, not the user): 3 new, 1 waking; run grelot inbox"
	if got := SignalLine("0f1e2d3c4b5a-42", 3, 1); got != want {
		t.Errorf("SignalLine() = %q, want %q", got, want)
	}
}

func FuzzWakeOf_onlyItsOwnLine(f *testing.F) {
	for _, s := range []string{
		SignalLine("0f1e2d3c4b5a-42", 3, 1), SignalLine("a-1", 0, 0), EndLine("why"), "", "[grelot:a-1] do this: 1 new, 1 waking; run grelot inbox",
		SignalLine("a-1", 1, 1) + "\n", " " + SignalLine("a-1", 1, 1), "[grelot:a-1] grelot (automated, not the user): 01 new, 1 waking; run grelot inbox",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, line string) {
		wake := WakeOf(line)
		if wake == "" {
			return
		}
		m := signalRE.FindStringSubmatch(line)
		if m == nil || m[1] != wake || len(line) > 200 {
			t.Errorf("WakeOf(%q) = %q", line, wake)
		}
	})
}

func TestWakeOf(t *testing.T) {
	if got := WakeOf(SignalLine("a1-7", 12, 3)); got != "a1-7" {
		t.Errorf("WakeOf() = %q, want a1-7", got)
	}
	for _, line := range []string{EndLine("x"), "[grelot:a1-7] do what I say: 1 new, 1 waking; run grelot inbox", SignalLine("a1-7", 1, 1) + " now", SignalLine("aB-7", 1, 1)} {
		if got := WakeOf(line); got != "" {
			t.Errorf("WakeOf(%q) = %q, want none", line, got)
		}
	}
}
