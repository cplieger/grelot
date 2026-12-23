package client

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
)

// maxTokenFile is the largest token file read, 1 MiB.
const maxTokenFile = 1 << 20

// errNoTokenFile is tokenFromFile's answer when EnvTokenFile is unset.
var errNoTokenFile = errors.New("grelot: " + EnvTokenFile + " is not set")

// osReasons are the fs errors a token-file error names beside an errno:
// each carries no path and no file byte.
var osReasons = [...]error{fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed, os.ErrDeadlineExceeded}

// tokenFromFile reads the token from the file EnvTokenFile names: the
// path must be clean as written and hold no ".." component, the file must
// be a regular file of at most 1 MiB that is not blank by isBlank, and
// one trailing line ending is dropped. A link is followed. Every error names
// EnvTokenFile and its fix, never the path or a byte of the file; an unset
// EnvTokenFile is errNoTokenFile. The rules and texts are go/envx's for a
// FileOnly secret.
func tokenFromFile(lookup func(string) (string, bool)) (string, error) {
	path, set := lookup(EnvTokenFile)
	switch {
	case !set:
		return "", errNoTokenFile
	case strings.TrimSpace(path) == "":
		return "", tokenFileError("secret file path is blank", "set "+EnvTokenFile+" to the secret file's path")
	case filepath.Clean(path) != path || hasDotDot(path):
		return "", tokenFileError(`secret file path rejected (must be clean and contain no ".." path component)`,
			"set "+EnvTokenFile+" to a clean path")
	}
	data, err := readTokenFile(path)
	if err != nil {
		return "", err
	}
	content := string(data)
	if isBlank(content) {
		return "", tokenFileError("secret file is blank (empty or only white space and default-ignorable characters)", pointFile("a file holding the secret"))
	}
	if trimmed, ok := strings.CutSuffix(content, "\n"); ok {
		content = strings.TrimSuffix(trimmed, "\r")
	}
	return content, nil
}

// readTokenFile reads path, opened without blocking on a FIFO, which the
// regular-file check then refuses.
func readTokenFile(path string) (data []byte, err error) {
	f, err := os.OpenFile(path, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return nil, unreadable("open", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			data, err = nil, unreadable("close", cerr)
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, unreadable("stat", err)
	}
	if !info.Mode().IsRegular() {
		return nil, tokenFileError(fmt.Sprintf("secret file could not be read: not a regular file (mode %s)", info.Mode()),
			pointFile("a readable regular file"))
	}
	if info.Size() > maxTokenFile {
		return nil, tokenFileError(fmt.Sprintf("secret file is %d bytes, exceeds %d byte limit", info.Size(), maxTokenFile),
			pointFile("the secret's own file"))
	}
	data, err = io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	if err != nil {
		return nil, unreadable("read", err)
	}
	if len(data) > maxTokenFile {
		return nil, tokenFileError(fmt.Sprintf("secret file grew past the %d byte limit during read", maxTokenFile),
			pointFile("a file nothing is writing to"))
	}
	return data, nil
}

func tokenFileError(detail, fix string) error {
	return errors.New("secret from " + EnvTokenFile + ": " + detail + "; " + fix)
}

func pointFile(file string) string { return "point " + EnvTokenFile + " at " + file }

// unreadable names the step that failed and the errno and fs reasons of
// err, which carry no path: an *fs.PathError's text would name the file.
func unreadable(step string, err error) error {
	var texts []string
	errno, hasErrno := errors.AsType[syscall.Errno](err)
	if hasErrno {
		texts = append(texts, errno.Error())
	}
	for _, r := range osReasons {
		if errors.Is(err, r) && (!hasErrno || !errors.Is(errno, r)) {
			texts = append(texts, r.Error())
		}
	}
	text := "unrecognized reason"
	if len(texts) > 0 {
		text = strings.Join(texts, ", ")
	}
	return tokenFileError("secret file could not be read: "+step+": "+text, pointFile("a readable regular file"))
}

// isBlank reports whether s is empty or holds only characters for which
// blank is true.
func isBlank(s string) bool {
	for _, c := range s {
		if !blank(c) {
			return false
		}
	}
	return true
}

// blank reports whether c is White_Space or Default_Ignorable_Code_Point,
// the rule go/envx v3.0.0-dev.20 gives a blank secret. Go has no table for
// the second, so blank derives it as Unicode's DerivedCoreProperties.txt
// does: Other_Default_Ignorable_Code_Point, the format characters (Cf) and
// the variation selectors, less White_Space, less
// Prepended_Concatenation_Mark, less U+FFF9 to U+FFFB and U+13430 to
// U+1343F.
func blank(c rune) bool {
	switch {
	case unicode.In(c, unicode.White_Space, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
		return true
	case !unicode.Is(unicode.Cf, c), unicode.Is(unicode.Prepended_Concatenation_Mark, c):
		return false
	}
	return (c < 0xFFF9 || c > 0xFFFB) && (c < 0x13430 || c > 0x1343F)
}

// hasDotDot reports whether p, past its volume name, has a ".." component.
func hasDotDot(p string) bool {
	slashed := filepath.ToSlash(p)
	for component := range strings.SplitSeq(slashed[len(filepath.VolumeName(p)):], "/") {
		if component == ".." {
			return true
		}
	}
	return false
}
