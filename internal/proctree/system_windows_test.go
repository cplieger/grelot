package proctree

import (
	"strings"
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

// A command line of more than 8192 arguments splits whole: CommandLineToArgv
// answers argc pointers, past the syscall package's array length.
func TestSplitCommandLine_manyArguments(t *testing.T) {
	line := "prog" + strings.Repeat(" a", 9000) + ` "last one"`
	args, err := splitCommandLine(line)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 9002 || args[0] != "prog" || args[9001] != "last one" {
		t.Errorf("split into %d arguments ending %q, want 9002 ending \"last one\"", len(args), args[len(args)-1])
	}
}
