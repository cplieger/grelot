package statefile

import (
	"os"
	"path/filepath"
	"strings"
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

// A state file deeper than MAX_PATH is read and replaced: the read takes
// the \\?\ prefix CreateFile needs where long paths are not turned on.
func TestReplace_aPathPastMaxPath(t *testing.T) {
	dir := t.TempDir()
	for len(dir) < 300 {
		dir = filepath.Join(dir, "a-folder-name-of-some-length")
	}
	file := filepath.Join(dir, "state")
	if err := Replace(file, []byte("deep")); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if got, err := Read(file, 64); err != nil || string(got) != "deep" {
		t.Errorf("Read = %q, %v; want deep", got, err)
	}
}

func TestLongPath(t *testing.T) {
	long := `C:\` + strings.Repeat(`folder\`, 40) + "file"
	unc := `\\server\share\` + strings.Repeat(`folder\`, 40) + "file"
	for in, want := range map[string]string{
		`C:\short\file`:   `C:\short\file`,
		long:              `\\?\` + long,
		unc:               `\\?\UNC\server\share\` + strings.Repeat(`folder\`, 40) + "file",
		`\\?\` + long:     `\\?\` + long,
		`relative\file`:   `relative\file`,
		`\\.\` + long[3:]: `\\.\` + long[3:],
	} {
		if got := longPath(in); got != want {
			t.Errorf("longPath(%.30q...) = %.40q..., want %.40q...", in, got, want)
		}
	}
}
