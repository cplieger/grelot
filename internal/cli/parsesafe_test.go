package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unsafeWord answers why Codex's Windows command parser refuses word, or ""
// when it accepts it. It mirrors lower_command_text in codex-rs
// shell-command/src/command_safety/powershell_tree_sitter.rs. A refused word sends the whole command past
// the host's allow rules, to an approval or the sandbox.
//
// PowerShell also reads a typographic single quote as a plain one, wherever
// it stands outside double quotes.
func unsafeWord(word string) string {
	switch {
	case word == "":
		return ""
	case !strings.HasPrefix(word, `"`) && strings.ContainsAny(word, "\u2018\u2019\u201a\u201b"):
		return "a word holding a typographic quote"
	case len(word) > 1 && strings.Count(word, "'") == 2 && strings.HasSuffix(word, "'") && (word[0] == '\'' || strings.Contains(word, "='")):
		return ""
	case strings.HasPrefix(word, `"`) && strings.HasSuffix(word, `"`) && len(word) > 1:
		if strings.Contains(word, "$") {
			return "$ in a double-quoted word"
		}
		return ""
	case strings.ContainsAny(word, "$@'\"(){}[];|&><,"):
		return "a bare word holding a PowerShell character"
	case word[0] >= '0' && word[0] <= '9' && strings.Trim(word, "0123456789") != "":
		return "a bare word starting with a digit"
	}
	return ""
}

func TestUnsafeWord(t *testing.T) {
	for word, refused := range map[string]bool{
		"--keep=14d": false, "14d": true, "4812": false, "@me": true, "'@me'": false, "--desc='what you do'": false, "a,b": true, "'a,b'": false,
		`"$HOME"`: true, `"no change"`: false, "/workspace/subflux": false, "'/workspace/o\u2019reilly'": true,
	} {
		if got := unsafeWord(word) != ""; got != refused {
			t.Errorf("unsafeWord(%q) refuses: %v, want %v", word, got, refused)
		}
	}
}

// shellWords splits a command into its words, a quoted run staying one word.
func shellWords(cmd string) []string {
	var out []string
	var b strings.Builder
	quote := byte(0)
	for i := range len(cmd) {
		c := cmd[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ' ':
			if b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteByte(c)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// spans are the commands in a text: what stands between two ticks and begins with grelot, or
// hands something to it.
func spans(text string) []string {
	var out []string
	parts := strings.Split(text, "`")
	for i := 1; i < len(parts); i += 2 {
		if strings.HasPrefix(parts[i], "grelot ") || strings.Contains(parts[i], "| grelot ") {
			out = append(out, parts[i])
		}
	}
	return out
}

var (
	placeholder = regexp.MustCompile(`<[^<>]*>(?:,\.\.\.)?`)
	verb        = regexp.MustCompile(`%d|\{item\}`) // a number. Any other value goes through quoted
)

// checkSafe fails for a command that bash and PowerShell, and the check of a tool in front of
// it, do not take as it stands. A placeholder stands for a word.
func checkSafe(t *testing.T, where string, commands []string) {
	t.Helper()
	for _, c := range commands {
		filled := verb.ReplaceAllString(placeholder.ReplaceAllString(c, "x"), "7")
		for part := range strings.SplitSeq(filled, " | ") {
			for _, w := range shellWords(part) {
				if why := unsafeWord(w); why != "" {
					t.Errorf("%s: `%s`: %s, %q", where, c, why, w)
				}
			}
		}
	}
}

// Every command that grelot prints runs in bash and in PowerShell as it stands: those in its
// own texts, and those in the files of the tools.
func TestCommands_areParseSafe(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(node ast.Node) bool {
			if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					n += len(spans(s))
					checkSafe(t, name, spans(s))
				}
			}
			return true
		})
	}
	if n < 30 {
		t.Errorf("found %d commands in the texts", n)
	}
	checkSafe(t, "the manual", spans(strings.NewReplacer("[", "", "]", "", `\|`, " ").Replace(manual)))
	tools, _ := filepath.Glob("../../providers/*.json")
	for _, name := range tools {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		checkSafe(t, name, spans(string(b)))
	}
	pages := []string{"../../README.md"}
	for _, where := range []string{"../../docs/*.md", "../../docs/hosts/*.md"} {
		more, _ := filepath.Glob(where)
		pages = append(pages, more...)
	}
	n = 0
	for _, name := range pages {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		commands := inPage(string(b))
		n += len(commands)
		checkSafe(t, name, commands)
	}
	if n < 30 {
		t.Errorf("found %d commands in the docs", n)
	}
}

// inPage are the commands in a page: those between ticks in a line, but for two in one, and those in a block of code.
func inPage(page string) (all []string) {
	block := false
	for l := range strings.Lines(page) {
		l = strings.TrimSpace(l)
		switch _, piped, is := strings.Cut(l, "| grelot "); {
		case strings.HasPrefix(l, "```"):
			block = !block
		case !block:
			line := strings.NewReplacer("[", "", "]", "", `\\|`, " ").Replace(l)
			all = append(all, slices.DeleteFunc(spans(line), func(c string) bool { return strings.Contains(c, "&&") })...)
		case strings.HasPrefix(l, "grelot "):
			l, _, _ = strings.Cut(l, "  #")
			all = append(all, l)
		case is:
			all = append(all, "grelot "+piped)
		}
	}
	return all
}

// What stands in a printed command is what bash reads there, and PowerShell and the check in
// front of it take it for one word.
func TestQuoted(t *testing.T) {
	for v, writable := range map[string]bool{
		"/workspace/x": true, "4812": true, "14d": true, "@eve": true, "two words": true, "/workspace/o'neil": true, "o\u2019reilly": true,
		"$HOME": true, "!!": true, `C:\my files\1.md`: true, "a;b": true, "a|b && c": true, "$(id)": true, "a > b": true, "--as=x": true, "-n": true,
		"it's $5": false, `C:\o'neil\1.md`: false, "it's it!": false, "`id`": false, `say "x"`: false, "two\nlines": false, "\u201cx\u201d": false, "\u202ex": false,
	} {
		q := quoted(v)
		if (q != unwritable) != writable {
			t.Errorf("quoted(%q) = %q, want that it can be written: %t", v, q, writable)
		}
		if q == unwritable {
			continue
		}
		if got, err := exec.CommandContext(t.Context(), "bash", "-c", "printf %s "+q).Output(); err != nil || string(got) != v {
			t.Errorf("bash reads %s as %q, want %q: %v", q, got, v, err)
		}
		if why := unsafeWord(q); why != "" {
			t.Errorf("quoted(%q) = %s: %s", v, q, why)
		}
		checkSafe(t, v, []string{"grelot show " + opt("find", v)})
	}
}

func TestToRun(t *testing.T) {
	r := newRun(t, "show")
	r.helper, r.providerFlag = "scout", "kiro-cli"
	if got := r.toRun("", "show", quoted("/workspace/o'neil"), opt("find", ""), opt("since", "2026-12-26T10:00:00Z")); got != "`grelot --provider=kiro-cli --as=scout show \"/workspace/o'neil\" --since='2026-12-26T10:00:00Z'`" {
		t.Errorf("toRun() = %s", got)
	}
	if got := r.toRun("do it yourself", "show", quoted("it's $5")); got != "do it yourself" {
		t.Errorf("toRun() = %s", got)
	}
}

// "One place through which everything printed goes."
func TestOutput_goesThroughOnePlace(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "out.go" {
			continue
		}
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if regexp.MustCompile(`fmt\.(Fp|P)rint|\.Stdout\b.*Write|\.Stderr\b.*Write|os\.Std`).MatchString(line) && !strings.Contains(line, "Fprintf(f, ") {
				t.Errorf("%s:%d prints by itself: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestPrinter(t *testing.T) {
	var b strings.Builder
	p := &printer{w: &b}
	p.say("a %s b %d", "x\ny\x1b[2J\u202e", 7)
	p.quote([]string{"one\x1b\r", "", "\u2028grelot: x"})
	p.json([]byte("{\"a\":\"\u202ex\u0085\u2028\"}\n"))
	want := "a x y [2J  b 7\n  | one\n  |\n  |  grelot: x\n{\"a\":\"\\u202ex\\u0085\\u2028\"}\n"
	if b.String() != want {
		t.Errorf("printed\n%q, want\n%q", b.String(), want)
	}
}
