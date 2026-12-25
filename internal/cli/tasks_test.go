//go:build linux

package cli

import (
	"strings"
	"testing"
)

// Every verb of the tasks against the server's own calls.
func TestTasks(t *testing.T) {
	server := startServer(t)
	ann, bob := at(t, server, "one", "a"), at(t, server, "two", "b")
	ann.register("ann")
	bob.register("bob")
	bob.must("", "follow", "/workspace/shop")

	out := ann.must("It fails since noon.", "task", "open", "/workspace/shop", "repair the build")
	has(t, "opening", out, "grelot: T1 is written down: repair the build", "it wakes @bob")
	has(t, "the post of a task", bob.must("", "inbox"), "post on /workspace/shop", "about T1", "subject: repair the build", "| It fails since noon.", "answer: grelot reply T1, take it: grelot task take T1")
	has(t, "a second", ann.must("", "task", "open", "/workspace/shop", "release it", "--needs", "T1"), "T2 is written down", "it waits for T1")
	has(t, "a draft", ann.must("\"we should probably\", chat 7, 25 Dec", "task", "draft", "/workspace/shop", "look at the cache", "--again", "2026-01-31"), "T3 is written down")

	has(t, "the list", bob.must("", "tasks"), "2 open, 1 ready, 1 draft ·",
		"T1 ready · 1 wait for it · /workspace/shop · repair the build\n", "T2 free · needs T1 · /workspace/shop · release it\n",
		"T3 draft, to be looked at again since 2026-01-31 · /workspace/shop · look at the cache\n")
	has(t, "taking", bob.must("", "task", "take", "--next", "/workspace/shop"), "T1 is yours: repair the build")
	if out = bob.must("", "tasks", "--mine"); !strings.Contains(out, "T1 @bob") || strings.Contains(out, "\nT2 ") {
		t.Errorf("bob's own: %q", out)
	}
	code, _, errOut := ann.run("", "task", "take", "T1")
	if code != exitFailed {
		t.Errorf("taking bob's task: exit %d", code)
	}
	has(t, "taking bob's task", errOut, "@bob owns T1 since", "grelot reply T1")
	has(t, "a word about it", ann.must("How far is it?", "reply", "T1"), "it wakes @bob")
	has(t, "bob reads it", bob.must("", "inbox"), "about T1", "| How far is it?")
	bob.must("", "follow", "T2")
	has(t, "bob's card", bob.must("", "me"), "follows tasks: T2")
	has(t, "a question for the person", ann.must("", "task", "give", "T2", "@user"), "T2 is @user's now")
	has(t, "what waits for the person", ann.must("", "tasks", "--of", "@user"), "T2 waits for the person · needs T1")

	ann.must("", "inbox")
	has(t, "done", bob.must("", "task", "done", "t1", "--note", "in 1.2"), "T1 is done", "it wakes @ann")
	has(t, "ann reads it", ann.must("", "inbox"), "from grelot", "subject: T1 is done, says @bob\n  | in 1.2")
	has(t, "one task", ann.must("", "task", "show", "T2"), "T2 · waits for the person · on /workspace/shop · opened by @ann", "title: release it", "  needs:\n    T1 done · repair the build", "write about it: grelot reply T2 · what was said: grelot show ")
	has(t, "a closed one", ann.must("", "task", "T1"), "done by @bob", ": in 1.2", "  needed by:\n    T2 waits for the person · release it", "  | It fails since noon.")
	has(t, "the closed ones", ann.must("", "tasks", "--closed"), "T1 done")

	has(t, "a draft made real", ann.must("a new text", "task", "change", "T3", "--open", "--title", "measure the cache", "--needs", "none"), "T3 is changed: measure the cache", "it wakes @bob")
	has(t, "after the change", ann.must("", "task", "show", "T3"), "T3 · ready", "title: measure the cache", "  | a new text")
	has(t, "dropped", ann.must("", "task", "drop", "T3"), "T3 is dropped")

	ann.must("", "task", "give", "T2", "@ann")
	code, _, errOut = ann.run("", "bye")
	if code != exitFailed {
		t.Errorf("leaving with a task: exit %d", code)
	}
	has(t, "leaving with a task", errOut, "you still own T2")
	start, _ := ann.hook("session_start", nil)
	has(t, "a session that starts with a task", start, "grelot: tasks: you own T2: run grelot tasks")
	has(t, "given back", ann.must("", "task", "free", "T2"), "T2 is free for others")
	has(t, "who had it", ann.must("", "tasks"), "T2 free, @ann had it until")

	has(t, "a question for the person at once", ann.must("", "task", "open", "/workspace/shop", "which licence", "--for", "@user"), "T4 is written down", "waits for the person: tell them too")
	if out = ann.must("", "task", "open", "/workspace/shop", "mine", "--mine") + ann.must("", "tasks", "--mine"); !strings.Contains(out, "T5 @ann") {
		t.Errorf("one's own at once: %q", out)
	}
	has(t, "a secret", ann.must("AKIA"+"IOSFODNN7EXAMPL2 is the key", "task", "open", "/workspace/shop", "keys"), "looks as if it held a secret", "grelot task change T6")

	for _, tc := range []struct{ args, want string }{
		{"task", "say what to do: open, draft"},
		{"task open /workspace/shop", "name the path and the title"},
		{"task take", "name one task: grelot task take T31"},
		{"task free T1 T2", "name one task"},
		{"task take --next a b", "one path at most"},
		{"task give T2", "who gets it"},
		{"task draft /workspace/shop x --again tomorrow", "is no day"},
		{"task open /workspace/shop x --needs 1", "is no task"},
		{"tasks a b", "one path at most"},
	} {
		code, _, errOut := ann.run("", strings.Fields(tc.args)...)
		if code != exitUsage || !strings.Contains(errOut, tc.want) {
			t.Errorf("grelot %s: exit %d, %q; want %d and %q", tc.args, code, errOut, exitUsage, tc.want)
		}
	}
}
