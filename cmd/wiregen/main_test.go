package main

import (
	"testing"

	"github.com/cplieger/grelot/v2/internal/wirespec"
)

// TestGeneratedFilesFresh fails when the committed OpenAPI document or
// TypeScript client differs from what `go run ./cmd/wiregen` writes now.
func TestGeneratedFilesFresh(t *testing.T) {
	t.Chdir("../..")
	r, err := wirespec.Registry()
	if err != nil {
		t.Fatal(err)
	}
	drift, err := r.Check(t.Context(), options()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range drift {
		t.Errorf("%s; run go run ./cmd/wiregen and commit the result", d)
	}
}
