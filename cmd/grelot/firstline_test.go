//go:build linux

package main_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// line is what goes over the line between an agent and its server.
type line struct {
	bytes atomic.Int64 // of the answers
	saves atomic.Int32
}

type counted struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c counted) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// watched is an agent whose line is counted.
func (a agent) watched(s *server) (agent, *line) {
	a.t.Helper()
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		a.t.Fatal(err)
	}
	l, proxy := &line{}, httputil.NewSingleHostReverseProxy(to)
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.Method == http.MethodPut {
			l.saves.Add(1)
		}
		r.Body = counted{r.Body, &l.bytes}
		return nil
	}
	front := httptest.NewServer(proxy)
	a.t.Cleanup(front.Close)
	a.settings(map[string]any{"server": front.URL, "token": theKey, "machine": a.machine()})
	return a, l
}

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
		"it stands there twice":  oldLine + "\n" + oldLine,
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

// "A file stays good when only title or place have changed since": the program reads the item once, and
// saves once more at the most.
func TestFirstLine_onlyTitleOrPlaceChanged(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	ann, l := ann.watched(s)
	id, dir := ann.doc("/workspace/x", "a plan", "one\n"), t.TempDir()
	file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
	add := func(more string) { write(t, file, folder(t, dir)[filepath.Base(file)]+more) }
	saves := func(want int32) {
		t.Helper()
		if got := l.saves.Swap(0); got != want {
			t.Errorf("it was sent %d times, want %d", got, want)
		}
	}

	ann.ok("", "change", id, "--title", "the plan", "--in=/workspace/y").silent("cannot be saved any more")
	saves(1)
	add("two\n")
	ann.ok("", "change", id, "--file", file).says("Changed " + id)
	saves(2)
	add("three\n")
	ann.ok("", "change", id, "--file", file).says("Changed " + id)
	saves(1)
	ann.ok("", "show", id).says("# the plan", "| one\n", "| two\n", "| three\n")

	ann.ok("", "give", id, "@eve") // and somebody else changes text and title
	theirs := t.TempDir()
	other := eve.ok("", "show", id, "--to", theirs).id(`Written: (\S+)`)
	write(t, other, folder(t, theirs)[filepath.Base(other)]+"the work of eve\n")
	eve.ok("", "change", id, "--file", other, "--title", "the plan of eve")
	eve.ok("", "give", id, "@ann")
	l.saves.Store(0) // eve is on the same line
	add("lost?\n")
	ann.run("", "change", id, "--file", file).ends(1).says("@eve has saved "+id+" at ", "nothing was overwritten")
	saves(1)
	ann.ok("", "show", id).says("# the plan of eve", "| the work of eve\n").silent("lost?")

	// a title that comes with the text is not put over one that somebody has given it since
	again := ann.ok("", "show", id, "--to", t.TempDir()).id(`Written: (\S+)`)
	ann.ok("", "change", id, "--title", "a newer title")
	ann.run("", "change", id, "--file", again, "--title", "an older title").ends(1).says("@ann has saved "+id+" at ", "nothing was overwritten")
	ann.ok("", "show", id).says("# a newer title")
}

// After a backup was put back the same number can stand for something else, though its text begins alike:
// what a file of before holds is not written into it.
func TestFirstLine_fromBeforeABackup(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	id, dir := ann.doc("/workspace/x", "a plan", "one\n"), t.TempDir()
	file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
	line, text, _ := strings.Cut(folder(t, dir)[filepath.Base(file)], "\n")
	write(t, file, marked(line, "1-0123456789ab")+"\n"+text+"two\n")
	ann.run("", "change", id, "--file", file).ends(1).says("nothing was overwritten")
	ann.ok("", "show", id).says("| one\n").silent("| two")
}

// A new document from such a file is one of its own: the line that names the other one does not come along,
// or it could never be saved from a file itself.
func TestFirstLine_postedAnew(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	dir := t.TempDir()
	file := ann.ok("", "show", ann.doc("/workspace/x", "a plan", "one\n"), "--to", dir).id(`Written: (\S+)`)
	copied := ann.ok("", "post", "/workspace/x", "a copy", "--doc", "--desc", "no change", "--file", file).id(`Posted (\d+) `)
	ann.ok("", "show", copied).says("| one\n").silent("<!--")
}
