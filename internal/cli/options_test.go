package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A wrong option asks for no list of all options: to work that out the library calls each one without a value, which reads from nowhere,
// and after such a fault a program on Windows can crash, https://go.dev/issue/81238.
func TestOptions_wrong(t *testing.T) {
	r := newRun(t, "show")
	fs := r.flags()
	r.refuseEmpty(fs)
	var said strings.Builder
	fs.SetOutput(&said)
	if err := fs.Parse([]string{"--nonsense"}); err == nil || strings.Contains(said.String(), "panic") {
		t.Errorf("it ends with %v and says\n%s", err, &said)
	}
}

// An option that is given empty is refused by its name: it is that of a variable without a value, and to pass over it has cost
// somebody a vote. Only the needs of an item are taken away by it.
func TestOptions_empty(t *testing.T) {
	everywhere := []string{"as", "provider", "json"}
	planned := []string{"task", "idea", "first", "needs", "ask", "choices", "rows", "closes", "keep", "file", "doc"}
	options := map[string][]string{
		"": nil, cmdRegister: {"desc", "paths"}, "set": {"desc", "paths", "name"}, "bye": nil, "who": nil,
		cmdInbox: {"wait", "limit", "again"}, "show": {"find", "since", "until", "by", "limit", "full", "to", "at", "more"},
		cmdPost: append([]string{"desc"}, planned...), cmdChange: append([]string{"title", "in", "forget-older"}, planned...), cmdReply: {"file", "choice"},
		cmdTake: nil, cmdGive: nil, cmdDone: nil, "drop": nil, "follow": {"stop"}, "watch": {"door"}, "update": {"check", "downgrade"}, "version": nil,
	}
	known := map[string]bool{"hooks": true} // a hook of a tool never fails, whatever stands there
	e, _, errs := env(t, "http://127.0.0.1:9")
	for command, its := range options {
		for _, option := range append(slices.Clone(everywhere), its...) {
			known[option] = true
			for _, empty := range []string{"", " ", "\u00a0"} {
				errs.Reset()
				args := []string{command, "--" + option + "=" + empty}
				if command == "" {
					args = args[1:]
				}
				code := Run(t.Context(), e, args)
				if refused := code == exitUsage && strings.Contains(errs.String(), "--"+option+" has no value"); refused == (command == cmdChange && option == "needs") {
					t.Errorf("%q ends with %d: %s", args, code, errs)
				}
			}
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?:fs|opts)\.(?:String|Bool|Int|Func|BoolFunc|StringVar|BoolVar|IntVar|Var)\((?:[^")]*(?:\([^)]*\))*[^")]*, )?"([a-z-]+)"`).FindAllStringSubmatch(string(text), -1) {
			if !known[m[1]] {
				t.Errorf("%s has --%s, which is not in the table here", file, m[1])
			}
		}
	}
}
