//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/cplieger/go/masked"
	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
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

// pipeShell runs grelot in a child process against one server, under a
// test provider whose session each command names. The child inherits the
// test's isolated config dir, wherever os.UserConfigDir puts it.
type pipeShell struct {
	t    *testing.T
	acks *atomic.Int32
}

func newPipeShell(t *testing.T) *pipeShell {
	t.Helper()
	isolateConfig(t)
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.DiscardHandler)
	hub := server.NewHub()
	st, err := store.Open(filepath.Join(t.TempDir(), "grelot.db"), &store.Options{Logger: logger, PathRoot: protopath.DefaultRoot, Woke: hub.Woke})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := server.New(&server.Options{
		Store: st, Logger: logger, Hub: hub, Version: "v1.1.0",
		Config: server.Config{Token: masked.NewSecret("test-token"), PathRoot: protopath.DefaultRoot},
	}).Handler()
	s := &pipeShell{t: t, acks: &atomic.Int32{}}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/inbox/ack" {
			s.acks.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	dir := client.Dir(configDir)
	if err := os.MkdirAll(filepath.Join(dir, "providers"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("server: "+hs.URL+"\ntoken: test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "providers", "pipetest.yaml"), []byte("name: pipetest\ndetect: {env: [PIPETEST_ID]}\nsession: {env: PIPETEST_ID}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// run runs grelot --provider pipetest args as session, with stdin and
// stdout as given, and answers its stderr and error.
func (s *pipeShell) run(session string, stdin io.Reader, stdout io.Writer, args ...string) (string, error) {
	s.t.Helper()
	full, err := json.Marshal(append([]string{"--provider", "pipetest"}, args...))
	if err != nil {
		s.t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(s.t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), clientArgsEnv+"="+string(full), "PIPETEST_ID="+session, "GRELOT_TOKEN_FILE=")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &stderr
	err = cmd.Run()
	return stderr.String(), err
}

func (s *pipeShell) must(session, stdin string, args ...string) string {
	s.t.Helper()
	var out bytes.Buffer
	if errOut, err := s.run(session, strings.NewReader(stdin), &out, args...); err != nil {
		s.t.Fatalf("grelot %q: %v\nstdout:\n%s\nstderr:\n%s", args, err, out.String(), errOut)
	}
	return out.String()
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

func TestClientCommand_anInboxIntoAClosedPipeFailsLeavesThePageUnreadAndSaysSo(t *testing.T) {
	s := newPipeShell(t)
	s.must("s-1", "", "register", "ant-dev", "--paths", filepath.ToSlash(t.TempDir()), "--desc", "reading", "--ttl=1h")
	s.must("s-2", "", "register", "bee-dev", "--paths", filepath.ToSlash(t.TempDir()), "--desc", "writing", "--ttl=1h")
	s.must("s-1", "", "inbox")
	s.must("s-2", strings.Repeat("a line of a long message\n", 80), "post", "@ant-dev", "Long", "--name", "no change", "--paths", "no change", "--desc", "no change")
	before := s.acks.Load()

	errOut, err := s.run("s-1", strings.NewReader(""), closedPipe(t), "inbox")
	if sig := killedBy(err); sig != nil {
		t.Fatalf("grelot inbox into a closed pipe was killed by %v, want the write to fail and the process to exit", sig)
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		t.Errorf("grelot inbox into a closed pipe ended with %v, want exit 1", err)
	}
	if !strings.Contains(errOut, "nothing was marked read: run grelot --provider pipetest inbox") {
		t.Errorf("stderr %q, want it to say nothing was marked read and the command to run again", errOut)
	}
	if got := s.acks.Load() - before; got != 0 {
		t.Errorf("%d acks sent for a page cut off by a closed pipe, want none", got)
	}
	if got := s.must("s-1", "", "who"); !strings.Contains(got, "messages from an earlier inbox page are still unread") {
		t.Errorf("the next status line is %q, want it to say messages from an earlier page are still unread", got)
	}
}

// Every verb but inbox and wait keeps the Unix default: a write to a
// closed stdout kills the process with SIGPIPE.
func TestClientCommand_anotherVerbIntoAClosedPipeIsKilledBySIGPIPE(t *testing.T) {
	s := newPipeShell(t)
	_, err := s.run("s-1", strings.NewReader(""), closedPipe(t), "help")
	if sig := killedBy(err); sig != syscall.SIGPIPE {
		t.Errorf("grelot help into a closed pipe ended with %v (signal %v), want killed by SIGPIPE", err, sig)
	}
}
