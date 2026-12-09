package version

import (
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want V
		ok   bool
	}{
		{"v1.2.3", V{Release: [3]int{1, 2, 3}, Dev: -1}, true},
		{"v1.2.0-dev.31", V{Release: [3]int{1, 2, 0}, Dev: 31}, true},
		{"v0.0.0-dev.0", V{Dev: 0}, true},
		{"v999999999.0.0", V{Release: [3]int{999999999, 0, 0}, Dev: -1}, true},
		{"dev", V{}, false},
		{"", V{}, false},
		{"1.2.3", V{}, false},
		{"v1.2", V{}, false},
		{"v1.2.3.4", V{}, false},
		{"v01.2.3", V{}, false},
		{"v1.2.3-rc.1", V{}, false},
		{"v1.2.3-dev.", V{}, false},
		{"v1.2.3-dev.01", V{}, false},
		{"v1000000000.0.0", V{}, false},
		{"v1.2.0-dev.31.0.20261105101010-0123456789ab", V{}, false},
		{"v1.2.0-dev.31+dirty", V{}, false},
		{"v1.2.3+dirty", V{}, false},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := Parse(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Errorf("Parse(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestBuild(t *testing.T) {
	module := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Path: "example.com/m", Version: v}}, true
		}
	}
	none := func() (*debug.BuildInfo, bool) { return nil, false }
	for _, tc := range []struct {
		name  string
		stamp string
		read  func() (*debug.BuildInfo, bool)
		want  string
	}{
		{"a stamp wins", "v1.2.0", module("v1.1.0"), "v1.2.0"},
		{"a dev stamp reads the module", devVersion, module("v1.2.0-dev.31"), "v1.2.0-dev.31"},
		{"no stamp reads the module", "", module("v1.2.0"), "v1.2.0"},
		{"a pseudo-version as go version -m shows it", "", module("v1.2.0-dev.31.0.20261105101010-0123456789ab"), "v1.2.0-dev.31.0.20261105101010-0123456789ab"},
		{"a dirty checkout", "", module("v1.2.0-dev.31+dirty"), "v1.2.0-dev.31+dirty"},
		{"a devel build", "", module("(devel)"), devVersion},
		{"an empty module version", "", module(""), devVersion},
		{"no build info", devVersion, none, devVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Build(tc.stamp, tc.read); got != tc.want {
				t.Errorf("Build(%q) = %q, want %q", tc.stamp, got, tc.want)
			}
		})
	}
}

func TestWire(t *testing.T) {
	for _, tc := range []struct{ build, want string }{
		{"v1.2.0", "v1.2.0"},
		{"v1.2.0-dev.31", "v1.2.0-dev.31"},
		{"v1.2.0-dev.31.0.20261105101010-0123456789ab", devVersion},
		{"v1.2.0-dev.31+dirty", devVersion},
		{devVersion, devVersion},
	} {
		t.Run(tc.build, func(t *testing.T) {
			if got := Wire(tc.build); got != tc.want {
				t.Errorf("Wire(%q) = %q, want %q", tc.build, got, tc.want)
			}
		})
	}
}

func TestInstall(t *testing.T) {
	// A release's page carries the client binaries; a dev build's tag has
	// no release, so its line names go install only.
	for _, tc := range []struct{ in, want string }{
		{"v1.2.0", "install grelot v1.2.0 with go install github.com/cplieger/grelot@v1.2.0 or from https://github.com/cplieger/grelot/releases/tag/v1.2.0, then check both with grelot version"},
		{"v1.2.0-dev.3", "install grelot v1.2.0-dev.3 with go install github.com/cplieger/grelot@v1.2.0-dev.3, then check both with grelot version"},
		// From major 2 the module path carries the /vN suffix
		// (go.dev/ref/mod#major-version-suffixes).
		{"v2.0.0", "install grelot v2.0.0 with go install github.com/cplieger/grelot/v2@v2.0.0 or from https://github.com/cplieger/grelot/releases/tag/v2.0.0, then check both with grelot version"},
		{"v2.1.0-dev.4", "install grelot v2.1.0-dev.4 with go install github.com/cplieger/grelot/v2@v2.1.0-dev.4, then check both with grelot version"},
		{"v3.0.0", "install grelot v3.0.0 with go install github.com/cplieger/grelot/v3@v3.0.0 or from https://github.com/cplieger/grelot/releases/tag/v3.0.0, then check both with grelot version"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			if got := Install(tc.in); got != tc.want {
				t.Errorf("Install(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

// The install line of a v2 release names the module path the checkout
// declares, which go install resolves at that tag (PD2).
func TestInstall_namesTheCheckoutsModulePath(t *testing.T) {
	data, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := strings.Cut(string(data), "\n")
	module := strings.TrimPrefix(first, "module ")
	if module != "github.com/cplieger/grelot/v2" {
		t.Fatalf("go.mod declares %q, want github.com/cplieger/grelot/v2", module)
	}
	if got := Install("v2.3.0"); !strings.Contains(got, " go install "+module+"@v2.3.0 ") {
		t.Errorf("Install = %q, want it to name %s@v2.3.0", got, module)
	}
}
