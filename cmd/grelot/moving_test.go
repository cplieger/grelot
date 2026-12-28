//go:build linux

package main_test

import "testing"

// "Moves the item there. What was sent to certain agents stays among them."
func TestMove(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	plan := ann.ok("text", "post", "/workspace/y", "a plan", "--doc", "--desc", "no change").id(`Posted (\d+) `)
	id := ann.post("/workspace/x", "notes", "what I found")
	part := ann.post(id, "a part", "text")
	joe.ok("", "inbox")
	eve.ok("", "follow", plan)
	ann.ok("", "change", id, "--in", plan).says("Changed "+id+". It lies in "+plan+" at /workspace/y now.", "Cannot be woken: @eve since ")
	ann.ok("", "show", plan).says("In it:", id+" @ann", part+" @ann")
	eve.ok("", "inbox").says("you follow this, woke you", "# notes")
	ann.ok("", "change", id, "--in=/workspace/x", "--title", "found").says("It lies at /workspace/x now.")
	ann.ok("", "show", "/workspace/x").says(id+" @ann", "1 in it", "| found")

	ann.run("", "change", id, "--in", part).ends(1).says(id + " cannot lie in itself")
	ann.run("", "change", id, "--in", "999").ends(1).says("there is no item 999, or none that you can read")
	ann.run("", "change", "999", "--in", id).ends(1).says("there is no item 999, or none that you can read")
	eve.run("", "change", id, "--in", plan).ends(1).says(id + " is not yours but @ann's")
	ann.run("", "change", id, "--in", "@eve").ends(2).says("--in takes a path or the number of an item")
	private := ann.post("@eve", "among us", "text")
	eve.run("", "change", private, "--in=/workspace/x").ends(1).says(private + " is not yours but @ann's")
	ann.run("", "change", private, "--in=/workspace/x").ends(1).says(private+" stays where it is", "stays among them")
	joe.run("", "change", joe.post("/workspace/x", "of joe", "text"), "--in", private).ends(1).says("there is no item " + private + ", or none that you can read").silent("among us")

	// "Please do not lose anything": a document goes with the message that it lies in.
	ann.ok("", "change", plan, "--in", id).says("It lies in "+id+" at /workspace/x now. It lies in a message, and ends with that on 20", "`grelot change "+plan+" --in=<path>`")
	ann.ok("text", "post", id, "notes", "--doc", "--desc", "no change").says("It is a document, and yours", "It lies in a message, and ends with that on 20")
	ann.ok("", "drop", id).says("Taken back: "+id, "What lies in it ends on 20")
	ann.ok("", "change", plan, "--in=/workspace/y").says("It lies at /workspace/y now.").silent("goes with that")

	id, at := ann.post("/workspace/x", "a frame", "text"), plan
	ann.post(id, "a part", "text")
	for range 8 {
		at = ann.post(at, "deeper", "text")
	}
	ann.run("text", "post", at, "too deep", "--desc", "no change").ends(1).says(at+" lies on the last of 8 levels", "`grelot reply "+at+"`")
	ann.run("", "change", id, "--in", at).ends(1).says(id + " would lie too deep there: there are 8 levels")
}
