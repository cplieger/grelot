//go:build linux

package main_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// key is a made-up one that looks like a real one.
const key = "ghp_" + "sentinel0123456789abcdefghijABCDEFGH"

// "Warn please, refusing will create all kinds of issues": a text with a key goes out, and whoever wrote it is told at once what
// it looks like, where, and how to take it back. The key stands in no answer and in no log.
func TestSecret(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	const looks = "It looks as if a password or a key stands in "
	var said []result
	warned := func(r result, where, back string) result {
		t.Helper()
		said = append(said, r)
		return r.says(looks+where+" (github-pat)", back).silent("sentinel")
	}
	clean := func(r result) result { t.Helper(); return r.silent(looks) }
	text := "Use this:\n\n    " + key + "\n"

	r := warned(ann.ok(text, "post", "@eve", "how to get in", "--desc", "no change"), "line 3 of the text", "takes it back, for one hour")
	id := r.id(`Posted (\d+) `)
	eve.ok("", "inbox").says(key)
	clean(ann.shell(r.id("`(grelot drop [0-9]+)` takes it back")).ends(0)).says("Taken back: " + id)
	eve.ok("", "show", id).says("it was taken back").silent("sentinel")

	id = clean(ann.ok("a text", "post", "/workspace/x", "how to get in", "--desc", "no change")).id(`Posted (\d+) `)
	warned(eve.ok("It is "+key, "reply", id), "line 1 of the text", "`grelot drop ")
	warned(ann.ok("Now it is "+key, "change", id), "line 1 of the text", "`grelot drop "+id+"`")
	warned(ann.ok("", "change", id, "--title", "it is "+key), "the title", "`grelot drop "+id+"`")

	task := warned(ann.ok(text, "post", "/workspace/x", "a task", "--task", "--desc", "no change"), "line 3 of the text", "--file='<file>'` puts another text in its place").id(`Posted (\d+) `)
	clean(ann.ok("without it", "change", task))
	warned(ann.ok("", "done", task, "it works with "+key), "what came of it", "`grelot done "+task+" '<what came of it>'` puts other words in its place")
	clean(ann.ok("", "done", task, "it works"))
	eve.ok("", "show", task).silent("sentinel")

	task = ann.post("/workspace/x", "a task", "text", "--task")
	warned(ann.ok("", "drop", task, "it is "+key), "the reason", "`grelot take "+task+"` brings it back")

	doc := ann.post("/workspace/x", "a design", "text", "--doc")
	folder := t.TempDir()
	file := ann.ok("", "show", doc, "--to", folder).id(`Written: (\S+)`)
	was, err := os.ReadFile(file)
	if err == nil {
		err = os.WriteFile(file, append(was, []byte("\n\n"+key)...), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	warned(ann.ok("", "change", doc, "--file", file), "line 3 of the text", "take it out of the file that `grelot show "+doc+" --to='<folder>'` writes")

	// what only looks like one, and a call that says what it found as JSON
	clean(ann.ok("The repair is in 0123456789abcdef0123456789abcdef01234567.", "post", "/workspace/x", "the token refresh", "--desc", "no change"))
	var got struct {
		Item   struct{ ID int }
		Secret struct {
			Kind, Field string
			Line, Item  int
		}
	}
	r = ann.ok(text, "post", "/workspace/x", "t", "--desc", "no change", "--json").silent("sentinel")
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Secret.Kind != "github-pat" || got.Secret.Field != "text" || got.Secret.Line != 3 || got.Secret.Item != got.Item.ID {
		t.Errorf("as JSON it says %+v, %v", got, err)
	}
	if log := s.log.String(); strings.Contains(log, "sentinel") || strings.Contains(log, "github-pat") || !strings.Contains(log, "/api/items") {
		t.Errorf("the log of the server says what was written, or nothing:\n%s", log)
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
