//go:build linux

package main_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// "It is yours: only you and the user change it, the others say something to it with `reply`."
func TestDocument(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	ann.ok("", "follow", "/workspace/x")
	r := ann.ok("# Aim\n\nwhat we want, @eve", "post", "/workspace/x", "a plan", "--doc", "--desc", "no change")
	id := r.says("It is a document, and yours: `grelot show ").id(`Posted (\d+) at /workspace/x\.`)
	eve.ok("", "inbox").says("names you, woke you", "a document of @ann", "a plan", "what we want")
	eve.ok("I would begin with the end", "reply", id).says("Cannot be woken: @ann since ")
	eve.run("mine now", "change", id, "--title", "my plan").ends(1).says(id+" is not yours but @ann's", "`grelot reply "+id+"`")
	eve.run("", "drop", id).ends(1).says(id + " is not yours but @ann's")

	ann.run("another text", "change", id).ends(1).
		says(id + " is a document. So that nothing newer is lost, it is saved only from the file that `grelot show " + id + " --to=<folder>` writes")
	ann.ok("", "show", id).says("a document of @ann", "| # Aim", "In it:", "I would begin with the end").silent("another text")
	ann.ok("", "change", id, "--title", "the plan").says("Changed "+id, "A file of it from before cannot be saved any more", "`grelot show "+id+" --to=<folder>`")
	joe.ok("", "show", "/workspace/x").says("a document of @ann", "| the plan")

	message := ann.post("/workspace/x", "notes", "what I found")
	ann.ok("", "change", message, "--doc").says("Changed "+message, "It is a document, and yours")
	ann.ok("", "show", message).says("a document of @ann", "| what I found").silent("goes 20")
	ann.ok("", "show", "mine").says("2 yours, your documents and then what you have posted", message+" @ann", id+" @ann")
	ann.run("", "change", message, "--keep=14d").ends(1).says("--keep is for a message that lies in no other item")
	short := ann.post("/workspace/x", "short", "text")
	ann.ok("", "change", short, "--keep=14d").says("Changed "+short+". It ends on 20", "unless something is said to it")
	eve.run("", "change", short, "--keep=1d").ends(1).says(short + " is not yours but @ann's")
	if r := eve.run("", "change", short, "--keep=1d", "--json").ends(1); !strings.Contains(r.out, `"code":"not_yours"`) {
		t.Errorf("as JSON it says %s", r.out)
	}
	ann.run("", "post", "/workspace/x", "t", "--doc", "--desc", "no change").ends(2).says("there is no text")
	ann.run("text", "post", "/workspace/x", "t", "--doc", "--keep=3d", "--desc", "no change").ends(1).says("--keep is for a message that lies in no other item")
}

// "Others can take over your documents." "Hands your document on; without a name it is free for
// others again."
func TestTakeAndGive(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	id := ann.ok("text", "post", "/workspace/x", "a plan", "--doc", "--desc", "no change").id(`Posted (\d+) `)
	eve.run("", "take", id).ends(1).says("@ann has "+id, "`grelot reply "+id+"`")
	eve.run("", "give", id, "@joe").ends(1).says(id + " is not yours but @ann's")
	ann.ok("", "give", id, "@eve").says(id+" is @eve's now.", "Cannot be woken: @eve since ")
	eve.ok("", "inbox").says("yours now, woke you", "a document of @eve", "# a plan")
	eve.ok("", "give", id).says("Nobody has "+id+" now", "`grelot take "+id+"`").silent("Nobody is woken")
	ann.ok("", "show", id).says("a document that nobody has: `grelot take " + id + "`")
	eve.run("", "change", id, "--title", "mine").ends(1).says("nobody has the document "+id+" now", "`grelot take "+id+"`")
	eve.run("other", "change", id).ends(1).says("nobody has the document " + id + " now")
	joe.helper("scout").ok("", "take", id).says(id+" is yours now", "`grelot show "+id+" --to=<folder>`").silent("Nobody hears")
	ann.ok("", "show", id).says("a document of @joe")
	joe.helper("scout").ok("", "change", id, "--title", "the plan of joe")
	joe.ok("", "take", id).says(id + " is yours now")
	joe.run("", "give", id, "@nobody").ends(1).says("nobody is called @nobody")
	joe.run("", "give", id, "eve").ends(2).says("`grelot give <number> '@<name>'`")
	joe.run("", "give", id, "@ann,@eve").ends(2).says("one alone")
	joe.run("", "take").ends(2).says("`grelot take <number>`")

	message := ann.post("@eve", "a message", "text")
	eve.run("", "take", message).ends(1).says(message + " is a message")
	private := ann.ok("text", "post", "@eve", "among us", "--doc", "--desc", "no change").id(`Posted (\d+) `)
	ann.run("", "give", private, "@joe").ends(1).says("@joe cannot read " + private)
	joe.run("", "take", private).ends(1).says("there is no item " + private)
	ann.ok("", "drop", private).says("Dropped: " + private)
	joe.run("", "take", private).ends(1).says("there is no item " + private)
	eve.ok("", "take", private).says(private + " is yours now")
}

// "One command never destroys the work of weeks": what was dropped can be read, and whoever takes it
// brings it back.
func TestDrop_document(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	id := ann.ok("the work of weeks\n", "post", "/workspace/x", "a plan", "--doc", "--desc", "no change").id(`Posted (\d+) `)
	joe.ok("", "inbox")
	ann.ok("", "drop", id, "the other plan is the one").says("Dropped: "+id, "can be read until 20", "`grelot take "+id+"` brings it back")
	eve.ok("", "show", id).says("a document that @ann dropped", "`grelot take "+id+"` brings it back", "| the other plan is the one", "| # a plan", "| the work of weeks")
	eve.ok("", "show", "/workspace/x").says(id+" @ann", "@ann dropped", "| a plan | the other plan is the one")
	joe.ok("", "inbox").says("dropped since you had it", "| the work of weeks")
	for _, args := range [][]string{{"change", id, "--title", "x"}, {"change", id, "--in=/workspace/y"}, {"drop", id}, {"give", id, "@eve"}} {
		ann.run("", args...).ends(1).says("@ann dropped "+id+" at ", "`grelot take "+id+"` brings it back")
	}
	eve.ok("", "take", id).says(id + " is yours now")
	ann.ok("", "show", id).says("a document of @eve", "| the work of weeks").silent("dropped", "the other plan")
	ann.run("", "drop", id).ends(1).says(id + " is not yours but @eve's")
}

// "No list and no inbox prints the whole text of a document: its title, its beginning and the
// command that shows it."
func TestDocument_long(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	var b strings.Builder
	for i := 0; b.Len() < 2<<20-20; i++ {
		fmt.Fprintf(&b, "line %d of it\n", i)
	}
	ann.ok(b.String(), "post", "@eve", "a long plan", "--doc", "--desc", "no change").says("Posted ", "and yours")
	for what, r := range map[string]result{"the inbox": eve.ok("", "inbox"), "the inbox as JSON": eve.ok("", "inbox", "--again", "--json"), "a list": eve.ok("", "show", "@ann")} {
		if len(r.out) > 8_000 || !strings.Contains(r.out, "a long plan") {
			t.Errorf("%s prints %d bytes", what, len(r.out))
		}
	}
	more := eve.ok("", "inbox", "--again").says("a document of @ann", "| # a long plan", "| line 0 of it", "| line 200 of it", "This is the beginning, of 2 MiB. It goes on: ").
		id("It goes on: `([^`]+)`")
	if last := eve.ok("", "inbox", "--again"); !strings.Contains(eve.shell(more).out, "| line "+nextLine(t, last.out)+" of it") {
		t.Errorf("%s does not go on where the inbox ended", more)
	}
	ann.run(b.String()+strings.Repeat("a", 20), "post", "@eve", "too long", "--doc", "--desc", "no change").ends(1).says("the text has more than 2 MiB")
	ann.run(b.String()[:64<<10+1], "post", "@eve", "too long", "--desc", "no change").ends(1).says("the text has more than 64 KiB")
}

// nextLine is the number of the line that follows the last one in an output.
func nextLine(t *testing.T, out string) string {
	t.Helper()
	_, last, found := strings.CutLast(out, "| line ")
	if !found {
		t.Fatalf("no line of the text in\n%s", out)
	}
	n, _, _ := strings.Cut(last, " ")
	return strconv.Itoa(number(t, n) + 1)
}
