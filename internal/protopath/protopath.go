// Package protopath holds grelot's path namespace: the slash paths clients
// and the server exchange on every OS, never host paths, so nothing here
// goes through path/filepath. wire.WorkPath holds their canonical form.
package protopath

import "strings"

// DefaultRoot is the fixed root of grelot's path namespace, which every
// stored work path, reservation and path thread is spelled under.
const DefaultRoot = "/workspace"

// MaxHolderPaths bounds the distinct paths of one holders query: a patch
// can name many files, and each path costs the server one index walk.
const MaxHolderPaths = 256

// Word is p as one parse-safe command word, single-quoted since a path may
// hold a space, comma or &. ok is false when p holds a single quote, which
// a single-quoted word cannot carry: the caller prints no command for p.
func Word(p string) (word string, ok bool) {
	if strings.Contains(p, "'") {
		return "", false
	}
	return "'" + p + "'", true
}
