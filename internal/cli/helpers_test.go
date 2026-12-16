package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/provider"
)

// unreachableURL is a server that closes every connection before it
// answers. The test keeps its port: a port freed by closing the listener
// can be taken by any other listener, which then answers.
func unreachableURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return "https://" + l.Addr().String()
}

// The test providers: alpha keeps its session in ALPHA_ID and names its CLI
// process; beta keeps it in BETA_ID.
const (
	alphaFile = "name: alpha\ndetect: {env: [ALPHA_ID]}\nsession: {env: ALPHA_ID, process: [alphacli], process_shared: [--serve]}\n"
	betaFile  = "name: beta\ndetect: {env: [BETA_ID]}\nsession: {env: BETA_ID}\n"
)

// testMachine is a machine id as where.Machine answers one.
const testMachine = "dmi:0123456789abcdef0123456789abcdef"

// testServer is the server an agent's client config points at.
type testServer struct {
	URL string
}

// processes is a fake process table.
type processes map[int]proctree.Process

// agentTable puts the client at pid 300 under the alpha CLI at pid 200.
var agentTable = processes{
	300: {Name: "grelot", Args: []string{"grelot"}, PID: 300, PPID: 250, Start: 30},
	250: {Name: "sh", Args: []string{"sh"}, PID: 250, PPID: 200, Start: 25},
	200: {Name: "alphacli", Args: []string{"alphacli"}, PID: 200, PPID: 1, Start: 20},
	1:   {Name: "init", Args: []string{"init"}, PID: 1, Start: 1},
}

// agent is one shell a test runs grelot commands in.
type agent struct {
	t      *testing.T
	env    *Env
	vars   map[string]string
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	wd     string
}

// newAgent is a shell of provider alpha in session, with its own config
// dir whose client config adds extra to the server, token and host keys.
func newAgent(t *testing.T, ts *testServer, session, extra string) *agent {
	t.Helper()
	dir := t.TempDir()
	if p, ok := testPins.Load(ts.URL); ok {
		extra = p.(string) + extra
	}
	writeClientConfig(t, dir, fmt.Sprintf("server: %s\ntoken: test-token\nhost: box\n%s", ts.URL, extra))
	a := &agent{t: t, vars: map[string]string{"ALPHA_ID": session}, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, wd: dir}
	a.env = &Env{
		Stdin: strings.NewReader(""), Stdout: a.stdout, Stderr: a.stderr,
		Lookup: func(name string) (string, bool) {
			v, ok := a.vars[name]
			return v, ok
		},
		Hostname:    func() (string, error) { return "", os.ErrNotExist },
		Getwd:       func() (string, error) { return a.wd, nil },
		Machine:     func(context.Context) string { return testMachine },
		InContainer: func() bool { return false },
		Providers:   providerSet(t, "alpha", alphaFile, "beta", betaFile),
		Processes:   agentTable,
		ConfigDir:   dir,
		Version:     "v1.1.0",
		PID:         300,
	}
	return a
}

func writeClientConfig(t *testing.T, dir, content string) {
	t.Helper()
	file := client.ConfigFile(dir)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// run runs one grelot command and answers its exit code, stdout and
// stderr.
func (a *agent) run(args ...string) (code int, stdout, stderr string) {
	a.stdout.Reset()
	a.stderr.Reset()
	code = Run(a.t.Context(), a.env, args)
	return code, a.stdout.String(), a.stderr.String()
}

func providerSet(t *testing.T, kv ...string) *provider.Set {
	t.Helper()
	fsys := fstest.MapFS{}
	for i := 0; i+1 < len(kv); i += 2 {
		fsys[kv[i]+".yaml"] = &fstest.MapFile{Data: []byte(kv[i+1])}
	}
	s, err := provider.LoadSet(fsys)
	if err != nil {
		t.Fatalf("LoadSet: %v", err)
	}
	return s
}

func (p processes) Lookup(pid int) (proctree.Process, error) {
	if v, ok := p[pid]; ok {
		return v, nil
	}
	return proctree.Process{}, os.ErrNotExist
}

// envelope is httpwire's error envelope of code and message.
func envelope(code, message string) string {
	b, err := json.Marshal(map[string]string{"code": code, "message": message, "remediation": "", "request_id": "r1"})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// testPins holds each test server's pin: key, its self-signed certificate
// as a YAML block, by URL, which newAgent configures for it.
var testPins sync.Map

// newTestServer starts an HTTPS test server on h, which a client reaches
// only under its pin, since a key never goes over plain http.
func newTestServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(h)
	block := strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})))
	testPins.Store(s.URL, "pin: |\n  "+strings.ReplaceAll(block, "\n", "\n  ")+"\n")
	return s
}
