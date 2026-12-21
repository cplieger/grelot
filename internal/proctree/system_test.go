//go:build darwin || windows

package proctree

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// helperEnv makes the test binary block as a child the tests read.
const helperEnv = "GRELOT_PROCTREE_HELPER"

func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	<-time.After(time.Minute)
	os.Exit(0)
}

// The system's table reads this process and a child it starts with known
// arguments: the child's parent, its exact argv (an argument with a space
// in it included), its name and a start time inside the window it was
// started in, and this process's own parent.
func TestSystem_readsAChild(t *testing.T) {
	args := []string{"-test.run=^TestHelperProcess$", "an argument with spaces", `a "quoted" one`}
	before := time.Now()
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(os.Environ(), helperEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	child, err := System().Lookup(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("Lookup(child): %v", err)
	}
	if child.PID != cmd.Process.Pid || child.PPID != os.Getpid() {
		t.Errorf("child pid %d parent %d, want %d and %d", child.PID, child.PPID, cmd.Process.Pid, os.Getpid())
	}
	if want := append([]string{os.Args[0]}, args...); !slices.Equal(child.Args, want) {
		t.Errorf("child args %q, want %q", child.Args, want)
	}
	if base := strings.ToLower(filepath.Base(os.Args[0])); !strings.HasPrefix(base, child.Name) || child.Name == "" {
		t.Errorf("child name %q, want a prefix of %q", child.Name, base)
	}
	self, err := System().Lookup(os.Getpid())
	if err != nil {
		t.Fatalf("Lookup(self): %v", err)
	}
	if self.PPID != os.Getppid() || child.Start < self.Start {
		t.Errorf("self parent %d start %d, child start %d; want parent %d and the child started later", self.PPID, self.Start, child.Start, os.Getppid())
	}
	startWindow(t, child.Start, before, after)
}
