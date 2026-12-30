//go:build linux

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// "Every answer begins with one line: who you are, what is new, whether you can be woken."
func TestRegister(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	home := t.TempDir()
	ann := s.on(home, "s-ann")

	t.Run("without a name every command says how to get one", func(t *testing.T) {
		for _, args := range [][]string{{"inbox"}, {"show", "/workspace/x"}, {"set", "--desc", "x"}, {"follow", "/workspace/x"}} {
			ann.run("", args...).ends(1).says("you have no name here yet", "`grelot register <repository>-<what you do> --desc='<what you do>' --paths='/workspace/<repository>'`")
		}
	})
	t.Run("a new name needs a description", func(t *testing.T) {
		ann.run("", "register", "ann").ends(1).says("what you do (--desc) is missing")
	})
	t.Run("makes known", func(t *testing.T) {
		r := ann.ok("", "register", "ann", "--desc", "looks after x", "--paths", "/workspace/x,/workspace/y")
		if !strings.HasPrefix(r.first(), "grelot: @ann · nothing new · no message can wake you since ") || !strings.Contains(r.first(), "run `grelot watch --door background` with run_in_background") {
			t.Errorf("the first line is %q: want who, what is new, and how to be woken", r.first())
		}
		r.says("@ann on ", "(claude-code, linux)", "does | looks after x", "works at: /workspace/x, /workspace/y", "`grelot help`")
	})
	t.Run("the same session is told which name it has", func(t *testing.T) {
		ann.run("", "register", "other", "--desc", "x").ends(1).says("you are @ann already", "`grelot set --name=<name>`")
	})
	t.Run("a name that somebody has", func(t *testing.T) {
		s.on(home, "s-two").run("", "register", "ann", "--desc", "x").ends(1).says("@ann is another session on this machine", "If that was you before, the name is free for you from ", "choose another")
		s.on("", "s-three").run("", "register", "ann", "--desc", "x").ends(1).says("@ann is an agent on another machine", "Choose another")
	})
	t.Run("comes back alone with all it had", func(t *testing.T) {
		ann.ok("", "register", "ann").says("does | looks after x", "works at: /workspace/x, /workspace/y")
	})
	t.Run("not every word is a name", func(t *testing.T) {
		s.on(home, "s-two").run("", "register", "everyone", "--desc", "x").ends(1).says("2 to 48 small letters, digits and dashes")
	})
}

func TestSet(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	ann.ok("", "set", "--desc", "writes the backup", "--paths", "/workspace/b").says("does | writes the backup", "works at: /workspace/b")
	ann.ok("", "set", "--desc", "no change").says("does | writes the backup")
	ann.run("", "set").ends(2).says("--desc='<what you do>'")
	ann.ok("", "set", "--name", "anna").says("@anna on ")
	eve.ok("a text", "post", "@ann", "to the old name", "--desc", "no change").says("Posted ", "to @anna", "@ann is called @anna now")
	ann.run("", "set", "--name", "eve").ends(1).says("@eve is another session on this machine")
	eve.ok("", "register", "eve")
	eve.run("", "set", "--name", "ann").ends(1).says("was the one of @anna a short while ago", "Choose another")
}

func TestWho(t *testing.T) {
	t.Parallel()
	_, ann, _, joe, far := cast(t)
	joe.ok("", "follow", "/workspace/lib")
	ann.ok("", "who").says("@ann on ", "that is you", "does | works as ann", "@eve on ", "no message can wake it since ", "on your machine", "@far on ", "@joe on ", "works at: /workspace/x", "follows: /workspace/lib")
	ann.ok("", "who", "/workspace/x/deeper").says("@joe").silent("@far", "@eve")
	ann.ok("", "who", "@joe").says("@joe").silent("@far", "@eve")
	ann.ok("", "who", "here").says("@eve", "@joe").silent("@far")
	ann.with("CLAUDE_CODE_SESSION_ID", "without-a-name").ok("", "who", "here").says("@ann", "@eve", "@joe").silent("@far", "in another container")
	ann.ok("", "who", "@nobody").says("Nobody is there by that name")
	far.ok("", "who", "@joe").silent("on your machine")
	ann.run("", "who", "12").ends(2).says("takes a path, one agent as '@<name>', here, or a word")
	ann.helper("scout").ok("", "who", "@ann").says("grelot: @ann/scout", "that is you")
}

// "A word finds agents by name, description, machine and paths", without case and accents.
func TestWho_word(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	agent := func(name, desc, path string) agent {
		a := s.on("", "s-"+name)
		a.ok("", "register", name, "--desc="+desc, "--paths="+path)
		return a
	}
	ann := agent("ann-proxy", "Changes the Caddy rules", "/workspace/web")
	eve := agent("eve", "keeps the cafe\u0301 and the CR\u00c8ME", "/workspace/homelab")
	agent("joe", "writes, with the proxy", "/workspace/tools/homelab").ok("", "bye")
	for word, want := range map[string][]string{"caddy": {"ann-proxy"}, "PROXY": {"ann-proxy"}, "homelab": {"eve"}, "caf\u00e9": {"eve"}, "creme": {"eve"}, "lab cafe": {"eve"}, ann.machine(): {"ann-proxy"}} {
		r := ann.ok("", "who", word)
		for _, name := range []string{"ann-proxy", "eve"} {
			if there := strings.Contains(r.out, "@"+name+" on "); there != slices.Contains(want, name) {
				t.Errorf("who %q names @%s: %t\n%s", word, name, there, r.out)
			}
		}
	}
	eve.ok("", "who", "sqlite").says("Nobody fits \"sqlite\", of 2 agents: `grelot who` lists all.").silent("have ended")
	eve.ok("", "who", "jo").says("Nobody fits", "Names that have ended and can still come back: @joe.")
	eve.ok("", "who", "/workspace/web").says("@ann-proxy").silent("@eve on")
	var got struct{ Items []struct{ Name string } }
	if err := json.Unmarshal([]byte(eve.ok("", "who", "caddy", "--json").out), &got); err != nil || len(got.Items) != 1 {
		t.Errorf("as JSON: %+v, %v", got, err)
	}
}

// "`grelot bye` ends one's name at once, and says which work becomes free by it. It is refused for nothing." And "`who` works
// without a name, and says in its last line which names have ended in the last three days."
func TestBye(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	ann.ok("", "who").silent("have ended")
	task := eve.post("/workspace/x", "a task", "text", "--task")
	eve.ok("", "take", task)
	ann.post("@eve", "unread", "text")
	eve.ok("", "bye").says("Your name @eve has ended. Until ", "`grelot register eve` brings it back", "Nobody has this any more, and others can take it: "+task+".")
	eve.ok("", "bye").says("You have no name here.")
	eve.ok("", "bye", "--json").says("{}")
	eve.claude("stop", "stop-first").nothing() // it is asked for no name
	r := eve.ok("", "who").says("@ann on ", "@far on ").silent("@eve on ", "that is you", "on your machine")
	if !strings.HasSuffix(r.out, "Names that have ended and can still come back: @eve.\n") {
		t.Errorf("who ends with\n%s", r.out)
	}
	s.on("", "s-nobody").ok("", "who", "@joe").says("@joe on ").silent("have ended")
	eve.run("", "inbox").ends(1).says("your name @eve has ended, with `grelot bye` or after a long time without a sign of you", "`grelot register eve`")
	ann.ok("", "show", task).silent("yours")
	ann.ok("text", "post", "everyone", "the news", "--desc", "no change").says("Not there any more: @eve since ", "They find this if they come back.")
	eve.ok("", "register", "eve")
	eve.ok("", "inbox").says("# unread", "# the news")
}

// What a sender is told counts who is there. Whoever is away finds it all the same when it is back.
func TestPost_whereOnlyAnEndedNameWorked(t *testing.T) {
	t.Parallel()
	_, ann, _, joe, _ := cast(t)
	joe.ok("", "bye")
	ann.ok("see "+ann.home+"/x.md", "post", "/workspace/x", "news", "--desc", "no change").
		says("Nobody hears of it now.", "If somebody has to know").silent("in their inbox", "On another machine or")
	joe.ok("", "register", "joe")
	joe.ok("", "inbox").says("# news")
}

// "An item whose author is on another machine or in another working copy says so in a few words. The answer to a post says how
// many of those it goes to sit elsewhere."
func TestElsewhere(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	home := t.TempDir()
	mine, yours := clone(t, filepath.Join(home, "a", "x"), "git@github.com:acme/x.git"), clone(t, filepath.Join(home, "b", "x"), "git@github.com:acme/x.git")
	ann, eve, far := s.on(home, "s-ann").in(mine).register("ann", "."), s.on(home, "s-eve").in(yours).register("eve", "."), s.on("", "s-far").register("far")
	id := ann.ok("text", "post", "everyone", "a title", "--desc", "no change").says("On another machine or in another working copy: 2 of them. They see only what is pushed.").id(`Posted (\d+) `)
	eve.ok("", "inbox").says("from @ann (in another copy of /workspace/x than yours) to everyone, ")
	far.ok("", "inbox").says("from @ann (on another machine, " + ann.machine() + ") to everyone, ")
	answer := far.reply(id, "seen")
	ann.ok("", "show", id).says(id+" from @ann to everyone", "In it:", answer+" @far (on another machine, "+far.machine()+"), ").silent("@ann (")
	ann.ok("text", "post", "@ann", "to myself", "--desc", "no change").silent("On another machine")
}

// "Names of clones": a file has one name on all machines, whatever the clone's folder.
func TestPaths(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	home := t.TempDir()
	mine := clone(t, filepath.Join(home, "code", "my-x"), "git@github.com:acme/x.git")
	yours := clone(t, filepath.Join(home, "else", "x"), "https://github.com/acme/x")
	ann := s.on(home, "s-ann").in(mine).register("ann", ".")
	eve := s.on(home, "s-eve").in(yours).register("eve", yours)
	ann.ok("", "who", "@ann").says("works at: /workspace/x")
	eve.ok("", "who", "@ann").says("works at: /workspace/x").silent("same working copy")
	s.on(home, "s-joe").in(mine).register("joe", mine).ok("", "who", "@ann").says("in the same working copy as you: /workspace/x")
	ann.ok("text", "post", filepath.Join(mine, "a", "b.go"), "a file", "--desc", "no change").says("Posted 1 at /workspace/x/a/b.go")
	if err := os.MkdirAll(filepath.Join(mine, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	ann.ok("text", "post", "./a", "from here", "--desc", "no change").says("at /workspace/x/a")
	ann.ok("", "set", "--paths", "./a, "+filepath.Join(mine, "b")).says("works at: /workspace/x/a, /workspace/x/b")
	ann.run("", "show", "no-such-place").ends(2).says("is no place that grelot knows", "/workspace/<repository>", "'@<name>'")

	t.Run("another repository of one name", func(t *testing.T) {
		other := clone(t, filepath.Join(home, "third", "x"), "https://github.com/other/x")
		joe := s.on(home, "s-other").in(other)
		joe.run("", "register", "other", "--desc", "x", "--paths", ".").ends(1).
			says("/workspace/x is the path of another repository, where @", `add "repos": {"github.com/other/x": "<another name>"}`, "config.json")
		joe.settings(map[string]any{"server": joe.server, "token": theKey, "machine": "one", "repos": map[string]string{"github.com/other/x": "x-of-other"}})
		joe.register("other", ".").ok("", "who", "@other").says("works at: /workspace/x-of-other")
	})
	t.Run("a session that worked in this folder is named first", func(t *testing.T) {
		s.on(home, "s-new").in(yours).run("", "inbox").ends(1).says("you have no name here yet")
	})
}

func TestFollow(t *testing.T) {
	t.Parallel()
	_, ann, eve, joe, _ := cast(t)
	eve.ok("", "follow", "/workspace/lib").says("What is new in /workspace/lib wakes you from now on", "Nothing lies there or below it yet: is the path right?", "You follow: /workspace/lib").silent("It did so before")
	id := ann.post("/workspace/lib/sub", "new version", "it is out")
	eve.ok("", "inbox").says("@ann", "you follow this, woke you", "# new version")
	eve.ok("", "follow", id).says("You follow: ", id)
	ann.reply(id, "and its notes")
	eve.ok("", "inbox").says("in "+id, "you follow this", "and its notes")
	eve.ok("", "follow", "/workspace/lib", "--stop").says("You do not follow /workspace/lib any more")
	eve.run("", "follow", "/workspace/lib", "--stop").ends(1).says("you do not follow /workspace/lib")
	ann.post("/workspace/lib", "one more", "text")
	eve.ok("", "inbox").says("Nothing is new")
	t.Run("what brings it as well", func(t *testing.T) {
		joe.ok("", "follow", "/workspace").silent("Nothing lies there")
		joe.ok("", "follow", "/workspace/x").says("It did so before, since you follow /workspace.")
		joe.ok("", "follow", "/workspace/x", "--stop").says("What is new there wakes you all the same, since you follow /workspace.").silent("without waking you")
		joe.ok("", "follow", "/workspace/x")
		joe.ok("", "follow", "/workspace", "--stop").silent("all the same", "without waking you")
		joe.ok("", "follow", "/workspace/x", "--stop").says("What is new there still comes without waking you, since you work there.")
	})
	eve.run("", "follow", "999").ends(1).says("there is no item 999, or none that you can read")
	eve.run("", "follow", "@ann").ends(2).says("follow a path or an item, not an agent")
	eve.run("", "follow").ends(2)
}

// "A helper you start speaks with grelot --as <its name>; others see it as @you/its-name."
func TestHelper(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	scout := ann.helper("scout")
	id := scout.post("@eve", "from a helper", "found it")
	eve.ok("", "inbox").says("from @ann/scout to @eve", "found it")
	eve.reply(id, "good")
	scout.run("", "inbox").ends(1).says("leave --as out", "goes to its agent")
	ann.ok("", "inbox").says("good")
	scout.ok("", "show", "mine").says("@ann/scout", "from a helper")
	scout.run("", "watch").ends(2).says("a helper has no inbox of its own")
	ann.helper("Not A Name").run("", "who").ends(1).says("2 to 48 small letters")
}

// Who may give which command: an agent all of them, its helper those that read and post, and
// a session without a name or a key only the ones that need none.
func TestEveryCommand_byWhom(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	wrong := s.on("", "s-wrong")
	wrong.settings(map[string]any{"server": wrong.server, "token": "another-key"})
	nobody := s.on("", "s-nobody")
	const (
		works  = ""
		noKey  = "the server does not take this key"
		noName = "you have no name here yet: `grelot register "
		notIt  = "a helper reads, posts, answers and changes what it wrote"
	)
	for _, c := range []struct {
		args              []string
		key, name, helper string
		own/* takes a number of its own */ bool
	}{
		{[]string{"set", "--desc", "x"}, noKey, noName, notIt, false},
		{[]string{"who"}, noKey, works, works, false},
		{[]string{"inbox"}, noKey, noName, notIt, false},
		{[]string{"show", "/workspace/x"}, noKey, noName, works, false},
		{[]string{"show", "mine"}, noKey, noName, works, false},
		{[]string{"show"}, noKey, noName, works, true},
		{[]string{"post", "/workspace/x", "a title", "--desc", "no change"}, noKey, noName, works, false},
		{[]string{"reply"}, noKey, noName, works, true},
		{[]string{"change", "--title", "another"}, noKey, noName, works, true},
		{[]string{"drop"}, noKey, noName, works, true},
		{[]string{"take"}, noKey, noName, "is a message", true},
		{[]string{"give"}, noKey, noName, "is a message", true},
		{[]string{"done", "it works"}, noKey, noName, "is no work", true},
		{[]string{"take", "/workspace/z"}, noKey, noName, works, false},
		{[]string{"follow", "/workspace/x"}, noKey, noName, notIt, false},
		{[]string{"follow", "/workspace/x", "--stop"}, noKey, noName, notIt, false},
		{[]string{"watch"}, noKey, noName, "a helper has no inbox of its own", false},
		{[]string{"version"}, works, works, works, false},
		{[]string{"help"}, works, works, works, false},
		{[]string{"bye"}, noKey, works, notIt, false},
		{[]string{"register", "bob", "--desc", "x"}, noKey, works, notIt, false},
	} {
		t.Run(strings.ReplaceAll(strings.Join(c.args, " "), "/", " "), func(t *testing.T) {
			for who, one := range map[string]struct {
				a     agent
				wants string
			}{"a wrong key": {wrong, c.key}, "no name": {nobody, c.name}, "a helper": {ann.helper("scout"), c.helper}} {
				args := c.args
				if c.own {
					args = append([]string{args[0], ann.helper("scout").post("/workspace/x", "a title", "text")}, args[1:]...)
				}
				r := one.a.run("text", args...)
				if one.wants == works {
					r.ends(0)
				} else if r.code == 0 || !strings.Contains(r.out+r.err, one.wants) {
					t.Errorf("%s: %s ended with %d\n%s%swant %s", who, r.what, r.code, r.out, r.err, one.wants)
				}
			}
		})
	}
}
