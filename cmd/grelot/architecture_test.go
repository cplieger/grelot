package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"go/build/constraint"
	"go/scanner"
	"go/token"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf16"
)

// toolNames are matched anywhere in an identifier, literal or comment. Every
// tool-specific fact belongs in a provider file, never in Go code.
var toolNames = []string{"marotte", "claude", "codex", "kiro", "copilot", "antigravity"}

func TestNoToolNamesInCode(t *testing.T) {
	hits, err := toolNameHits(moduleRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		t.Errorf("%s: a tool name in Go code; move the fact to a provider file", h)
	}
}

// The repository is public, so no file git tracks, or would add, names a
// host by its address on a private network: an example takes a
// documentation address (RFC 5737).
func TestNoPrivateNetworkAddresses(t *testing.T) {
	root := moduleRoot(t)
	git, err := exec.LookPath("git")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("CI is set and there is no git command: %v", err)
		}
		t.Skipf("no git command to list the repository's files: %v", err)
	}
	out, err := exec.CommandContext(t.Context(), git, "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		// A source copy with no repository, such as a module download.
		if os.Getenv("CI") != "" {
			t.Fatalf("CI is set and git cannot list the repository's files: %v", err)
		}
		t.Skipf("git cannot list the repository's files: %v", err)
	}
	for name := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if path.Base(name) == "openapi.json" { // written from the libraries' own texts too
			continue
		}
		if path.Base(name) == "openapi.json" { // written from the libraries' own texts too
			continue
		}
		if path.Base(name) == "openapi.json" { // written from the libraries' own texts too
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range privateAddressLines(data) {
			t.Errorf("%s:%d: a private network address; use one from 192.0.2.0/24, 198.51.100.0/24 or 203.0.113.0/24", name, n)
		}
	}
}

var (
	dottedQuad  = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	sharedSpace = netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64}), 10)
)

// privateAddressLines answers the lines of data that hold an address of a
// private, shared (RFC 6598) or link-local IPv4 network. A file that starts
// with a UTF-16 byte order mark is read both as UTF-16 and as bytes, since
// a binary file can start with those bytes too.
func privateAddressLines(data []byte) []int {
	texts := [][]byte{data}
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		order = binary.LittleEndian
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		order = binary.BigEndian
	}
	if order != nil {
		units := make([]uint16, (len(data)-2)/2)
		for i := range units {
			units[i] = order.Uint16(data[2+2*i:])
		}
		texts = append(texts, []byte(string(utf16.Decode(units))))
	}
	var lines []int
	for _, text := range texts {
		for i, l := range bytes.Split(text, []byte("\n")) {
			if slices.ContainsFunc(dottedQuad.FindAll(l, -1), func(b []byte) bool {
				a, err := netip.ParseAddr(string(b))
				return err == nil && (a.IsPrivate() || a.IsLinkLocalUnicast() || sharedSpace.Contains(a))
			}) {
				lines = append(lines, i+1)
			}
		}
	}
	slices.Sort(lines)
	return slices.Compact(lines)
}

func TestPrivateAddressLines(t *testing.T) {
	quad := func(a, b, c, d byte) string { return netip.AddrFrom4([4]byte{a, b, c, d}).String() }
	utf16LE := func(s string) string {
		b := []byte{0xff, 0xfe}
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.LittleEndian.AppendUint16(b, u)
		}
		return string(b)
	}
	cases := []struct {
		name, in string
		want     []int
	}{
		{"each private network", "a " + quad(10, 1, 2, 3) + "\n" + quad(172, 31, 0, 1) + ":9737\nok\nhttp://" + quad(192, 168, 7, 7) + "/", []int{1, 2, 4}},
		{"shared and link-local", quad(100, 127, 0, 1) + "\n" + quad(169, 254, 1, 1), []int{1, 2}},
		{"documentation, loopback and public", quad(192, 0, 2, 1) + " " + quad(127, 0, 0, 1) + " " + quad(100, 128, 0, 1) + " " + quad(172, 32, 0, 1), nil},
		{"no address", "10.0.0.256 v1.2.0.1", nil},
		{"a binary file", "\x00\x01" + quad(10, 9, 8, 7) + "\x00", []int{1}},
		{"UTF-16", utf16LE("x\r\nhost: " + quad(10, 0, 0, 1) + "\r\n"), []int{2}},
		{"a binary file starting like UTF-16", "\xff\xfe\x00" + quad(10, 2, 3, 4) + "\x00", []int{1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := privateAddressLines([]byte(c.in)); !slices.Equal(got, c.want) {
				t.Errorf("lines %v, want %v", got, c.want)
			}
		})
	}
}

// toolNameHits tokenizes every non-test Go file under root and reports each
// tool name as "path:line: name". It skips directories named testdata and
// paths starting with a dot, which hold checkouts and editor state.
func toolNameHits(root string) ([]string, error) {
	var hits []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "testdata" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") {
			return nil
		}
		found, err := fileToolNames(path)
		hits = append(hits, found...)
		return err
	})
	return hits, err
}

func fileToolNames(path string) ([]string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var errs scanner.ErrorList
	var s scanner.Scanner
	s.Init(fset.AddFile(path, -1, len(src)), src, errs.Add, scanner.ScanComments)
	var hits []string
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.IDENT && tok != token.STRING && tok != token.COMMENT {
			continue
		}
		for _, n := range namesIn(lit) {
			hits = append(hits, fmt.Sprintf("%s: %s", fset.Position(pos), n))
		}
	}
	if errs.Len() > 0 {
		return hits, errs.Err()
	}
	return hits, nil
}

// namesIn reports the tool names one token holds. kas is a common run of
// letters (taskAssign), so it counts only as a whole word or identifier
// segment; cursor is an ordinary word (the read cursor, bbolt's Cursor), so
// it counts only as a string literal equal to the provider's name, the one
// token strconv.Unquote accepts.
func namesIn(lit string) []string {
	var found []string
	lower := strings.ToLower(lit)
	for _, n := range toolNames {
		if strings.Contains(lower, n) {
			found = append(found, n)
		}
	}
	if hasSegment(lit, "kas") {
		found = append(found, "kas")
	}
	if s, err := strconv.Unquote(lit); err == nil && strings.EqualFold(s, "cursor") {
		found = append(found, `"cursor"`)
	}
	return found
}

// hasSegment reports whether text holds want, case-insensitively, as a whole
// run of letters or a camel-case segment of one: kasHost and KASHost split
// into kas and Host, taskAssign into task and Assign.
func hasSegment(text, want string) bool {
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return !unicode.IsLetter(r) }) {
		r := []rune(word)
		start := 0
		for i := 1; i <= len(r); i++ {
			if i < len(r) && !camelBoundary(r, i) {
				continue
			}
			if strings.EqualFold(string(r[start:i]), want) {
				return true
			}
			start = i
		}
	}
	return false
}

// camelBoundary reports whether a segment starts at r[i]: a lower-case letter
// followed by an upper-case one, or the last capital of an acronym followed by
// a lower-case letter (the H of KASHost).
func camelBoundary(r []rune, i int) bool {
	prev, cur := r[i-1], r[i]
	if unicode.IsLower(prev) && unicode.IsUpper(cur) {
		return true
	}
	return i+1 < len(r) && unicode.IsUpper(prev) && unicode.IsUpper(cur) && unicode.IsLower(r[i+1])
}

func TestToolNameHitsPlantedTree(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{
			name:  "host segment in an identifier",
			files: map[string]string{"a.go": "package a\n\nvar kasHost = 1\n"},
			want:  []string{"a.go:3:5: kas"},
		},
		{
			name:  "host in capitals in a comment",
			files: map[string]string{"a.go": "// KAS\npackage a\n"},
			want:  []string{"a.go:1:1: kas"},
		},
		{
			name:  "acronym segment before a word",
			files: map[string]string{"a.go": "package a\n\nvar KASHost, hostKas, kas_port = 1, 2, 3\n"},
			want:  []string{"a.go:3:5: kas", "a.go:3:14: kas", "a.go:3:23: kas"},
		},
		{
			name:  "host letters inside an ordinary word",
			files: map[string]string{"a.go": "package a\n\n// tasks and Kasbah.\nvar taskAssign, masks = 1, 2\n"},
		},
		{
			name: "each name in an identifier, a literal and a comment",
			files: map[string]string{"a.go": "package a\n\n" +
				"var useMarotte = \"Claude\"\n" +
				"// CODEX\n" +
				"var x = `KiroHost`\n" +
				"var githubCopilot, AntiGravity = 1, 2\n"},
			want: []string{
				"a.go:3:5: marotte", "a.go:3:18: claude", "a.go:4:1: codex",
				"a.go:5:9: kiro", "a.go:6:5: copilot", "a.go:6:20: antigravity",
			},
		},
		{
			name:  "cursor provider name as a literal",
			files: map[string]string{"a.go": "package a\n\nvar a, b = \"cursor\", `Cursor`\n"},
			want:  []string{"a.go:3:12: \"cursor\"", "a.go:3:22: \"cursor\""},
		},
		{
			name: "cursor as an ordinary word",
			files: map[string]string{"a.go": "package a\n\n// the read cursor\n" +
				"var cursor, readCursor = \"cursor position\", 1\n"},
		},
		{
			name: "scratch file in a package",
			files: map[string]string{
				"internal/x/x.go":       "package x\n",
				"internal/x/scratch.go": "package x\n\n/* try the claude hook */\n",
			},
			want: []string{"internal/x/scratch.go:3:1: claude"},
		},
		{
			name: "embed declaration in the providers folder",
			files: map[string]string{
				"providers/embed.go":     "// Package providers holds the marotte file.\npackage providers\n",
				"providers/marotte.yaml": "name: marotte\n",
			},
			want: []string{"providers/embed.go:1:1: marotte"},
		},
		{
			name: "files the rule exempts",
			files: map[string]string{
				"a_test.go":         "package a\n\nvar marotte, kasHost = \"cursor\", 1\n",
				"providers/kiro.md": "kiro and KAS\n",
				"testdata/a.go":     "package a // codex\n",
				".worktrees/x/a.go": "package a // codex\n",
				"internal/.a.go":    "package internal // codex\n",
			},
		},
		{
			name: "files whose path starts with an underscore",
			files: map[string]string{
				"_old/a.go":          "package a // codex\n",
				"internal/_draft.go": "package internal // codex\n",
			},
			want: []string{"_old/a.go:1:11: codex", "internal/_draft.go:1:18: codex"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := plantTree(t, tc.files)
			got, err := toolNameHits(root)
			if err != nil {
				t.Fatal(err)
			}
			want := make([]string, len(tc.want))
			for i, w := range tc.want {
				want[i] = filepath.Join(root, w)
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("hits:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	t.Run("root given as the working directory", func(t *testing.T) {
		t.Chdir(plantTree(t, map[string]string{"a.go": "package a // codex\n"}))
		got, err := toolNameHits(".")
		if err != nil {
			t.Fatal(err)
		}
		if want := "a.go:1:11: codex"; strings.Join(got, "\n") != want {
			t.Errorf("hits %q, want %q", got, want)
		}
	})
	t.Run("file that does not tokenize", func(t *testing.T) {
		root := plantTree(t, map[string]string{"a.go": "package a\n\nvar s = \"open\n"})
		if _, err := toolNameHits(root); err == nil {
			t.Error("toolNameHits answered no error for an unterminated literal")
		}
	})
}

func plantTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// The module's two programs: the client every agent runs, for every
// system the release ships, and the server, which runs only in the Linux
// image.
const (
	clientPkg = "github.com/cplieger/grelot/v2/cmd/grelot"
	modPath   = "github.com/cplieger/grelot/v2"
)

// clientTargets are the systems and architectures the client ships for
// (ci's release-assets.sh BINARY_TARGETS).
var clientTargets = []struct{ goos, goarch string }{
	{"linux", "amd64"},
	{"linux", "arm64"},
	{"darwin", "amd64"},
	{"darwin", "arm64"},
	{"windows", "amd64"},
	{"windows", "arm64"},
}

// clientPackages are the only packages besides the standard library the
// client may link: its own. No first-party library or other module is
// among them, so the client builds from the standard library alone.
var clientPackages = []string{
	clientPkg,
	modPath + "/providers",
	modPath + "/internal/canon",
	modPath + "/internal/cli",
	modPath + "/internal/client",
	modPath + "/internal/hook",
	modPath + "/internal/proctree",
	modPath + "/internal/protopath",
	modPath + "/internal/provider",
	modPath + "/internal/safetext",
	modPath + "/internal/statefile",
	modPath + "/internal/transport",
	modPath + "/internal/update",
	modPath + "/internal/version",
	modPath + "/internal/where",
	modPath + "/internal/yamlite",
}

// serverDirs hold the server's files, which build only on Linux. Each
// must hold a Go file of its own.
var serverDirs = []string{"cmd/grelotd", "internal/serve", "internal/talk"}

// moduleRoot answers the folder of the module's go.mod, found from the
// test's working directory up.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's working directory")
		}
		dir = parent
	}
}

// goTool answers the go command, or skips the test when there is none,
// except under CI, where a missing go command fails it.
func goTool(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("go")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("CI is set and there is no go command: %v", err)
		}
		t.Skipf("no go command to list the client's packages: %v", err)
	}
	return path
}

// statSources stats every Go file, go.mod and go.sum under root, testdata
// included, since an import can name a package there, so the test
// cache, which records the test's own file reads but not its child's,
// runs the test again when one of them changes.
func statSources(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") || d.Name() == "go.mod" || d.Name() == "go.sum" {
			_, err = os.Stat(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// goList runs go list args from root for one target, with cgo off, and
// answers its standard output; any error or any output on stderr fails
// the test.
func goList(t *testing.T, tool, root, goos, goarch string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), tool, append([]string{"list"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=readonly")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil || stderr.Len() > 0 {
		t.Fatalf("go list %s for %s/%s: %v\n%s", strings.Join(args, " "), goos, goarch, err, stderr.String())
	}
	return stdout.String()
}

// TestClientIsStdlibOnly lists the packages the client links on each system
// it ships for, test files left out, and refuses every one that is neither
// in the standard library nor one of the client's own, naming the import
// chain that reaches it: a server package, a first-party library and any
// other module alike.
func TestClientIsStdlibOnly(t *testing.T) {
	tool, root := goTool(t), moduleRoot(t)
	statSources(t, root)
	for _, tg := range clientTargets {
		t.Run(tg.goos+"-"+tg.goarch, func(t *testing.T) {
			t.Parallel()
			deps := strings.Fields(goList(t, tool, root, tg.goos, tg.goarch,
				"-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./cmd/grelot"))
			if !slices.Contains(deps, clientPkg) {
				t.Fatalf("go list names no %s among %d packages; the check would pass on nothing", clientPkg, len(deps))
			}
			var refused []string
			for _, d := range deps {
				if !slices.Contains(clientPackages, d) {
					refused = append(refused, d)
				}
			}
			if len(refused) == 0 {
				return
			}
			graph := importGraph(t, goList(t, tool, root, tg.goos, tg.goarch,
				"-deps", "-f", "{{.ImportPath}}:{{range .Imports}} {{.}}{{end}}", "./cmd/grelot"))
			for _, r := range refused {
				t.Errorf("the client links %s, which is not the standard library or a client package: %s", r, strings.Join(importChain(graph, clientPkg, r), " -> "))
			}
		})
	}
}

// importGraph reads go list's "path: import import..." lines.
func importGraph(t *testing.T, out string) map[string][]string {
	t.Helper()
	graph := map[string][]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		pkg, imports, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			t.Fatalf("go list line %q has no colon", sc.Text())
		}
		graph[pkg] = strings.Fields(imports)
	}
	return graph
}

// importChain answers the shortest import path from from to to in graph,
// both ends included, or just to when there is none.
func importChain(graph map[string][]string, from, to string) []string {
	prev := map[string]string{from: ""}
	queue := []string{from}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		if pkg == to {
			var chain []string
			for p := to; p != ""; p = prev[p] {
				chain = append(chain, p)
			}
			slices.Reverse(chain)
			return chain
		}
		for _, next := range graph[pkg] {
			if _, seen := prev[next]; !seen {
				prev[next] = pkg
				queue = append(queue, next)
			}
		}
	}
	return []string{to}
}

func TestImportChain(t *testing.T) {
	graph := map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}, "d": {"e"}}
	if got := strings.Join(importChain(graph, "a", "e"), " "); got != "a b d e" {
		t.Errorf("chain %q, want a b d e", got)
	}
	if got := strings.Join(importChain(graph, "a", "x"), " "); got != "x" {
		t.Errorf("chain to an unreachable package %q, want x alone", got)
	}
}

// nonLinux are the systems a server file must not build for. android also
// satisfies the linux tag, and no one builds grelot for it, so it is left
// out; ios also satisfies darwin.
var nonLinux = []string{
	"aix", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "netbsd",
	"openbsd", "plan9", "solaris", "wasip1", "windows",
}

// unixLike are the systems the unix tag holds for (go/build's unixOS).
var unixLike = []string{
	"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios",
	"linux", "netbsd", "openbsd", "solaris",
}

// knownOS are the systems a tag can name, the ones above and linux.
var knownOS = append(slices.Clone(nonLinux), "android", "hurd", "linux", "zos")

// maxFreeTags bounds the non-system tags buildsOn tries every setting of;
// a line with more is taken to build everywhere.
const maxFreeTags = 16

// buildsOn reports whether expr can select a file on goos: a system tag
// holds for goos alone (unix for the Unix-like ones, darwin for ios too),
// and every other tag, an architecture, a release or a custom tag such as
// loadtest, is tried both set and unset, so any one build that takes the
// file counts.
func buildsOn(expr constraint.Expr, goos string) bool {
	var free []string
	for _, tag := range tagsOf(expr) {
		if tag != "unix" && !slices.Contains(knownOS, tag) && !slices.Contains(free, tag) {
			free = append(free, tag)
		}
	}
	if len(free) > maxFreeTags {
		return true
	}
	for set := range 1 << len(free) {
		if expr.Eval(func(tag string) bool {
			switch {
			case tag == "unix":
				return slices.Contains(unixLike, goos)
			case tag == "darwin" && goos == "ios":
				return true
			case slices.Contains(knownOS, tag):
				return tag == goos
			}
			return set&(1<<slices.Index(free, tag)) != 0
		}) {
			return true
		}
	}
	return false
}

// tagsOf answers every tag expr names, in order, repeats included.
func tagsOf(expr constraint.Expr) []string {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		return []string{e.Tag}
	case *constraint.NotExpr:
		return tagsOf(e.X)
	case *constraint.AndExpr:
		return append(tagsOf(e.X), tagsOf(e.Y)...)
	case *constraint.OrExpr:
		return append(tagsOf(e.X), tagsOf(e.Y)...)
	}
	return nil
}

// fileConstraint answers the //go:build expression of a Go file's header,
// nil when it has none.
func fileConstraint(src []byte) (constraint.Expr, error) {
	sc := bufio.NewScanner(bytes.NewReader(src))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case constraint.IsGoBuild(line):
			return constraint.Parse(line)
		case line == "", strings.HasPrefix(line, "//"):
			continue
		}
		return nil, nil
	}
	return nil, sc.Err()
}

// TestServerFilesAreLinuxOnly holds every Go file of the server's folders,
// tests included, to a //go:build line that excludes every other system,
// so go vet, the linter and the tests compile only the client on macOS
// and Windows.
func TestServerFilesAreLinuxOnly(t *testing.T) {
	root := moduleRoot(t)
	files := 0
	for _, dir := range serverDirs {
		inDir := 0
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			files++
			if filepath.Dir(path) == filepath.Join(root, filepath.FromSlash(dir)) {
				inDir++
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			expr, err := fileConstraint(src)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if expr == nil {
				t.Errorf("%s has no //go:build line; a server file starts with //go:build linux", filepath.ToSlash(rel))
				return nil
			}
			for _, goos := range nonLinux {
				if buildsOn(expr, goos) {
					t.Errorf("%s builds on %s (//go:build %s); a server file builds on linux only", filepath.ToSlash(rel), goos, expr)
					break
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if inDir == 0 {
			t.Errorf("%s holds no Go file of its own; the server's folders are %s", dir, strings.Join(serverDirs, ", "))
		}
	}
	if files < 10 {
		t.Errorf("found %d server files, want those of the server", files)
	}
}

func TestBuildsOn(t *testing.T) {
	cases := []struct {
		line  string
		linux bool
	}{
		{line: "//go:build linux", linux: true},
		{line: "//go:build loadtest && linux", linux: true},
		{line: "//go:build linux && loadtest", linux: true},
		{line: "//go:build linux && amd64", linux: true},
		{line: "//go:build !windows"},
		{line: "//go:build unix"},
		{line: "//go:build linux || darwin"},
		{line: "//go:build !linux"},
		{line: "//go:build loadtest"},
		{line: "//go:build linux || (darwin && !loadtest)"},
		{line: "//go:build (linux && !loadtest) || (linux && loadtest)", linux: true},
		{line: "//go:build ios"},
	}
	for _, c := range cases {
		t.Run(strings.TrimPrefix(c.line, "//go:build "), func(t *testing.T) {
			expr, err := constraint.Parse(c.line)
			if err != nil {
				t.Fatal(err)
			}
			other := slices.ContainsFunc(nonLinux, func(goos string) bool { return buildsOn(expr, goos) })
			if onlyLinux := buildsOn(expr, "linux") && !other; onlyLinux != c.linux {
				t.Errorf("linux only = %v, want %v", onlyLinux, c.linux)
			}
		})
	}
	t.Run("ios takes ios and darwin files", func(t *testing.T) {
		ios, darwin := constraint.Expr(&constraint.TagExpr{Tag: "ios"}), constraint.Expr(&constraint.TagExpr{Tag: "darwin"})
		if !buildsOn(ios, "ios") || !buildsOn(darwin, "ios") || buildsOn(ios, "darwin") {
			t.Errorf("ios file on ios %v, darwin file on ios %v, ios file on darwin %v; want true, true, false",
				buildsOn(ios, "ios"), buildsOn(darwin, "ios"), buildsOn(ios, "darwin"))
		}
	})
	t.Run("more free tags than it tries", func(t *testing.T) {
		var expr constraint.Expr = &constraint.TagExpr{Tag: "linux"}
		for i := range maxFreeTags + 1 {
			expr = &constraint.AndExpr{X: expr, Y: &constraint.TagExpr{Tag: fmt.Sprintf("t%d", i)}}
		}
		if !buildsOn(expr, "darwin") {
			t.Error("a line past the free-tag bound is taken as linux only, want it taken to build everywhere")
		}
	})
	t.Run("a header without a constraint", func(t *testing.T) {
		expr, err := fileConstraint([]byte("// Package x does y.\npackage x\n\n//go:build linux\n"))
		if err != nil || expr != nil {
			t.Errorf("constraint %v, error %v; want none: a //go:build line after the package clause is a comment", expr, err)
		}
	})
}
