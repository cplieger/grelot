//go:build linux

package main_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// Nobody forces an old text through by writing the new state into the first line.
func TestFirstLine_changed(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	id, other := ann.doc("/workspace/x", "a plan", "one\n"), ann.doc("/workspace/x", "a plan", "one\n")
	old, now := t.TempDir(), t.TempDir()
	file := ann.ok("", "show", id, "--to", old).id(`Written: (\S+)`)
	newer := ann.ok("", "show", id, "--to", now).id(`Written: (\S+)`)
	write(t, newer, folder(t, now)[filepath.Base(newer)]+"the work of somebody else\n")
	ann.ok("", "change", id, "--file", newer)

	oldLine, _, _ := strings.Cut(folder(t, old)[filepath.Base(file)], "\n")
	newLine, _, _ := strings.Cut(folder(t, now)[filepath.Base(newer)], "\n")
	was, is := strings.Fields(oldLine), strings.Fields(newLine) // <!-- grelot <number> <tag> <sum> ... -->
	for what, line := range map[string]string{
		"the new state":          strings.Replace(oldLine, was[3], is[3], 1),
		"the new state and sum":  strings.NewReplacer(was[3], is[3], was[4], is[4]).Replace(oldLine),
		"the number of another":  strings.Replace(oldLine, "grelot "+id+" ", "grelot "+other+" ", 1),
		"a sum of one's own":     strings.Replace(oldLine, was[4], "0123456789abcdef", 1),
		"something that is none": strings.Replace(oldLine, was[3], "", 1),
	} {
		t.Run(what, func(t *testing.T) {
			ann := ann
			ann.t = t
			write(t, file, line+"\none\nand two\n")
			for _, item := range []string{id, other} {
				ann.run("", "change", item, "--file", file).ends(1).says("the first line of "+file+" was changed", "Write the item out anew: `grelot show ")
			}
			ann.run("", "show", id, "--to", old).ends(1).says(file + " is left as it is")
		})
	}
	ann.ok("", "show", id).says("| one\n", "| the work of somebody else\n").silent("and two")
	ann.ok("", "show", other).says("| one\n").silent("and two")
}

// "The program saves a document from nothing else" than such a file: its first line has to be renewed.
func TestFirstLine_onStdin(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	for what, id := range map[string]string{"a document": ann.doc("/workspace/x", "a plan", "one\n"), "a message": ann.post("/workspace/x", "a message", "one\n")} {
		dir := t.TempDir()
		file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
		text := folder(t, dir)[filepath.Base(file)]
		ann.run(text+"two\n", "change", id).ends(2).says("give it with --file")
		ann.ok("", "show", id).says("| one\n").silent("| two", "<!--")
		write(t, file, text+"two\n")
		ann.ok("", "change", id, "--file", file)
		if ann.ok("", "show", id).says("| one\n", "| two\n"); t.Failed() {
			t.Fatal(what)
		}
	}
}
