// Package protopath holds the rules for grelot's canonical paths, the paths
// clients and the server exchange. They are slash paths on every OS, never
// host paths, so nothing here goes through path/filepath.
package protopath

import (
	"path"
	"strings"

	"github.com/cplieger/grelot/internal/safetext"
)

// DefaultRoot is the path root a server uses unless configured otherwise,
// and the one a client assumes before a server has named its own.
const DefaultRoot = "/workspace"

// MaxHolderPaths bounds the distinct paths of one holders query: a patch
// can name many files, and each path costs the server one index walk.
const MaxHolderPaths = 256

// IsCanonical reports whether p is absolute and already in path.Clean form,
// which also rules out any ".." component.
func IsCanonical(p string) bool { return path.IsAbs(p) && path.Clean(p) == p }

// Under reports whether p is root or lies below it, comparing the two
// lexically after path.Clean. A relative path is under no absolute root.
func Under(p, root string) bool {
	if root == "" {
		return false
	}
	p, root = path.Clean(p), path.Clean(root)
	if path.IsAbs(p) != path.IsAbs(root) {
		return false
	}
	return p == root || root == "/" || strings.HasPrefix(p, root+"/")
}

// singleQuotes end a single-quoted word: PowerShell reads the typographic ones
// as it reads the first.
const singleQuotes = "'\u2018\u2019\u201a\u201b"

// Word is p as one parse-safe command word, single-quoted since a path may
// hold a space, comma or &. ok is false when p holds one of singleQuotes,
// which a single-quoted word cannot carry, or a rune the printed line
// replaces, so the command would name another path: the caller prints no
// command for p.
func Word(p string) (word string, ok bool) {
	if strings.ContainsAny(p, singleQuotes) || safetext.Line(p) != p {
		return "", false
	}
	return "'" + p + "'", true
}
