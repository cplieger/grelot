//go:build unix

package update

import (
	"os"
	"syscall"
	"testing"
)

// The new binary takes the old one's mode, whatever the umask lets a new
// file have.
func TestInstallKeepsTheMode(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	ts := release(t, map[string]string{"grelot-linux-amd64": "new", "grelot-linux-amd64.sha256": sum("new", "grelot-linux-amd64")})
	u, _ := newUpdater(t, ts, "linux")
	if err := os.Chmod(u.Exe, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Install(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(u.Exe); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("binary mode %v, %v; want the old binary's 0755 under umask 077", info.Mode(), err)
	}
}
