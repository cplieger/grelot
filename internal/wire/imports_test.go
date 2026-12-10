package wire

import (
	"go/build"
	"strings"
	"testing"
)

// TestWireImportsNoGrelotPackage keeps the wire package a leaf: an owner
// package may import it, and an import back would make a cycle.
func TestWireImportsNoGrelotPackage(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range pkg.Imports {
		if strings.HasPrefix(imp, "github.com/cplieger/grelot/") {
			t.Errorf("internal/wire imports %s", imp)
		}
	}
}
