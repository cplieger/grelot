//go:build linux

package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// saveBack writes another text into a file of a document and saves it.
func (a agent) saveBack(id, file string, edit func(string) string) result {
	a.t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		a.t.Fatal(err)
	}
	line, text, _ := strings.Cut(string(b), "\n")
	if err := os.WriteFile(file, []byte(line+"\n"+edit(text)), 0o600); err != nil {
		a.t.Fatal(err)
	}
	return a.run("", "change", id, "--file", file)
}

// "An owner saves half a text over a whole one, another day passes, the whole one comes back."
func TestVersions(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	const whole = "# The plan\n\nthe first half\n\nthe second half\n"
	id, dir := ann.doc("/workspace/x", "a plan", whole), t.TempDir()
	file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
	ann.saveBack(id, file, func(text string) string { return text[:27] }).ends(0)
	eve.ok("", "show", id).silent("the second half")

	s.later(50 * time.Hour)
	r := eve.ok("", "show", id, "--at=2020-01-01").says("This is an older version, and not what the document says today: @ann saved it at ", "the second half")
	at := r.id(`saved it at (\S+)\.`)
	day, clock, _ := strings.Cut(at, "T")
	eve.ok("", "show", id, "--at="+day).says("This is what the document says today: @ann saved it at "+day+"T", "Older versions there are, by the clock here: "+day+" ("+clock+")").silent("the second half")
	eve.ok("", "show", id, "--at="+at).says("an older version", "the second half") // though both were saved within a second
	for _, end := range []string{"T23:59", "T23:59:59"} {
		eve.ok("", "show", id, "--at="+day+end).says("what the document says today")
	}

	// The file of today stands there already, unchanged, and holds the same number and the same state.
	r = ann.ok("", "show", id, "--at="+at, "--to", dir).says("an older version", "Written: "+file)
	if _, text := apart(t, id, folder(t, dir)[filepath.Base(file)]); text != whole {
		t.Errorf("the file holds %q, want the whole plan", text)
	}
	ann.shell(r.id("as in `([^`]+)`")).ends(0).says("Changed " + id)
	eve.ok("", "show", id).says("the second half")
	eve.ok("", "show", id, "--at="+day).says("an older version").silent("the second half") // what it replaced is kept in turn

	// Over a newer state it is refused like any other save.
	ann.ok("", "show", id, "--at="+at, "--to", dir)
	other := ann.ok("", "show", id, "--to", t.TempDir()).id(`Written: (\S+)`)
	ann.saveBack(id, other, func(text string) string { return text + "and more\n" }).ends(0)
	ann.saveBack(id, file, func(text string) string { return text }).ends(1).says("@ann has saved " + id + " at ")
	eve.ok("", "show", id).says("and more")

	eve.run("", "change", id, "--forget-older").ends(1).says(id + " is not yours but @ann's")
	ann.ok("", "change", id, "--forget-older").says("Its older versions are deleted. A backup from before still has them.")
	eve.ok("", "show", id, "--at=2020-01-01").says("This is what the document says today", "and more").silent("Older versions")
}

// "With `--doc`, `--file` takes `.md` and `.markdown` only", and what goes with a document goes with nothing else.
func TestDocument_onlyMarkdown(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	const no = "a document is a Markdown text: leave the file where it is and name its path"
	dir := t.TempDir()
	write := func(name, text string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	post := func(file string, more ...string) result {
		return ann.run("", append([]string{"post", "/workspace/x", "t", "--file", file, "--desc", "no change"}, more...)...)
	}
	for _, name := range []string{"a.go", "a.txt", "README"} {
		post(write(name, "text"), "--doc").ends(2).says(no)
		post(filepath.Join(dir, name)).ends(0) // a message can be any text
	}
	for _, name := range []string{"a.md", "a.MD", "a.markdown"} {
		post(write(name, "text"), "--doc").ends(0)
	}
	message := ann.post("/workspace/x", "t", "text")
	ann.run("", "change", message, "--doc", "--file", filepath.Join(dir, "a.go")).ends(2).says(no)
	post(write("b.md", "\x1b[31mred"), "--doc").ends(1).says("a character that no text has", "leave it where it is and name its path")
	ann.run("", "show", message, "--at=2026-12-28").ends(1).says("--at is for a document")
	ann.run("", "change", message, "--forget-older").ends(1).says("--forget-older is for a document")
	ann.run("", "show", "/workspace/x", "--at=2026-12-28").ends(2).says("`grelot show <number> --at=2026-12-28`")
	ann.run("", "show", message, "--at=yesterday").ends(2).says("--at takes a day or a time")
}
