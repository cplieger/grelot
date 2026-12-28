//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestFilesAreFresh(t *testing.T) {
	fresh := t.TempDir()
	if err := os.Mkdir(filepath.Join(fresh, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := generate(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		want, wantErr := os.ReadFile(filepath.Join(fresh, f))
		got, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil || wantErr != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is not what the table says: run `go run ./cmd/wiregen` in the root of the repository", f)
		}
	}
}
