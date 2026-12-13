package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/grelot/v2/internal/wirespec"
)

// TestGeneratedFilesFresh fails when the committed OpenAPI document, API
// reference or TypeScript client differs from what `go run ./cmd/wiregen` writes now.
// CI's wiregen drift step diffs only *.gen.* files, so the document is
// held here, with the reference.
func TestGeneratedFilesFresh(t *testing.T) {
	t.Chdir("../..")
	r, err := wirespec.Registry()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := r.Generate(t.Context(), options(tmp)...); err != nil {
		t.Fatal(err)
	}
	files := slices.Concat(listed(t, tmp), listed(t, "."))
	slices.Sort(files)
	for _, f := range slices.Compact(files) {
		want, werr := os.ReadFile(filepath.Join(tmp, f))
		got, gerr := os.ReadFile(f)
		if werr != nil || gerr != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is not what the generator writes; run go run ./cmd/wiregen and commit the result", f)
		}
	}
}

// listed answers the document, the reference and every TypeScript file
// under root, each relative to root.
func listed(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, wirespec.TSDir))
	if err != nil {
		t.Fatal(err)
	}
	files := []string{wirespec.DocumentFile, wirespec.ReferenceHTML, wirespec.ReferenceMarkdown}
	for _, e := range entries {
		files = append(files, filepath.Join(wirespec.TSDir, e.Name()))
	}
	return files
}
