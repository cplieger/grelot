package client

import (
	"os"
	"path/filepath"
	"testing"
)

// tokenKey is the server's token variable, whose file form is
// EnvTokenFile; the client never reads it.
const tokenKey = "GRELOT_TOKEN"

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

func hostname() (string, error) { return "box", nil }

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
