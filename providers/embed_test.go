package providers_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/providers"
)

func TestFS_everyShippedFileLoads(t *testing.T) {
	files, err := fs.Glob(providers.FS, "*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("the embedded folder holds no provider file")
	}
	set, err := provider.LoadSet(providers.FS)
	if err != nil {
		t.Fatalf("LoadSet: %v", err)
	}
	var want []string
	for _, f := range files {
		want = append(want, strings.TrimSuffix(f, ".yaml"))
	}
	if got := set.Names(); !slices.Equal(got, want) {
		t.Errorf("set names %v, want one per file %v", got, want)
	}
	for _, name := range want {
		if _, err := set.Get(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
