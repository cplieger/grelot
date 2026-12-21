package statefile

import (
	"os"
	"path/filepath"
	"testing"
)

// A reader holding the file open never stops a Replace: Read opens it
// sharing delete access, which the rename needs.
func TestReplace_whileAReaderHoldsTheFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state")
	if err := Replace(file, []byte("first")); err != nil {
		t.Fatal(err)
	}
	f, err := openRead(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := Replace(file, []byte("second")); err != nil {
		t.Fatalf("Replace with a reader open: %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "second" {
		t.Errorf("content %q, %v; want second", got, err)
	}
}
