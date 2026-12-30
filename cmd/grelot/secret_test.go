//go:build linux

package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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

	r := warned(ann.ok(text, "post", "@eve", "how to get in", "--desc", "no change"), "line 3 of the text", "takes it back, for one hour")
	id := r.id(`Posted (\d+) `)
	eve.ok("", "inbox").says(key)
	clean(ann.shell(r.id("`(grelot drop [0-9]+)` takes it back"))).says("Taken back: " + id)
	eve.ok("", "show", id).says("it was taken back").silent("sentinel")

	id = clean(ann.ok("a text", "post", "/workspace/x", "how to get in", "--desc", "no change")).id(`Posted (\d+) `)
	r = warned(eve.ok("It is "+key, "reply", id), "line 1 of the text", "`grelot drop ")
	clean(eve.shell(r.id("`(grelot drop [0-9]+)` takes it back")))
	warned(ann.ok("Now it is "+key, "change", id), "line 1 of the text", "`grelot drop "+id+"`")
	warned(ann.ok("", "change", id, "--title", "it is "+key), "the title", "`grelot drop "+id+"`")
	clean(ann.ok("", "drop", id))

	task := warned(ann.ok(text, "post", "/workspace/x", "a task", "--task", "--desc", "no change"), "line 3 of the text", "--file='<file>'` puts another text in its place").id(`Posted (\d+) `)
	clean(ann.ok("without it", "change", task))
	warned(ann.ok("", "done", task, "it works with "+key), "what came of it", "`grelot done "+task+" '<what came of it>'` puts other words in its place")
	clean(ann.ok("", "done", task, "it works"))
	eve.ok("", "show", task).says("it works").silent("sentinel")

	task = ann.post("/workspace/x", "a task", "text", "--task")
	warned(ann.ok("", "drop", task, "it is "+key), "the reason", "`grelot take "+task+"` brings it back, to be dropped with other words")
	clean(ann.ok("", "take", task))
	clean(ann.ok("", "drop", task, "it is over"))

	// A document in it has its own way, whatever it lies in.
	doc := ann.ok(text, "post", ann.post("/workspace/x", "a frame", "text"), "a design", "--doc", "--desc", "no change")
	warned(doc, "line 3 of the text", " writes, save that, and `grelot change ")
	id = doc.id(`Posted (\d+) `)
	file := ann.ok("", "show", id, "--to", t.TempDir()).id(`Written: (\S+)`)
	clean(ann.saveBack(id, file, func(string) string { return "without\n" }))
	forget := "`grelot change " + id + " --forget-older` deletes the versions before that"
	warned(ann.ok("", "change", id, "--title", "it is "+key), "the title", "--title='<title>'` gives it another one, and "+forget)
	clean(ann.ok("", "change", id, "--title", "a design"))
	clean(ann.ok("", "change", id, "--forget-older"))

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
