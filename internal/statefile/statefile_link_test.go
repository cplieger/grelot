//go:build !windows

package statefile

import (
	"os"
	"path/filepath"
	"testing"
)

// A link at the target is refused, never replaced and never written
// through; the file it names keeps its content.
func TestReplace_refusesALinkAtTheTarget(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "state")
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	if err := Replace(target, nil, []byte("ours")); err == nil {
		t.Fatal("Replace over a link succeeded, want a refusal")
	}
	if got, _ := os.ReadFile(outside); string(got) != "theirs" {
		t.Errorf("the linked file holds %q, want it untouched", got)
	}
	if info, err := os.Lstat(target); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", info, err)
	}
}

// Read follows a link, as a config file kept in a dotfiles folder needs.
func TestRead_followsALink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(outside, []byte("server: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	data, info, err := ReadInfo(link, 64)
	if err != nil || string(data) != "server: x\n" || info == nil || !info.Mode().IsRegular() {
		t.Errorf("ReadInfo(link) = %q, %v, %v; want the linked file and its information", data, info, err)
	}
}

// A folder swapped for a link once Replace holds it open cannot move the
// write: it lands in the folder Replace opened, never in the link's.
func TestReplace_aFolderSwappedAfterTheOpenKeepsTheWrite(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	moved := filepath.Join(base, "moved")
	afterOpen = func(string) {
		if err := os.Rename(dir, moved); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(elsewhere, dir); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterOpen = func(string) {} })
	if err := Replace(filepath.Join(dir, "facts"), nil, []byte("x")); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "facts")); err == nil {
		t.Error("the write followed the swapped-in link")
	}
	if got, err := os.ReadFile(filepath.Join(moved, "facts")); err != nil || string(got) != "x" {
		t.Errorf("the opened folder holds %q, %v; want the write", got, err)
	}
}
