//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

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

// The inbox's closed-pipe answer on every Unix system, macOS included,
// against a stand-in for the inbox routes; main_server_test.go runs the
// whole exchange against the real server on Linux.
func TestClientCommand_anInboxIntoAClosedPipeExitsAndSendsNoAck(t *testing.T) {
	isolateConfig(t)
	var acks atomic.Int32
	page, err := json.Marshal(client.Inbox{Entries: []client.Entry{{
		Seq: 1, Message: 1, Kind: "direct", From: "bee-dev", Subject: "Long",
		Body: strings.Repeat("a line of a long message\n", 80), PostedAt: time.Now(),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inbox":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(page)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/inbox/ack":
			acks.Add(1)
			_, _ = io.WriteString(w, "{}")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writePipeConfig(t, srv.URL)
	errOut, err := runChild(t, []string{"PIPETEST_ID=s-1"}, strings.NewReader(""), closedPipe(t), "--provider", "pipetest", "inbox")
	if sig := killedBy(err); sig != nil {
		t.Fatalf("grelot inbox into a closed pipe was killed by %v, want the write to fail and the process to exit", sig)
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Errorf("grelot inbox into a closed pipe ended with %v, want exit 1", err)
	}
	if !strings.Contains(errOut, "nothing was marked read: run grelot --provider pipetest inbox") {
		t.Errorf("stderr %q, want it to say nothing was marked read and the command to run again", errOut)
	}
	if got := acks.Load(); got != 0 {
		t.Errorf("%d acks sent for a page cut off by a closed pipe, want none", got)
	}
}
