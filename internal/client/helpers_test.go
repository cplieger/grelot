package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/cplieger/grelot/v2/internal/provider"
)

// env is a lookup over kv pairs.
func env(kv ...string) func(string) (string, bool) {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(name string) (string, bool) {
		v, ok := m[name]
		return v, ok
	}
}

func noHostname() (string, error) { return "", os.ErrNotExist }

// writeConfig writes content as the client config under a fresh config dir
// with mode, and returns the dir.
func writeConfig(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	file := ConfigFile(dir)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

// providerSet loads name, content pairs as one provider layer.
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

// envelope is httpwire's error envelope of code and message.
func envelope(code, message string) string {
	b, err := json.Marshal(map[string]string{"code": code, "message": message, "remediation": "", "request_id": "r1"})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// testPins holds each TLS test server's pin, by URL, for newTestAPI.
var testPins sync.Map

// newTLS starts an HTTPS test server on h and records its self-signed
// certificate, as PEM, as the pin a client of it configures.
func newTLS(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	testPins.Store(s.URL, pemOf(s.Certificate()))
	return s
}

// yamlPin is the pin: key holding pem as a YAML block, as an operator
// pastes the server's trust bundle.
func yamlPin(pem string) string {
	return "pin: |\n  " + strings.ReplaceAll(strings.TrimSpace(pem), "\n", "\n  ") + "\n"
}

// pinOf is the pin of the test server at url, "" for none.
func pinOf(url string) string {
	p, _ := testPins.Load(url)
	s, _ := p.(string)
	return s
}
