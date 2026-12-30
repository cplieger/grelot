package main

import (
	"bytes"
	"encoding/binary"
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
	"unicode/utf16"

	"github.com/cplieger/grelot/internal/jsonfile"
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
			c := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}} {{join .Imports \" \"}}{{end}}", "./cmd/grelot")
			c.Dir = root(t)
			c.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=readonly")
			out, err := c.Output()
			if err != nil {
				t.Fatalf("go list: %v", err)
			}
			imports := map[string][]string{}
			for l := range strings.Lines(string(out)) {
				if all := strings.Fields(l); len(all) > 0 {
					imports[all[0]] = all[1:]
				}
			}
			if imports[clientPackages[0]] == nil {
				t.Fatalf("go list names %d packages, and not the program", len(imports))
			}
			for p := range imports {
				if !slices.Contains(clientPackages, p) {
					t.Errorf("the program links %s", strings.Join(chain(imports, clientPackages[0], p), ", by that "))
				}
			}
		})
	}
}

// chain is a shortest way along which one package comes to link another, that one alone when there is none.
func chain(imports map[string][]string, from, to string) []string {
	by := map[string]string{from: ""}
	for next := []string{from}; len(next) > 0; next = next[1:] {
		for _, p := range imports[next[0]] {
			if _, seen := by[p]; !seen {
				by[p] = next[0]
				next = append(next, p)
			}
		}
	}
	way := []string{to}
	for p := by[to]; p != ""; p = by[p] {
		way = slices.Insert(way, 0, p)
	}
	return way
}

func TestChain(t *testing.T) {
	imports := map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}, "d": {"e", "a"}}
	for to, want := range map[string]string{"e": "a b d e", "x": "x"} {
		if got := strings.Join(chain(imports, "a", to), " "); got != want {
			t.Errorf("chain to %s: %s, want %s", to, got, want)
		}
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
// file. Cursor is one only as a whole text with a capital, since lists have a cursor, and kas
// only as a word of its own.
var toolNames = regexp.MustCompile("(?i:marotte|claude|codex|kiro|copilot|antigravity)|^[\"`]Cursor[\"`]$|(?:\\b|_)kas(?:[A-Z_]|\\b)|KAS|[a-z]Kas(?:[A-Z_]|\\b)")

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
		"package a\nvar a, b = \"Cursor\", `Cursor`\n": 2, "package a // the read cursor\nvar cursor = \"cursor position\"\n": 0,
		"package a\nvar kasHost, hostKas, KASHost, kas_port = 1, 2, 3, 4\n": 4, "package a // tasks and Kasbah\nvar masks = 1\n": 0,
	} {
		if got := toolsIn("a.go", []byte(text)); len(got) != want {
			t.Errorf("toolsIn(%q) = %v, want %d", text, got, want)
		}
	}
}

// Each tool that has a file is one of those names.
func TestToolNames_all(t *testing.T) {
	files, _ := filepath.Glob("../../providers/*.json")
	if len(files) < 5 {
		t.Fatalf("%d files", len(files))
	}
	for _, file := range files {
		if name := strings.TrimSuffix(filepath.Base(file), ".json"); !toolNames.MatchString(`"` + strings.ToUpper(name[:1]) + name[1:] + `"`) {
			t.Errorf("nobody looks for %s in the code", name)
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
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		data, err := os.ReadFile(filepath.Join(root(t), name))
		if err != nil {
			continue // it was deleted, or is no file
		}
		for _, line := range privateLines(data) {
			t.Errorf("%s:%d names an address of a private network", name, line)
		}
	}
}

var shared = netip.MustParsePrefix("100.64.0.0/10")

// privateLines are the lines that name such an address, also in a file that Windows has written in UTF-16.
func privateLines(data []byte) (lines []int) {
	for i, line := range bytes.Split(jsonfile.Text(data), []byte("\n")) {
		if slices.ContainsFunc(dottedQuad.FindAll(line, -1), func(quad []byte) bool {
			a, err := netip.ParseAddr(string(quad))
			return err == nil && (a.IsPrivate() || a.IsLinkLocalUnicast() || shared.Contains(a)) && !bytes.Contains(line, []byte("MustParsePrefix"))
		}) {
			lines = append(lines, i+1)
		}
	}
	return lines
}

func TestPrivateLines(t *testing.T) {
	at := func(a, b, c, d byte) string { return netip.AddrFrom4([4]byte{a, b, c, d}).String() }
	wide := []byte{0xff, 0xfe}
	for _, r := range utf16.Encode([]rune("x\r\nhost: " + at(10, 0, 0, 1) + "\r\n")) {
		wide = binary.LittleEndian.AppendUint16(wide, r)
	}
	for name, c := range map[string]struct {
		data []byte
		want []int
	}{
		"each private network":     {[]byte("a " + at(10, 1, 2, 3) + "\n" + at(172, 31, 0, 1) + ":80\nok\nhttp://" + at(192, 168, 7, 7) + "/"), []int{1, 2, 4}},
		"shared, and of one cable": {[]byte(at(100, 127, 0, 1) + "\n" + at(169, 254, 1, 1)), []int{1, 2}},
		"examples and public ones": {[]byte(at(192, 0, 2, 1) + " " + at(127, 0, 0, 1) + " " + at(100, 128, 0, 1) + " " + at(172, 32, 0, 1) + " 10.0.0.256"), nil},
		"in UTF-16":                {wide, []int{2}},
		"in a program":             {[]byte("\x00\x01" + at(10, 9, 8, 7) + "\x00"), []int{1}},
	} {
		if got := privateLines(c.data); !slices.Equal(got, c.want) {
			t.Errorf("%s: lines %v, want %v", name, got, c.want)
		}
	}
}
