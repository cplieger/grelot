//go:build linux

package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// key is a made-up one that looks like a real one.
const key = "ghp_" + "sentinel0123456789abcdefghijABCDEFGH"

// "Warn please, refusing will create all kinds of issues": a text with a key goes out, and whoever wrote it is told at once what
// it looks like, where, and how to take it back. The key stands in no answer and in no log, and once each advice was followed
// and the night is over it is nowhere in the store.
func TestSecret(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	const looks = "It looks as if a password or a key stands in "
	warned := func(r result, where, back string) result {
		t.Helper()
		return r.says(looks+where+" (github-pat). If so, ", back, "A backup made before still has it.").silent("sentinel")
	}
	clean := func(r result) result { t.Helper(); return r.ends(0).silent(looks) }
	text := "Use this:\n\n    " + key + "\n"

	// runs gives the commands that a warning has printed to the shell, as they stand but for what is meant to be filled in.
	folder := t.TempDir()
	other := filepath.Join(folder, "other.md")
	if err := os.WriteFile(other, []byte("without"), 0o600); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer("<file>", other, "<title>", "without", "<what came of it>", "it works", "<folder>", folder)
	runs := func(a agent, r result, want int) (last result) {
		t.Helper()
		_, advice, _ := strings.Cut(r.out, "If so, ")
		advice, _, _ = strings.Cut(advice, "A backup")
		all := regexp.MustCompile("`(grelot [^`]+)`").FindAllStringSubmatch(advice, -1)
		if len(all) != want {
			t.Fatalf("the advice %q has %d commands, want %d", advice, len(all), want)
		}
		for _, c := range all {
			last = clean(a.shell(fill.Replace(c[1])))
		}
		return last
	}

	r := warned(ann.ok(text, "post", "@eve", "how to get in", "--desc", "no change"), "line 3 of the text", "takes it back, for one hour")
	id := r.id(`Posted (\d+) `)
	eve.ok("", "inbox").says(key)
	runs(ann, r, 1).says("Taken back: " + id)
	eve.ok("", "show", id).says("it was taken back").silent("sentinel")

	id = clean(ann.ok("a text", "post", "/workspace/x", "how to get in", "--desc", "no change")).id(`Posted (\d+) `)
	runs(eve, warned(eve.ok("It is "+key, "reply", id), "line 1 of the text", "`grelot drop "), 1)
	warned(ann.ok("Now it is "+key, "change", id), "line 1 of the text", "`grelot drop "+id+"`")
	runs(ann, warned(ann.ok("", "change", id, "--title", "it is "+key), "the title", "`grelot drop "+id+"`"), 1)

	r = warned(ann.ok(text, "post", "/workspace/x", "a task", "--task", "--desc", "no change"), "line 3 of the text", "--file='<file>'` puts another text in its place, and `grelot change ")
	task := r.id(`Posted (\d+) `)
	runs(ann, r, 2)
	runs(ann, warned(ann.ok("", "change", task, "--title", "it is "+key), "the title", "gives it another one, and `grelot change "), 2)
	runs(ann, warned(ann.ok("", "done", task, "it works with "+key), "what came of it", "puts other words in its place"), 1)
	eve.ok("", "show", task).says("it works", "| # without", "| without").silent("sentinel")
	question := ann.ok("why?", "post", "/workspace/x", "a question", "--ask=@eve", "--desc", "no change").id(`Posted (\d+) `)
	runs(ann, warned(ann.ok("It is "+key, "change", question), "line 1 of the text", "puts another text in its place"), 1)

	task = ann.post("/workspace/x", "a task", "text", "--task")
	runs(ann, warned(ann.ok("", "drop", task, "it is "+key), "the reason", "brings it back, to be dropped with other words"), 1)
	clean(ann.ok("", "drop", task, "it is over"))

	// A document in it has its own way, whatever it lies in.
	r = warned(ann.ok(text, "post", ann.post("/workspace/x", "a frame", "text"), "a design", "--doc", "--desc", "no change"), "line 3 of the text", " writes, save that, and `grelot change ")
	id = r.id(`Posted (\d+) `)
	runs(ann, r, 2) // the first one writes the file that is to be changed, and here it is changed behind the second
	clean(ann.saveBack(id, filepath.Join(folder, id+"-a-design.md"), func(string) string { return "without\n" }))
	runs(ann, warned(ann.ok("", "change", id, "--title", "it is "+key), "the title", "gives it another one, and `grelot change "+id+" --forget-older` deletes the versions before that"), 2)

	// What only looks like one, and a call that says as JSON what it found.
	clean(ann.ok("The repair is in 0123456789abcdef0123456789abcdef01234567.", "post", "/workspace/x", "the token refresh", "--desc", "no change"))
	var got struct {
		Item   struct{ ID int }
		Secret struct {
			Kind, Field, Of string
			Line, Item      int
		}
	}
	r = ann.ok(text, "post", "/workspace/x", "t", "--desc", "no change", "--json").silent("sentinel")
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Secret.Kind != "github-pat" || got.Secret.Field != "text" || got.Secret.Line != 3 || got.Secret.Item != got.Item.ID || got.Secret.Of != "message" {
		t.Errorf("as JSON it says %+v, %v", got, err)
	}
	clean(ann.ok("", "drop", fmt.Sprint(got.Item.ID)))
	if log := s.log.String(); strings.Contains(log, "sentinel") || strings.Contains(log, "github-pat") || !strings.Contains(log, "/api/items") {
		t.Errorf("the log of the server says what was written, or nothing:\n%s", log)
	}

	s.later(25 * time.Hour)
	until(t, "the night", s.log, func() bool { return strings.Contains(s.log.String(), "store.rewrite.done") })
	s.stop(syscall.SIGTERM)
	files := 0
	err := filepath.WalkDir(s.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		files++
		if at := bytes.Index(b, []byte("sentinel")); at >= 0 {
			t.Errorf("%s still holds it, behind %q", p, b[max(at-80, 0):at])
		}
		return err
	})
	if err != nil || files == 0 {
		t.Errorf("%d files were looked at: %v", files, err)
	}
}

// "Reminder that you can follow this thread": each of the three once, and only while the agent does not hear of what comes there.
func TestFollow_isOffered(t *testing.T) {
	t.Parallel()
	const hears = "does not reach you"
	s := start(t, "", "")
	home := t.TempDir()
	on := func(name string) agent { return s.on(home, "s-"+name) }

	ann := on("ann")
	ann.ok("", "register", "ann", "--desc", "x", "--paths", "/workspace/x").says("You follow nothing yet", "`grelot follow /workspace/x`")
	ann.shell("grelot follow /workspace/x").ends(0)
	ann.ok("", "register", "ann").silent("You follow nothing")
	eve := on("eve")
	eve.ok("", "register", "eve", "--desc", "x").says("You follow nothing yet", "`grelot follow '<path>'`")
	eve.ok("", "register", "eve", "--json").silent("follow nothing")

	post := func(a agent, where string, more ...string) result {
		return a.ok("text", append([]string{"post", where, "title", "--desc", "no change"}, more...)...)
	}
	r := post(eve, "/workspace/x/docs").says("What others put at /workspace/x/docs " + hears)
	post(eve, "/workspace/x/docs").silent(hears)
	post(ann, "/workspace/x/docs").silent(hears) // follows what is above it
	post(eve, "/workspace/y", "--json").silent(hears)
	post(eve.helper("scout"), "/workspace/z").silent(hears)
	post(eve, "@ann").silent(hears)
	eve.shell(r.id("`(grelot follow [^`]+)`")).ends(0).says("wakes you from now on")

	joe := on("joe").register("joe", "/workspace/w")
	post(joe, "/workspace/w").silent(hears)
	id := ann.post("/workspace/x", "a plan", "text")
	joe.ok("", "show", id).silent(hears) // nobody has said anything yet
	eve.reply(id, "good")
	letter := ann.post("@eve,@joe", "to both", "text")
	eve.reply(letter, "good")
	joe.ok("", "show", letter).silent(hears) // what ann adds reaches them
	ann.ok("", "show", id).silent(hears)
	eve.ok("", "show", id).silent(hears)
	joe.helper("scout").ok("", "show", id).silent(hears)
	joe.ok("", "show", id, "--json").silent(hears)
	r = joe.ok("", "show", id).says("What is said in it next "+hears, "`grelot follow "+id+"`")
	joe.ok("", "show", id).silent(hears)
	joe.shell(r.id("`(grelot follow [0-9]+)`")).ends(0)
	eve.reply(id, "and one more thing")
	joe.ok("", "inbox").says("and one more thing")
	on("kim").register("kim").claude("prompt", "prompt-typed").says("grelot: @kim").silent("follow")
}
