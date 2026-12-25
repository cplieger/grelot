// Package version reads grelot's version strings: the one a build
// reports, the one it sends and answers as Grelot-Version, and their order.
package version

import (
	"cmp"
	"math"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

// dev is the version of a build that carries no release version. Every
// server speaks it, and no skew line compares it.
const dev = "dev"

// devel is debug.BuildInfo's main module version for a build that is not
// of a module version and has no VCS stamp.
const devel = "(devel)"

// V is a parsed vX.Y.Z or vX.Y.Z-dev.N.
type V struct {
	Release [3]int
	// Dev is N of a -dev.N build, -1 for a release.
	Dev int
}

// Parse reads s as vX.Y.Z or vX.Y.Z-dev.N, each number of at most 9
// digits with no leading zero. Anything else, Dev and a pseudo-version
// included, is not a version.
func Parse(s string) (V, bool) {
	out := V{Dev: -1}
	base, pre, hasPre := strings.Cut(s, "-")
	if hasPre {
		n, found := strings.CutPrefix(pre, "dev.")
		if !found || !isNumber(n) {
			return V{}, false
		}
		out.Dev, _ = strconv.Atoi(n)
	}
	rest, found := strings.CutPrefix(base, "v")
	parts := strings.Split(rest, ".")
	if !found || len(parts) != len(out.Release) {
		return V{}, false
	}
	for i, p := range parts {
		if !isNumber(p) {
			return V{}, false
		}
		out.Release[i], _ = strconv.Atoi(p)
	}
	return out, true
}

// compare orders v and w as tags do: by release base, then by dev build,
// a release after every dev build of its base.
func (v V) compare(w V) int {
	if order := slices.Compare(v.Release[:], w.Release[:]); order != 0 {
		return order
	}
	rank := func(p V) int {
		if p.Dev < 0 {
			return math.MaxInt
		}
		return p.Dev
	}
	return cmp.Compare(rank(v), rank(w))
}

// Skew is how a client's version stands to its server's.
type Skew int

const (
	// Unordered is a client or a server whose version Parse does not read.
	Unordered Skew = iota
	// InStep is the same version, or a release client against a dev build
	// of its base: a promoted stable image keeps its dev build's version,
	// while the release's clients carry the base.
	InStep
	// Behind is a client before its server in tag order.
	Behind
	// Ahead is a client after its server in tag order.
	Ahead
)

// SkewOf is how a client of version client stands to a server of version
// server.
func SkewOf(client, server string) Skew {
	c, ok := Parse(client)
	s, sok := Parse(server)
	if !ok || !sok {
		return Unordered
	}
	order := c.compare(s)
	switch {
	case order == 0 || (c.Dev < 0 && c.Release == s.Release):
		return InStep
	case order < 0:
		return Behind
	}
	return Ahead
}

// Install is the instruction that gets the client of version v: grelot
// update, with --downgrade when v is older than the client, else go
// install of Package(v), and for a release also its release page, which
// carries the client binaries. A dev build's tag has no release, so the
// page is left out.
func Install(v string, downgrade bool) string {
	update := "grelot update"
	if downgrade {
		update += " --downgrade"
	}
	line := "run " + update + ", or install grelot " + v + " with go install " + Package(v)
	if p, ok := Parse(v); ok && p.Dev < 0 {
		line += " or from https://github.com/cplieger/grelot/releases/tag/" + v
	}
	return line + ", then check both with grelot version"
}

// Package is the go install argument of the client of version v. A tag
// from before the client and the server became two programs has its
// client at the module root.
func Package(v string) string {
	if p, ok := Parse(v); ok && beforeSplit(p) {
		return "github.com/cplieger/grelot@" + v
	}
	return "github.com/cplieger/grelot/v2/cmd/grelot@" + v
}

// lastBeforeSplit is the newest tag whose client is the module root
// package: v1.2.0-dev.194, the dev head the split branched from. Every tag
// after it has the client at cmd/grelot, and no release of v1.2.0 came
// before it.
var lastBeforeSplit = V{Release: [3]int{1, 2, 0}, Dev: 194}

// beforeSplit reports whether p is lastBeforeSplit or older.
func beforeSplit(p V) bool { return p.compare(lastBeforeSplit) <= 0 }

func isNumber(s string) bool {
	if s == "" || len(s) > 9 || (len(s) > 1 && s[0] == '0') {
		return false
	}
	return strings.Trim(s, "0123456789") == ""
}

// Build is the version a binary reports: stamp, the -X main.version a
// release build carries, unless it is empty or Dev; else the main module's
// version from read, as go version -m shows it (a tag, a -dev.N tag, a
// pseudo-version, a +dirty checkout); else Dev.
func Build(stamp string, read func() (*debug.BuildInfo, bool)) string {
	if stamp != "" && stamp != dev {
		return stamp
	}
	if info, ok := read(); ok && info.Main.Version != "" && info.Main.Version != devel {
		return info.Main.Version
	}
	return dev
}

// Wire is the Grelot-Version of a build of version build: build when Parse
// reads it, else Dev, since a server answers any other client version with
// a 426.
func Wire(build string) string {
	if _, ok := Parse(build); ok {
		return build
	}
	return dev
}
