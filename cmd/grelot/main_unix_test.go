//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cplieger/grelot/v2/internal/client"
)

// clientArgsEnv makes the test binary run clientCommand with the JSON
// argument list it holds instead of the tests.
const clientArgsEnv = "GRELOT_TEST_CLIENT_ARGS"

func init() {
	if v := os.Getenv(clientArgsEnv); v != "" {
		var args []string
		if err := json.Unmarshal([]byte(v), &args); err != nil {
			os.Exit(3)
		}
		os.Exit(clientCommand(args, os.Stdout, os.Stderr))
	}
}

// runChild runs grelot args in a child process with env added to the
// test's own, and stdin and stdout as given, and answers its stderr and
// error.
func runChild(t *testing.T, env []string, stdin io.Reader, stdout io.Writer, args ...string) (string, error) {
	t.Helper()
	full, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(append(os.Environ(), clientArgsEnv+"="+string(full)), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	err = cmd.Run()
	return stderr.String(), err
}

// writePipeConfig writes the isolated config dir's config.yaml for server
// and a test provider, pipetest, whose session PIPETEST_ID names.
func writePipeConfig(t *testing.T, server string) {
	t.Helper()
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := client.Dir(configDir)
	if err := os.MkdirAll(filepath.Join(dir, "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("server: "+server+"\ntoken: test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers", "pipetest.yaml"), []byte("name: pipetest\ndetect: {env: [PIPETEST_ID]}\nsession: {env: PIPETEST_ID}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// closedPipe answers the write end of a pipe whose reader is already
// gone, as after head -40 exits.
func closedPipe(t *testing.T) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

// killedBy answers the signal that ended err's process, or nil.
func killedBy(err error) os.Signal {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return ws.Signal()
		}
	}
	return nil
}

// Every verb but inbox and wait keeps the Unix default: a write to a
// closed stdout kills the process with SIGPIPE. help needs no server.
func TestClientCommand_anotherVerbIntoAClosedPipeIsKilledBySIGPIPE(t *testing.T) {
	isolateConfig(t)
	_, err := runChild(t, nil, strings.NewReader(""), closedPipe(t), "help")
	if sig := killedBy(err); sig != syscall.SIGPIPE {
		t.Errorf("grelot help into a closed pipe ended with %v (signal %v), want killed by SIGPIPE", err, sig)
	}
}
