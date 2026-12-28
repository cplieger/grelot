package main

import (
	"bytes"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/cplieger/grelot"

// clientPackages are all that the program links beside Go's own library: its own packages.
var clientPackages = []string{
	module + "/cmd/grelot", module + "/providers",
	module + "/internal/canon", module + "/internal/cli", module + "/internal/client", module + "/internal/hook",
	module + "/internal/jsonfile", module + "/internal/proctree", module + "/internal/protopath", module + "/internal/provider",
	module + "/internal/safetext", module + "/internal/statefile", module + "/internal/transport", module + "/internal/update",
	module + "/internal/version", module + "/internal/where", module + "/internal/wire",
}

// root is the folder of the module.
func root(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The program builds from Go's own library alone, on every system it ships for.
func TestClientIsStdlibOnly(t *testing.T) {
	for _, target := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		t.Run(strings.ReplaceAll(target, "/", "-"), func(t *testing.T) {
			goos, goarch, _ := strings.Cut(target, "/")
			c := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./cmd/grelot")
			c.Dir = root(t)
			c.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=readonly")
			out, err := c.Output()
			if err != nil {
				t.Fatalf("go list: %v", err)
			}
			got := strings.Fields(string(out))
			if !slices.Contains(got, clientPackages[0]) {
				t.Fatalf("go list names %d packages, and not the program", len(got))
			}
			for _, p := range got {
				if !slices.Contains(clientPackages, p) {
					t.Errorf("the program links %s", p)
				}
			}
		})
	}
}

// source runs do on every Go file of the module.
func source(t *testing.T, do func(path string, src []byte)) {
	t.Helper()
	dir := root(t)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != dir && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go"):
			return nil
		}
		src, err := os.ReadFile(path)
		if err == nil {
			rel, _ := filepath.Rel(dir, path)
			do(filepath.ToSlash(rel), src)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The server's files build on Linux only, so that nothing else is looked at on the other
// systems.
func TestServerFilesAreLinuxOnly(t *testing.T) {
	server := []string{"cmd/grelotd/", "cmd/wiregen/", "internal/server/", "internal/store/", "internal/obs/", "internal/push/"}
	seen := map[string]bool{}
	source(t, func(path string, src []byte) {
		for _, dir := range server {
			if strings.HasPrefix(path, dir) {
				seen[dir] = true
				if !bytes.HasPrefix(src, []byte("//go:build linux\n")) {
					t.Errorf("%s does not begin with //go:build linux", path)
				}
			}
		}
	})
	if len(seen) != len(server) {
		t.Errorf("files lie in %v, want in each of %v", seen, server)
	}
}

// toolNames are looked for in the words of the code. What belongs to one tool stands in its
// file.
var toolNames = regexp.MustCompile(`(?i)marotte|claude|codex|kiro|copilot|antigravity`)

func TestNoToolNamesInCode(t *testing.T) {
	source(t, func(path string, src []byte) {
		if strings.HasSuffix(path, "_test.go") {
			return
		}
		for _, hit := range toolsIn(path, src) {
			t.Errorf("%s: move what is about this tool to its file", hit)
		}
	})
	for text, want := range map[string]int{
		"package a\nvar claudeHome = 1\n": 1, "package a // for Codex\n": 1, "package a\nvar tool = 1\n": 0,
	} {
		if got := toolsIn("a.go", []byte(text)); len(got) != want {
			t.Errorf("toolsIn(%q) = %v, want %d", text, got, want)
		}
	}
}

// toolsIn are the names of tools in a file, by their place.
func toolsIn(path string, src []byte) []string {
	files := token.NewFileSet()
	var s scanner.Scanner
	s.Init(files.AddFile(path, -1, len(src)), src, nil, scanner.ScanComments)
	var hits []string
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return hits
		}
		if toolNames.MatchString(lit) {
			hits = append(hits, fmt.Sprintf("%s: %s", files.Position(pos), lit))
		}
	}
}

var dottedQuad = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)

// The repository is public: no file names a machine by its address in a private network. An
// example takes one of RFC 5737.
func TestNoPrivateNetworkAddresses(t *testing.T) {
	c := exec.CommandContext(t.Context(), "git", "-C", root(t), "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := c.Output()
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("git ls-files: %v", err)
		}
		t.Skipf("this is no clone: %v", err)
	}
	shared := netip.MustParsePrefix("100.64.0.0/10")
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		data, err := os.ReadFile(filepath.Join(root(t), name))
		if err != nil {
			continue // it was deleted, or is no file
		}
		for i, line := range bytes.Split(data, []byte("\n")) {
			for _, quad := range dottedQuad.FindAll(line, -1) {
				a, err := netip.ParseAddr(string(quad))
				if err == nil && (a.IsPrivate() || a.IsLinkLocalUnicast() || shared.Contains(a)) && !bytes.Contains(line, []byte("MustParsePrefix")) {
					t.Errorf("%s:%d names %s", name, i+1, a)
				}
			}
		}
	}
}
