//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// closedStdoutEnv makes the test binary run grelot help through
// clientCommand instead of the tests.
const closedStdoutEnv = "GRELOT_TEST_CLOSED_STDOUT"

func TestClientCommand_aClosedStdoutFailsTheWriteInsteadOfKillingTheProcess(t *testing.T) {
	if os.Getenv(closedStdoutEnv) == "1" {
		os.Exit(clientCommand([]string{"help"}, os.Stdout, os.Stderr))
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The reader is gone before the child writes, as after head -40 exits.
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestClientCommand_aClosedStdoutFailsTheWriteInsteadOfKillingTheProcess$")
	cmd.Env = append(os.Environ(), closedStdoutEnv+"=1", "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
	cmd.Stdout, cmd.Stderr = w, io.Discard
	err = cmd.Run()
	_ = w.Close()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			t.Fatalf("grelot help into a closed pipe was killed by %v, want the write to fail and the process to exit", ws.Signal())
		}
	}
	if err != nil {
		t.Fatalf("grelot help into a closed pipe: %v, want exit 0", err)
	}
}
