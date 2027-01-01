//go:build linux

package main_test

import (
	"strings"
	"testing"
	"time"
)

// "You are woken when all have answered; `show` says who has not." "Others answer with `grelot reply <number> --choice=yes`,
// or `--choice="1 yes, 2 no, 4 yes"`."
func TestVote(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, far := cast(t)
	eve.ok("", "follow", "/workspace/x")
	q := ann.ok("which of these?", "post", "/workspace/x", "four names", "--ask=all", "--choices=north,south", "--rows=4", "--closes=4h", "--desc=no change").
		says("Posted ", "It is a question, open until 20", "`grelot show ", "Cannot be woken: @eve since ", "@joe since ").id(`Posted (\d+) `)
	eve.ok("", "inbox").says("you are asked, woke you", "a vote to @eve, @joe, 0 of 2 have answered, open until 20", "Row 1 | north: 0 | south: 0", "Row 4 |", "Not yet answered by @eve, @joe.",
		"It waits for your answer: `grelot reply "+q+" --choice='1 north, 2 south'`, or one choice for all rows", "| # four names")
	if first := eve.ok("", "who").first(); !strings.Contains(first, "1 question waits for your answer: `grelot show mine`") {
		t.Errorf("the first line is %q", first)
	}
	eve.ok("", "show", "mine").says("what waits for your answer, your work", q+" @ann")
	eve.shell("grelot reply "+q+" --choice='1 north, 2 south'").ends(0).says(" is your answer to "+q+".", "Nobody is woken", "1 find it in their inbox")
	eve.ok("since it is colder", "reply", q, "--choice=2 north, 4 north")
	if first := eve.ok("", "who").first(); strings.Contains(first, "question") {
		t.Errorf("after the answer the first line is %q", first)
	}
	ann.ok("", "show", q).says("1 of 2 have answered", "Row 1 | north: 1 (@eve) | south: 0", "Row 2 | north: 1 (@eve)", "Row 3 | north: 0 | south: 0", "Row 4 | north: 1 (@eve)", "Answered by @eve (20", "Not yet answered by @joe.", "| 1 north, 2 south", "2 north, 4 north")
	joe.run("", "reply", q, "--choice=west").ends(1).says("there is no such choice in " + q + `. There are: "north", "south". It has 4 rows`)
	joe.run("", "reply", q, "--choice=5 north").ends(1).says("It has 4 rows: give one choice for all of them, or each row once as in '1 north, 2 south'")
	far.run("", "reply", q, "--choice=north").ends(1).says("you are not asked in "+q, "`grelot reply "+q+"`")
	joe.ok("", "reply", q, "--choice=south").says("Cannot be woken: @ann since ")
	ann.ok("", "inbox").says("all have answered: say what came of it with `grelot done "+q+" '<what came of it>'`, woke you", "2 of 2 have answered", "Row 1 | north: 1 (@eve) | south: 1 (@joe)").silent("It waits for your answer")
	eve.run("", "done", q, "x").ends(1).says(q + " is not yours but @ann's")
	ann.ok("", "done", q, "north").says("Closed: "+q+".", "2 find it in their inbox")
	joe.ok("", "inbox").says("it is closed", "closed by @ann, 20", "| north")
	eve.run("", "reply", q, "--choice=south").ends(1).says("the question " + q + " is closed")
	ann.run("", "drop", q).ends(1).says("the question " + q + " is closed")
	ann.ok("", "show", "/workspace/x").says("a vote to @eve, @joe, 2 of 2 have answered, closed by @ann, 20", "| four names | north")
}

// "For one year, one line for each finished or dropped piece of work (title, what came of it or why not, who, when), and every
// question to `@user` with what they wrote. `show <path> --find <word>` finds them."
func TestLeft(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	w := ann.task("/workspace/x", "Move to SQLite")
	tables, queries := ann.task(w, "Write the tables"), ann.task(w, "Carry over the queries")
	q := ann.ok("may the old file go?", "post", w, "the old file", "--ask=@user", "--desc=no change").id(`Posted (\d+) `)
	private := ann.task("@eve", "the hole in the tables")
	eve.ok("", "inbox")
	eve.ok("", "done", tables, "nine tables")
	ann.ok("", "drop", queries, "nobody reads the old ones")
	ann.ok("", "done", q, "the user says it stays")
	ann.ok("", "done", private, "closed")
	s.later(13 * 24 * time.Hour)
	ann.ok("", "show", "/workspace/x").says("1 at /workspace/x", w+" @ann").silent("Not in this list")
	s.later(2 * 24 * time.Hour)
	until(t, "the end of the work", s.log, func() bool { return strings.Contains(s.log.String(), "items.sweep.done") })

	ann.ok("", "show", "/workspace/x").says("Nothing is at /workspace/x.", "Not in this list is what is left of what has ended, finished work and questions to @user, 4 lines: add --find='<word>'.")
	eve.ok("", "show", "/workspace", "--find=tables").says("1 at /workspace, with \"tables\"", tables+" @ann", "in "+w+" at /workspace/x", "done by @eve, 20", "all that is left of it", "| Write the tables | nine tables | Move to SQLite")
	eve.ok("", "show", "@ann", "--find=hole").says(private+" @ann", "| closed")
	ann.ok("", "show", queries).says("all that is left of it, goes 20", "dropped by @ann", "| nobody reads the old ones").silent("Done when")
	ann.ok("", "show", q).says("a question to @user, closed by @ann", "| # the old file", "| may the old file go?")
	ann.run("", "take", queries).ends(1).says("it is over: only this is left of it")
	ann.run("text", "reply", queries).ends(1).says("it is over: only this is left of it")
	ann.ok("", "show", w).says("done, with the last work in it", "In it:", tables+" @ann", queries+" @ann", q+" @ann")
}

// "You want answers: from `'@user'`, from `'@a,@b'`, or from `all` who follow the place or work there."
func TestAsk(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	w := ann.task("/workspace/x", "clean up")
	q := ann.ok("may the old folders go? I would keep them", "post", w, "the old folders", "--ask=@user", "--desc=no change").says("It is a question, and stays until it is answered.", "Woken: @user").id(`Posted (\d+) `)
	task := ann.ok("text", "post", w, "delete them", "--task", "--needs="+q, "--desc=no change").says("It is work, waits for the answer to " + q).id(`Posted (\d+) `)
	ann.ok("", "show", task).says("waits for the answer to "+q, "It needs:", "the answer to "+q+": not yet", "| the old folders")
	eve.ok("I would not", "reply", q)
	ann.ok("", "show", q).says("a question to @user, open", "Not yet answered by @user.", "Needed by "+task+".")
	ann.ok("", "done", q, "the user says yes").says("Closed: " + q)
	ann.ok("", "show", task).says("free: `grelot take "+task+"`", "the answer to "+q+": closed 20")

	both := ann.ok("how?", "post", "/workspace/y", "how", "--ask=@eve,@joe", "--closes=24h,1", "--desc=no change").id(`Posted (\d+) `)
	eve.ok("", "inbox").says("a question to @eve, @joe, 0 of 2 have answered", "It waits for your answer: `grelot reply "+both+"`, with the text on stdin")
	eve.ok("so", "reply", both).says("Cannot be woken: @ann since ")
	ann.ok("", "inbox").says("as many have answered as you wanted, woke you", "Answered by @eve (20", "Not yet answered by @joe.")
	ann.ok("", "drop", both, "it is clear now").says("Taken back: " + both)
	ann.ok("", "show", both).says("it is clear now", "(it was taken back)", "| # how", "| how?")
	joe.run("so", "reply", both, "--choice=yes").ends(1).says(both + " has nothing to choose from")

	m := ann.post("/workspace/y", "a message", "text")
	ann.ok("", "change", m, "--ask=@joe").says("Changed "+m, "It is a question, open until 20", "@joe since ")
	ann.ok("", "change", m, "--closes=2h").says("It is a question, open until 20")
	ann.run("", "change", m, "--ask=@eve").ends(1).says("who is asked in one stays the same. Post a new one")
	for want, args := range map[string][]string{
		"nobody but you follows that place or works there":      {"--ask=all"},
		"--ask is for the user, or for agents":                  {"--ask=@user,@eve"},
		"nobody is called @nobody":                              {"--ask=@eve,@nobody"},
		"--closes is for a question to agents":                  {"--ask=@user", "--closes=4h"},
		"go with --ask: say who is asked":                       {"--closes=4h"},
		"it can be only one of --task, --idea, --doc and --ask": {"--ask=@eve", "--task"},
		"--choices":                       {"--ask=@eve", "--choices=yes"},
		"--rows goes with --choices":      {"--ask=@eve", "--rows=4"},
		"--choices names something twice": {"--ask=@eve", "--choices=yes,yes"},
	} {
		ann.run("text", append([]string{"post", "/workspace/z", "t", "--desc=no change"}, args...)...).ends(1).says(want)
	}
	ann.run("text", "post", "@eve", "t", "--ask=@joe", "--desc=no change").ends(1).says("@joe cannot be asked there")
	ann.run("text", "post", "/workspace/z", "t", "--ask=@eve", "--closes=soon", "--desc=no change").ends(2).says("--closes='4h,5'")
}
