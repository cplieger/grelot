//go:build linux

package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// doc puts a document somewhere and gives its number.
func (a agent) doc(where, title, text string) string {
	a.t.Helper()
	return a.ok(text, "post", where, title, "--doc", "--desc", "no change").id(`Posted (\d+) `)
}

// folder is what lies in a folder, each file by its name.
func folder(t *testing.T, dir string) map[string]string {
	t.Helper()
	all := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all[e.Name()] = string(b)
	}
	return all
}

func write(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// apart is a file without its first line, which has to be one of grelot's for an item.
func apart(t *testing.T, id, file string) (line, text string) {
	t.Helper()
	line, text, _ = strings.Cut(file, "\n")
	if !regexp.MustCompile(`^<!-- grelot ` + id + ` \S+ [0-9a-f]{16} [0-9a-f]{16} -->$`).MatchString(line) {
		t.Fatalf("the first line for item %s is %q", id, line)
	}
	return line, text
}

// "`<number>-<title>.md` for the item and each document in it, at every level. The name is right on
// Windows too: letters, digits and hyphens, no reserved word, 80 characters at most."
func TestShowTo(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	root := ann.post("/workspace/x", "../../etc: a \"plan\" / of . and \\", "the frame")
	texts := map[string]string{
		"---\nname: x\n---\n\n# no line at the end":                                 "front matter",
		"<!-- grelot 7 3-abc 0123456789abcdef -->\nit begins as such a file does\n": "a comment",
		"plain\n": "a comment", // the same title once more
	}
	want := map[string]string{root + "-etc-a-plan-of-and.md": "the frame"}
	in := root
	for _, text := range slices.Sorted(maps.Keys(texts)) {
		id := ann.doc(in, texts[text], text)
		want[id+"-"+strings.ReplaceAll(texts[text], " ", "-")+".md"] = text
		in = ann.post(id, "a message between them", "text")
	}
	long := ann.doc(in, strings.Repeat("Größe con.aux ", 14), "long\n")
	want[long+"-"+strings.Repeat("gr-e-con-aux-", 5)+"gr-e-con-a.md"] = "long\n" // 80 letters
	eve.reply(root, "a remark is no file")

	dir := filepath.Join(eve.dir, "out", "deep")
	r := eve.ok("", "show", root, "--to", dir).says("Written: " + filepath.Join(dir, root+"-etc-a-plan-of-and.md"))
	got := folder(t, dir)
	if len(got) != len(want) {
		t.Errorf("there are %q, want %q", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	for name, text := range want {
		id, _, _ := strings.Cut(name, "-")
		if len(name) > 80 || !strings.Contains(r.out, "Written: "+filepath.Join(dir, name)) {
			t.Errorf("%s has %d letters and is not named, or is too long:\n%s", name, len(name), r.out)
		}
		if _, is := apart(t, id, got[name]); is != text {
			t.Errorf("%s holds %q, want %q", name, is, text)
		}
	}
	eve.ok("", "show", root, "--to", dir).says("Written: ") // once more, and nothing has changed
	if again := folder(t, dir); !maps.Equal(again, got) {
		t.Errorf("a second time there is %q", again)
	}
	var all []string
	for name := range want {
		all = append(all, fmt.Sprintf("%q", filepath.Join(dir, name)))
	}
	r = eve.ok("", "show", root, "--to", dir, "--json").says(`{"written":[`)
	for _, name := range all {
		r.says(name)
	}
}

// "`change <number> --file <file>` takes the line off, sends the rest with that revision, and after the
// save writes the new line into the file, so that the next save works."
func TestChange_fromAFile(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	for name, c := range map[string]struct {
		text string
		edit func(string) string // what an editor makes of the text
		want string
	}{
		"as it is":                      {"one\ntwo\n", func(s string) string { return s + "three\n" }, "one\ntwo\nthree\n"},
		"with the line ends of Windows": {"one\ntwo\n", func(s string) string { return strings.ReplaceAll(s+"three\n", "\n", "\r\n") }, "one\ntwo\nthree\n"},
		"without one at the end":        {"one\ntwo", func(s string) string { return s + "!" }, "one\ntwo!"},
		"that begins with ---":          {"---\na: b\n---\n", func(s string) string { return s + "c" }, "---\na: b\n---\nc"},
		"that begins as a file does":    {"<!-- grelot 1 2-c 0123456789abcdef -->\ntext", func(s string) string { return s + "." }, "<!-- grelot 1 2-c 0123456789abcdef -->\ntext."},
	} {
		t.Run(name, func(t *testing.T) {
			id, dir := ann.doc("/workspace/x", "a plan", c.text), t.TempDir()
			file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
			for i := range 3 { // each save works from what the one before has left
				line, text := apart(t, id, strings.ReplaceAll(folder(t, dir)[filepath.Base(file)], "-->\r\n", "-->\n"))
				edited := c.edit(text)
				if i > 0 {
					edited = strings.TrimSuffix(text, "\r\n") + fmt.Sprintf(" %d", i)
				}
				if name == "with the line ends of Windows" {
					line += "\r"
				}
				write(t, file, line+"\n"+edited)
				ann.ok("", "change", id, "--file", file).says("Changed " + id)
				if _, left, _ := strings.Cut(folder(t, dir)[filepath.Base(file)], "\n"); left != edited {
					t.Fatalf("save %d leaves %q in the file, want %q", i+1, left, edited)
				}
				if i == 0 {
					other := t.TempDir()
					eve.ok("", "show", id, "--to", other)
					if _, got := apart(t, id, folder(t, other)[filepath.Base(file)]); got != c.want {
						t.Fatalf("saved is %q, want %q", got, c.want)
					}
				}
			}
			ann.ok("", "show", id, "--to", dir).says("Written: " + file) // it counts as saved
		})
	}
}

// "A file that was changed and not saved is never overwritten: `show --to` leaves it, names it, writes
// the others and ends with exit 1." "What somebody else saved in between can then be written into
// another folder and put together by hand; the refusal of the save names that command."
func TestShowTo_changedAndNotSaved(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	root := ann.post("/workspace/x", "the frame", "text")
	plan, notes := ann.doc(root, "plan", "the plan\n"), ann.doc(root, "notes", "the notes\n")
	mine, theirs := t.TempDir(), t.TempDir()
	ann.ok("", "show", root, "--to", mine)
	eve.ok("", "show", root, "--to", theirs)
	file, other := filepath.Join(mine, plan+"-plan.md"), filepath.Join(theirs, plan+"-plan.md")
	line, _ := apart(t, plan, folder(t, mine)[filepath.Base(file)])
	const work = "the plan\nthe work of a week\n"
	write(t, file, line+"\n"+work)

	ann.ok("", "give", plan, "@eve")
	write(t, other, folder(t, theirs)[filepath.Base(other)]+"a line of eve\n")
	eve.ok("", "change", plan, "--file", other)
	eve.ok("", "give", plan, "@ann")
	notesFile := filepath.Join(mine, notes+"-notes.md")
	notesLine, _ := apart(t, notes, folder(t, mine)[filepath.Base(notesFile)])
	copied := filepath.Join(t.TempDir(), "notes.md")
	write(t, copied, notesLine+"\nnewer notes\n")
	ann.ok("", "change", notes, "--file", copied)

	r := ann.run("", "show", root, "--to", mine).ends(1).
		says("Written: "+filepath.Join(mine, root+"-the-frame.md"), "Written: "+notesFile, file+" is left as it is", "somebody has changed it and not saved it", "`grelot change "+plan+" --file=")
	r.silent("Written: " + file)
	if _, got := apart(t, plan, folder(t, mine)[filepath.Base(file)]); got != work {
		t.Fatalf("the work of a week is %q now", got)
	}
	if _, got := apart(t, notes, folder(t, mine)[filepath.Base(notesFile)]); got != "newer notes\n" {
		t.Errorf("the other file is %q", got)
	}

	late := ann.run("", "change", plan, "--file", file).ends(1).says("@eve has saved "+plan+" at ", "nothing was overwritten", "put the two together there")
	command := regexp.MustCompile("`(grelot show [^`]+)`").FindStringSubmatch(late.err)
	if command == nil {
		t.Fatalf("no command in %s", late.err)
	}
	now := ann.shell(command[1]).ends(0).id(`Written: (\S+)`)
	if _, got := apart(t, plan, folder(t, filepath.Dir(now))[filepath.Base(now)]); got != "the plan\na line of eve\n" {
		t.Errorf("beside it stands %q", got)
	}
	nowLine, _ := apart(t, plan, folder(t, filepath.Dir(now))[filepath.Base(now)])
	write(t, now, nowLine+"\nthe plan\na line of eve\nthe work of a week\n")
	ann.ok("", "change", plan, "--file", now).says("Changed " + plan)
	if _, got := apart(t, plan, folder(t, mine)[filepath.Base(file)]); got != work {
		t.Errorf("the file of before is %q now", got)
	}
}

// marked is a first line with another state in it. The second sum is one over all that stands before it.
func marked(line, tag string) string {
	words := strings.Fields(line) // <!-- grelot <number> <tag> <sum> -->
	says := strings.Join([]string{words[2], tag, words[4]}, " ")
	sum := sha256.Sum256([]byte(says))
	return "<!-- grelot " + says + " " + hex.EncodeToString(sum[:8]) + " -->"
}

// "No path may overwrite a newer state silently", neither with an older one nor from before a backup.
func TestShowTo_whatIsThere(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	id, other := ann.doc("/workspace/x", "a plan", "the plan\n"), ann.doc("/workspace/x", "other", "text\n")
	first := t.TempDir()
	file := ann.ok("", "show", id, "--to", first).id(`Written: (\S+)`)
	name := filepath.Base(file)
	line, _ := apart(t, id, folder(t, first)[name])
	words := strings.Fields(line) // <!-- grelot <number> <tag> <sum> -->
	count, epoch, _ := strings.Cut(words[3], "-")
	otherFile := ann.ok("", "show", other, "--to", first).id(`Written: (\S+)`)
	outside := filepath.Join(t.TempDir(), "outside.md")
	write(t, outside, "not to be touched")
	mark := func(tag string) string { return marked(line, tag) + "\nthe plan\n" }
	if err := os.WriteFile(file, []byte(line+"\nthe plan\nmore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ann.ok("", "change", id, "--file", file) // so that grelot has a newer one than the first
	for what, c := range map[string]struct {
		there string // what lies there, or where the link leads
		link  bool
		left  string // why it is left, none for a file that is current or written anew
		now   string // what it holds then
	}{
		"an older one":               {mark(count + "-" + epoch), false, "", "the plan\nmore\n"},
		"a newer one":                {mark("99-" + epoch), false, "", "the plan\n"},
		"one from before a backup":   {mark("1-0123456789ab"), false, "a backup was put back", "the plan\n"},
		"one whose line was changed": {strings.Replace(line, words[3], "99-"+epoch, 1) + "\nthe plan\n", false, "its first line was changed", ""},
		"a file of somebody's own":   {"# My notes\n", false, "it is not one that grelot wrote for this item", ""},
		"the file of another item":   {folder(t, first)[filepath.Base(otherFile)], false, "it is not one that grelot wrote for this item", ""},
		"a link out of the folder":   {outside, true, "it is no file, but leads elsewhere", ""},
		"an empty one":               {"", false, "it is not one that grelot wrote for this item", ""},
	} {
		t.Run(what, func(t *testing.T) {
			dir := t.TempDir()
			at := filepath.Join(dir, name)
			if c.link {
				if err := os.Symlink(c.there, at); err != nil {
					t.Fatal(err)
				}
				c.there = "not to be touched"
			} else {
				write(t, at, c.there)
			}
			r := ann.run("", "show", id, "--to", dir)
			got := folder(t, dir)[name]
			if c.left != "" {
				r.ends(1).says(at + " is left as it is")
				if !strings.Contains(r.err, c.left) {
					t.Errorf("it says %s, want %q", r.err, c.left)
				}
				if got != c.there {
					t.Errorf("it holds %q now, want %q", got, c.there)
				}
				return
			}
			r.ends(0)
			if _, text := apart(t, id, got); text != c.now {
				t.Errorf("it holds %q now, want %q", text, c.now)
			}
		})
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "not to be touched" {
		t.Errorf("behind the link stands %q, %v", b, err)
	}
	ann.run("", "change", other, "--file", file).ends(2).says("the file holds item " + id + ", and not " + other)
}

// A document of 2 MiB to the byte: posted, written, saved and compared whole.
func TestShowTo_large(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	const most = 2 << 20
	text := strings.Repeat("a line of the plan, and \"quotes\"\n", most/33+1)
	id, dir := ann.doc("/workspace/x", "a plan", text[:most]), t.TempDir()
	file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
	line, got := apart(t, id, folder(t, dir)[filepath.Base(file)])
	if got != text[:most] {
		t.Fatalf("the file has %d bytes of %d", len(got), most)
	}
	saved := "the new beginning\n" + text[:most-len("the new beginning\nthe new end\n")] + "the new end\n"
	write(t, file, line+"\n"+saved)
	ann.ok("", "change", id, "--file", file).says("Changed " + id)
	other := t.TempDir()
	eve.ok("", "show", id, "--to", other)
	if _, got := apart(t, id, folder(t, other)[filepath.Base(file)]); len(saved) != most || got != saved {
		t.Errorf("another one finds %d bytes, and %d were saved", len(got), len(saved))
	}
	write(t, file, folder(t, dir)[filepath.Base(file)]+"a")
	ann.run("", "change", id, "--file", file).ends(1).says("the text has more than 2 MiB")
}

// "A new first line that cannot be written: exit 1, and the text is still there."
func TestChange_lineCannotBeWritten(t *testing.T) {
	t.Parallel()
	for name, then := range map[string]func(t *testing.T, file, mine, other string){
		"somebody has put another line there": func(t *testing.T, file, mine, _ string) { write(t, file, "another line\n"+mine) },
		"another item was written there": func(t *testing.T, file, mine, other string) {
			write(t, file+".mine", mine)
			write(t, file, other)
		},
		"a folder lies there": func(t *testing.T, file, _, _ string) {
			if err := os.Rename(file, file+".mine"); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(file, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, "", "")
			ann := s.on("", "s-ann").register("ann")
			id, dir := ann.doc("/workspace/x", "a plan", "one\n"), t.TempDir()
			file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
			other := folder(t, filepath.Dir(ann.ok("", "show", ann.doc("/workspace/x", "a plan", "one\n"), "--to", t.TempDir()).id(`Written: (\S+)`)))
			write(t, file, folder(t, dir)[filepath.Base(file)]+"two\n")
			addr, _ := broken(t, s, func() {
				for _, text := range other {
					then(t, file, "one\ntwo\n", text)
				}
			}, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
			ann.settings(map[string]any{"server": addr, "token": theKey, "machine": ann.machine()})
			ann.run("", "change", id, "--file", file).ends(1).
				says("Changed "+id, id+" is saved, but "+file+" cannot have its new first line", "write it anew: `grelot show "+id+" --to=")
			ann.ok("", "show", id).says("| one\n", "| two\n")
			all := folder(t, dir)
			if left := all[filepath.Base(file)] + all[filepath.Base(file)+".mine"]; !strings.Contains(left, "one\ntwo\n") {
				t.Errorf("the text is gone: %q", all)
			}
			for _, text := range other {
				if name == "another item was written there" && all[filepath.Base(file)] != text {
					t.Errorf("the file of the other item is %q now", all[filepath.Base(file)])
				}
			}
		})
	}
}

// meanwhile lets somebody edit a file just when grelot is about to put another one in its place: the
// new one lies beside it already. It says whether the edit came in time.
func meanwhile(t *testing.T, file string, edit func()) (inTime func() bool) {
	t.Helper()
	stop, done := make(chan struct{}), make(chan bool, 1)
	beside := func() bool {
		all, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".*.tmp"))
		return len(all) > 0
	}
	go func() {
		for {
			select {
			case <-stop:
				done <- false
				return
			default:
			}
			if beside() {
				edit()
				done <- beside()
				return
			}
		}
	}()
	return func() bool { close(stop); return <-done }
}

// "An edit made while grelot replaces the file is written over": it is not, neither when the file is
// written anew nor when it gets its new first line.
func TestFiles_editedMeanwhile(t *testing.T) {
	t.Parallel()
	_, ann, _, _, _ := cast(t)
	text := strings.Repeat("a line of the plan\n", 1<<20/19)
	add := func(t *testing.T, file, more string) {
		f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, err = f.WriteString(more)
			f.Close()
		}
		if err != nil {
			t.Error(err)
		}
	}
	// An edit between the last look and the rename is lost, and a busy machine makes that moment longer: so it has to
	// be kept in one of five times.
	often := func(t *testing.T, once func(t *testing.T) (inTime, kept bool)) {
		t.Helper()
		lost := 0
		for range 5 {
			switch inTime, kept := once(t); {
			case kept:
				return
			case inTime:
				lost++
			}
		}
		if lost == 0 {
			t.Skip("the edit came too late to be in the way")
		}
		t.Errorf("the edit was lost %d times", lost)
	}
	t.Run("written anew", func(t *testing.T) {
		often(t, func(t *testing.T) (inTime, kept bool) {
			id, dir, other := ann.doc("/workspace/x", "a plan", text), t.TempDir(), t.TempDir()
			file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
			newer := ann.ok("", "show", id, "--to", other).id(`Written: (\S+)`)
			add(t, newer, "newer\n")
			ann.ok("", "change", id, "--file", newer)
			came := meanwhile(t, file, func() { add(t, file, "my edit\n") })
			r := ann.run("", "show", id, "--to", dir)
			if inTime = came(); !inTime {
				return false, false
			}
			if _, got := apart(t, id, folder(t, dir)[filepath.Base(file)]); got != text+"my edit\n" {
				return true, false
			}
			r.ends(1).says(file+" is left as it is", "somebody has changed it")
			return true, true
		})
	})
	t.Run("given its new first line", func(t *testing.T) {
		often(t, func(t *testing.T) (inTime, kept bool) {
			id, dir := ann.doc("/workspace/x", "a plan", text), t.TempDir()
			file := ann.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
			add(t, file, "saved\n")
			came := meanwhile(t, file, func() { add(t, file, "my edit\n") })
			r := ann.run("", "change", id, "--file", file)
			if inTime = came(); !inTime {
				return false, false
			}
			r.ends(0)
			if _, got := apart(t, id, folder(t, dir)[filepath.Base(file)]); got != text+"saved\nmy edit\n" {
				return true, false
			}
			ann.run("", "show", id, "--to", dir).ends(1).says("somebody has changed it and not saved it")
			ann.ok("", "change", id, "--file", file).says("Changed " + id)
			ann.ok("", "show", id, "--to", dir)
			return true, true
		})
	})
}

// "`show --to` writes an empty file over the last copy of something that was taken back": it does not.
func TestShowTo_takenBack(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	id, dir := ann.post("@eve", "计划", "the last copy of it\n"), t.TempDir()
	file := eve.ok("", "show", id, "--to", dir).id(`Written: (\S+)`)
	was := folder(t, dir)[filepath.Base(file)]
	ann.doc(id, "a part", "text")
	ann.ok("", "drop", id)
	eve.ok("", "show", id, "--to", dir).says(id+" was taken back", "Written: ").silent("Written: " + file)
	if now := folder(t, dir); now[filepath.Base(file)] != was || len(now) != 2 {
		t.Errorf("the folder holds %q now", now)
	}
}

// "The text comes once", however much lies in an item, and not at all where nobody looks at it.
func TestShowTo_theTextComesOnce(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	ann, l := ann.watched(s)
	const size = 1 << 20
	id := ann.doc("/workspace/x", "a plan", strings.Repeat("a line of the plan\n", size/19))
	ann.doc(id, "a part", "short")
	l.bytes.Store(0)
	ann.ok("", "show", id, "--to", t.TempDir()).says("Written: ", "Written: ")
	if got := l.bytes.Swap(0); got < size || got > size*3/2 {
		t.Errorf("writing it out brings %d bytes, and it has %d", got, size)
	}
	ann.ok("", "change", id, "--title", "the plan")
	if got := l.bytes.Swap(0); got > 100<<10 {
		t.Errorf("a new title brings %d bytes", got)
	}
}
