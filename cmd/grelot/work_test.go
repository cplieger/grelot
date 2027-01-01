//go:build linux

package main_test

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// task puts open work somewhere and gives its number.
func (a agent) task(where, title string, more ...string) string {
	a.t.Helper()
	return a.post(where, title, "Done when: it works", append([]string{"--task"}, more...)...)
}

// "Takes the next free task; first those marked `--first`, then the lowest number." "Finishes it." "Hands your work
// on; without a name it is free for others again."
func TestTake(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	w := ann.task("/workspace/x", "the release")
	build := ann.task(w, "build it")
	test := ann.post(w, "try it", "text", "--task", "--needs="+build)
	first := ann.ok("text", "post", "/workspace/y", "the leak", "--task", "--first", "--desc", "no change").
		says("Posted ", "It is free: whoever takes it begins it, with `grelot take ").id(`Posted (\d+) `)
	decide := ann.ok("text", "post", w, "decide", "--task", "--needs=the user has decided, and said so", "--desc", "no change").
		says("It is work, waits for somebody to take its words out").id(`Posted (\d+) `)

	r := eve.ok("", "take").says(first+" is yours, and begun. When it is done: `grelot done "+first+" '<what came of it>'`.", first+" from @ann at /workspace/y", "taken by @eve since ", "| # the leak", "| text")
	r.silent("Woken", "Nobody is woken")
	joe.ok("", "take", "/workspace/x").says(build+" is yours, and begun", "| Done when: it works")
	eve.ok("", "take", "/workspace/x").says("Nothing is free at /workspace/x now.", "Also at work there: @joe ("+build+").", "What is not begun at /workspace/x:", test+" @ann", "waits for "+build, "| try it", decide+" @ann").silent(first + " @ann")
	eve.run("", "take", build).ends(1).says("@joe has "+build+" since 20", "no message can wake it since 20", "`grelot reply "+build+"`", "Only @joe and the user give it on")
	eve.ok("", "take", test).says(test+" is yours, and waits for "+build+". You are woken when it can start: then `grelot take "+test+"` begins it.", "Also at work there: @joe ("+build+").")
	eve.run("", "done", w, "x").ends(1).says(w + " has unfinished work in it: " + build + ", " + test + ", " + decide + ". It is finished with the last of that")
	joe.run("", "done", build).ends(2).says("`grelot done <number> '<what came of it>'`")
	eve.run("", "done", build, "x").ends(1).says(build + " is not yours but @joe's")

	joe.ok("", "done", build, "it builds on all three").says("Done: "+build+".", "Cannot be woken: @eve since ")
	eve.ok("", "inbox").says("yours, and it can start now, woke you", "# try it").says("what your work needed is done, woke you").says("done by @joe, 20", "| it builds on all three")
	eve.ok("", "show", test).says("given to @eve, not begun", "It needs:", build+": done 20", "| build it", "| # try it")
	eve.ok("", "take", test).says(test + " is yours, and begun")
	ann.ok("", "show", "/workspace/x").says("what is unfinished work, and then all else", w+" @ann", "3 in it, 2 of them unfinished work", "free: `grelot take "+w+"`")
	eve.ok("", "who", "@eve").says("has "+test+", taken | try it", "has "+first+", taken | the leak")
	eve.ok("", "show", "mine").says("your work, your documents and then", first+" @ann", test+" @ann")

	ann.ok("", "take", decide)
	ann.ok("", "change", decide, "--needs=").says("Changed "+decide, "It is work, given to @ann, not begun")
	ann.ok("", "give", decide, "@user").says(decide+" is @user's now.", "Woken: @user")
	eve.ok("", "done", test, "it works")
	ann.ok("", "drop", decide, "nobody needs it").says("Dropped: ", "Finished with it, as the last work in it: "+w+".") // the author, while the user has not begun
	ann.ok("", "show", w).says("done, with the last work in it, 20", "dropped by @ann, 20", "| decide | nobody needs it")
	ann.ok("", "done", w, "version 2 is out").says("Done: " + w)
	other := ann.task("/workspace/x", "one more")
	joe.ok("", "done", ann.task(other, "its only task"), "so").says("Finished with it, as the last work in it: " + other + ".")
	ann.ok("", "inbox").says("the last work in it is finished: say what came of it with `grelot done " + other + " '<what came of it>'`, woke you")
	joe.ok("", "show", w).says("done by @ann", "| version 2 is out")
	ann.run("", "take", w).ends(0) // it comes back with what was dropped last
}

// "An item with all that lies in it": what is unfinished comes first, and of more than a handful each line has only what the line above
// the list does not say. "What an agent wrote and has."
func TestShow_largeWork(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	w := ann.task("/workspace/x", "the release")
	first, last := ann.task(w, "the first"), ann.task(w, "the last")
	eve.ok("", "take", first)
	joe.ok("", "done", last, "it was easy")
	joe.ok("", "show", w).says("In it:\n  "+first+" @ann, 20", "taken by @eve since 20", "whole: `grelot show "+first+"`", "Finished or dropped in it: 1. `grelot show "+w+" --more=finished` lists them.").silent(last + " @ann")
	joe.ok("", "show", w, "--more=finished").says("In it:\n  "+last+" @ann, 20", "done by @joe, 20", "| the last | it was easy").silent("the first", "# the release")

	var own []string
	for i := range 4 {
		own = append(own, ann.task(w, fmt.Sprintf("part %d", i)))
	}
	eve.ok("", "take", own[0])
	eve.ok("", "take", own[1])
	eve.ok("", "take", own[2])
	word := joe.reply(w, "good luck")
	free, all := own[3], joe.ok("", "show", w)
	all.says("In it, each whole with `grelot show <number>`, and what is free is yours with `grelot take <number>`:", " · taken by @eve | the first\n", " · free | part 3\n", "  "+word+" @joe, 20", "| good luck", "Finished or dropped in it: 1.").silent("whole:", "taken by @eve since", "grelot take "+free)
	joe.ok("", "show", w, "--full").says("In it:", "| Done when: it works", "Finished or dropped in it: 1. `grelot show "+w+" --full --more=finished` lists them.")
	if got := joe.ok("", "show", w, "--json").out; !strings.Contains(got, "it was easy") || strings.Contains(got, `"finished":`) {
		t.Errorf("as JSON something is left out:\n%s", got)
	}

	joe.ok("", "take", free).says("Also at work there: @eve (" + own[2] + ", " + own[1] + ", " + own[0] + " and 1 more).")
	joe.ok("", "show", "@eve").says("4 in the hands of @eve, its unfinished work and then its documents, the newest first:", own[2]+" @ann", "Nothing is written by @eve.", "Nothing is sent to @eve.")
	joe.ok("", "show", "@eve", "--limit=1").says("Older ones: `grelot show '@eve' --limit=1 --more=has.")
}

// "It can start when those are done. Also a day or words, until somebody takes them out with `change`." "A circle is
// refused with the numbers along it." "An option given again replaces what it said before."
func TestNeeds(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	ann = ann.with("TZ", "America/New_York")
	a, b := ann.task("/workspace/x", "a"), ann.task("/workspace/x", "b")
	message, private := ann.post("/workspace/x", "a message", "text"), ann.task("@eve", "among us")
	tomorrow := time.Now().In(mustZone(t, "America/New_York")).AddDate(0, 0, 2).Format("2006-01-02")
	c := ann.task("/workspace/x", "c", "--needs="+a+","+b+","+tomorrow, "--needs=the user has decided")
	ann.ok("", "show", c).says("waits for "+a+", "+b+", "+tomorrow+", somebody to take its words out", a+": free", b+": free", tomorrow+": not yet", "| the user has decided")
	eve.with("TZ", "UTC").ok("", "show", c).says(" 05:00 UTC") // the same moment, for one in another place
	ann.run("", "change", a, "--needs="+c).ends(1).says("the work would wait for itself: " + a + " waits for " + c + " waits for " + a + ". Leave out")
	ann.run("", "change", a, "--needs="+a).ends(1).says(a + " would wait for itself")
	ann.run("", "change", a, "--needs="+message).ends(1).says(message+" is no work", "`grelot change "+message+" --task`")
	ann.run("", "change", a, "--needs="+private).ends(1).says(private + " was sent to certain agents")
	ann.run("", "change", a, "--needs=999").ends(1).says("there is no item 999")
	ann.run("", "change", a, "--needs=2027-02-30").ends(2).says("there is no day 2027-02-30")
	ann.run("", "change", a, "--needs="+b+",when it rains").ends(2).says("Give words in a --needs of their own")
	ann.run("text", "post", "/workspace/x", "t", "--needs="+a, "--desc", "no change").ends(1).says("--needs is for work: say --task with it")
	ann.run("text", "post", "/workspace/x", "t", "--task", "--doc", "--desc", "no change").ends(1).says("only one of --task, --idea, --doc and --ask")
	ann.ok("", "drop", b).says(c + " needs " + b + ", and that was dropped. It never starts so: `grelot change " + c + " --needs='<what it needs instead>'`")
	ann.ok("", "show", c).says(b+", which was dropped: that does not count as done", "`grelot change "+c+" --needs=''`")
	ann.ok("", "change", a, "--idea").says(c + " needs " + a + ", and that is an idea. It waits as long as it is one")
	ann.ok("", "change", a, "--task")
	ann.ok("", "change", c, "--needs=").says("It is free")
	ann.ok("", "change", message, "--task", "--first").says("Changed "+message, "It is free")
	if got := eve.ok("", "take").id(`(\d+) is yours`); got != message {
		t.Errorf("the next one is %s, want %s", got, message)
	}
	ann.run("", "change", message, "--idea").ends(1).says("@eve has begun " + message)
	idea := ann.ok("text", "post", "/workspace/x", "some day", "--idea", "--desc", "no change").says("It is work, an idea.").id(`Posted (\d+) `)
	eve.run("", "take", idea).ends(1).says(idea+" is an idea: nobody should take it yet", "`grelot change "+idea+" --task`")
	eve.run("", "change", message, "--idea").ends(1).says("you have begun "+message, "`grelot give "+message+"`")
	eve.run("", "done", ann.post("/workspace/x", "t", "text"), "x").ends(1).says("is no work")
	eve.ok("", "done", a, "so").says("Done: " + a)
	eve.run("", "change", a, "--title", "x").ends(1).says(a+" was finished by @eve at ", "`grelot take "+a+"` opens it again")
	if r := eve.run("", "take", "/workspace/none", "--json").ends(0); strings.Contains(r.out, `"item"`) {
		t.Errorf("as JSON nothing free is %s", r.out)
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// "Five programs take from one path: no task twice, none left, none given out that waits. The same with the server
// stopped hard in between." A call that the server may have got goes on by itself. One that it never got says so, and is
// given again, as an agent does.
func TestTake_serverStopped(t *testing.T) {
	t.Parallel()
	count := 60
	if n, err := strconv.Atoi(os.Getenv("GRELOT_TASKS")); err == nil {
		count = n
	}
	s := start(t, "", "")
	home := t.TempDir()
	lead := s.on(home, "s-lead").register("lead")
	w := lead.task("/workspace/x", "all of it")
	needs := map[string]string{}
	last := ""
	for i, by := range s.many(count) {
		var more []string
		if i%4 == 3 {
			more = []string{"--needs=" + last}
		}
		id := by.task(w, fmt.Sprint(i), more...)
		if i%4 == 3 {
			needs[id] = last
		}
		last = id
	}
	var mu sync.Mutex
	var commits sync.RWMutex // nobody takes while a task that another needs is on its way to done
	taken, finished := map[string]string{}, map[string]bool{}
	needed := map[string]bool{}
	for _, id := range needs {
		needed[id] = true
	}
	var all sync.WaitGroup
	for i := range 5 {
		name := fmt.Sprintf("worker-%d", i)
		a := s.on(home, "s-"+name).register(name)
		all.Go(func() {
			for {
				commits.RLock()
				r := again(a, "take", "/workspace/x", "--json")
				var got struct{ Item *struct{ ID int64 } }
				if err := json.Unmarshal([]byte(r.out), &got); r.code != 0 || err != nil {
					commits.RUnlock()
					t.Errorf("%s takes: %d, %v\n%s%s", name, r.code, err, r.out, r.err)
					return
				}
				if got.Item == nil {
					commits.RUnlock()
					mu.Lock()
					over := len(finished) == count
					mu.Unlock()
					if over || t.Failed() {
						return
					}
					time.Sleep(20 * time.Millisecond) // until others have done what the rest waits for
					continue
				}
				id := strconv.FormatInt(got.Item.ID, 10)
				mu.Lock()
				if by, twice := taken[id]; twice {
					t.Errorf("%s is given to %s and to %s", id, by, name)
				}
				if n := needs[id]; n != "" && !finished[n] {
					t.Errorf("%s gets %s, which waits for %s", name, id, n)
				}
				taken[id] = name
				mu.Unlock()
				commits.RUnlock()
				if needed[id] {
					commits.Lock()
				}
				if r := again(a, "done", id, "so"); r.code != 0 {
					t.Errorf("%s finishes %s: %s%s", name, id, r.out, r.err)
				}
				mu.Lock()
				finished[id] = true
				mu.Unlock()
				if needed[id] {
					commits.Unlock()
				}
			}
		})
	}
	stopped := 0
	for ; stopped < 5; stopped++ {
		time.Sleep(700 * time.Millisecond)
		mu.Lock()
		over := len(finished) == count
		mu.Unlock()
		if over {
			break
		}
		s.stop(syscall.SIGKILL)
		s = start(t, s.dir, s.addr)
	}
	all.Wait()
	if stopped == 0 {
		t.Error("the server was never stopped while they worked")
	}
	r := lead.ok("", "show", w, "--json")
	var shown struct {
		Item   struct{ State string }
		Inside []struct {
			State string
			By    string `json:"finished_by"`
			ID    int64
		}
	}
	if err := json.Unmarshal([]byte(r.out), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.Item.State != "done" || len(shown.Inside) != count || len(taken) != count {
		t.Errorf("of %d tasks %d were taken, %d are there, and the work is %s", count, len(taken), len(shown.Inside), shown.Item.State)
	}
	for _, i := range shown.Inside {
		if by := taken[strconv.FormatInt(i.ID, 10)]; i.State != "done" || i.By != by {
			t.Errorf("%d is %s by %q, and %q was told that it has it", i.ID, i.State, i.By, by)
		}
	}
	if m := regexp.MustCompile(`"level":"ERROR"|"msg":"[a-z._]+\.failed"`).FindString(s.log.String()); m != "" {
		t.Errorf("the server says\n%s", s.log)
	}
}

// again gives a command until the server has got it.
func again(a agent, args ...string) result {
	a.t.Helper()
	for {
		r := a.run("", args...)
		said := r.out + r.err
		if r.code == 0 || !strings.Contains(said, "cannot be reached") || strings.Contains(said, "Nobody knows") {
			return r
		}
	}
}

// "Whoever made a task hears of its end": in the inbox, in one line, once, and without being woken.
func TestDone_makerFindsIt(t *testing.T) {
	t.Parallel()
	_, ann, _, _, far := cast(t)
	id := ann.post("@far", "write the page", "It is done when the page is there.", "--task")
	far.ok("", "take", id)
	far.ok("", "done", id, "it is at /web").says("Done: " + id)
	r := ann.ok("", "inbox").says(id+" @ann", "done by @far", "you made it", "write the page", "it is at /web").silent("woke you", "when the page is there")
	if n := strings.Count(r.out, "you made it"); n != 1 {
		t.Errorf("it is there %d times:\n%s", n, r.out)
	}
	ann.ok("", "inbox").says("Nothing is new")
}
