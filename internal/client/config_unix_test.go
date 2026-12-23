//go:build unix

package client

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Both loaders refuse a config file others can read that holds the token:
// LoadSettings too, though it sends none, so update never runs on a config
// every other command refuses.
func TestLoad_modeWithToken(t *testing.T) {
	for name, load := range map[string]func(dir string, lookup func(string) (string, bool)) error{
		"LoadConfig": func(dir string, lookup func(string) (string, bool)) error {
			_, err := LoadConfig(dir, lookup, noHostname)
			return err
		},
		"LoadSettings": func(dir string, _ func(string) (string, bool)) error {
			_, err := LoadSettings(dir)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("readable by others refused", func(t *testing.T) {
				dir := writeConfig(t, "server: https://g.example\ntoken: test-token\n", 0o644)
				if err := load(dir, env()); err == nil || !strings.Contains(err.Error(), "chmod 600 "+ConfigFile(dir)) {
					t.Errorf("err = %v, want the chmod 600 fix", err)
				}
			})
			t.Run("readable by the group refused", func(t *testing.T) {
				dir := writeConfig(t, "server: https://g.example\ntoken: test-token\n", 0o640)
				if err := load(dir, env()); err == nil {
					t.Error("a 0640 file holding the token loaded")
				}
			})
			t.Run("0600 accepted", func(t *testing.T) {
				dir := writeConfig(t, "server: https://g.example\ntoken: test-token\n", 0o600)
				if err := load(dir, env()); err != nil {
					t.Error(err)
				}
			})
			t.Run("no token in the file accepted", func(t *testing.T) {
				tokenFile := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(tokenFile, []byte("file-token"), 0o600); err != nil {
					t.Fatal(err)
				}
				dir := writeConfig(t, "server: https://g.example\n", 0o644)
				if err := load(dir, env(EnvTokenFile, tokenFile)); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

func TestLoadConfig_aFIFOTokenFileIsRefusedWithoutBlocking(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	dir := writeConfig(t, "server: https://g.example\n", 0o600)
	done := make(chan error, 1)
	go func() {
		_, err := LoadConfig(dir, env(EnvTokenFile, fifo), noHostname)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") || strings.Contains(err.Error(), fifo) {
			t.Errorf("err = %v, want a not-a-regular-file refusal with no path", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("LoadConfig blocked opening a FIFO")
	}
}
