//go:build unix

package client

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A config file that others can change and that holds the token is refused.
func TestLoad_modeWithToken(t *testing.T) {
	const token = "server: https://g.example\ntoken: test-token\n"
	for _, tc := range []struct {
		name, content string
		mode          os.FileMode
		refused, warn bool
	}{
		{name: "0600", content: token, mode: 0o600},
		{name: "readable by the group", content: token, mode: 0o640},
		{name: "readable by everybody", content: token, mode: 0o644, warn: true},
		{name: "writable by the group", content: token, mode: 0o660, refused: true},
		{name: "writable by everybody", content: token, mode: 0o602, refused: true},
		{name: "no token in the file", content: "server: https://g.example\n", mode: 0o666},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokenFile := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(tokenFile, []byte("file-token"), 0o600); err != nil {
				t.Fatal(err)
			}
			dir := writeConfig(t, tc.content, tc.mode)
			fix := "chmod 600 " + strconv.Quote(ConfigFile(dir))
			cfg, err := LoadConfig(dir, env(EnvTokenFile, tokenFile), noHostname)
			for loader, err := range map[string]error{"LoadConfig": err} {
				if (err != nil) != tc.refused || (err != nil && !strings.Contains(err.Error(), fix)) {
					t.Errorf("%s err = %v, want refused %v with the fix", loader, err, tc.refused)
				}
			}
			if cfg != nil && ((cfg.Warning() != "") != tc.warn || (tc.warn && !strings.Contains(cfg.Warning(), fix))) {
				t.Errorf("Warning() = %q, want one %v with the fix", cfg.Warning(), tc.warn)
			}
		})
	}
}

// A config another user owns is theirs to change, so any mode wider than 0600
// refuses it. Only root can make one and still read it.
func TestLoad_anotherUsersConfigIsRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("giving a file away needs root")
	}
	dir := writeConfig(t, "server: https://g.example\ntoken: test-token\n", 0o640)
	if err := os.Chown(ConfigFile(dir), 65534, -1); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(dir, env(), noHostname); err == nil || !strings.Contains(err.Error(), "another user can change it") {
		t.Errorf("err = %v, want a refusal of another user's file", err)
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
