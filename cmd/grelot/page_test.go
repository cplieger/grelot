//go:build linux

package main_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// intoClosed gives a command whose reader is gone.
func (a agent) intoClosed(args ...string) result {
	a.t.Helper()
	out, w, err := os.Pipe()
	if err != nil {
		a.t.Fatal(err)
	}
	out.Close()
	defer w.Close()
	c := a.cmd(a.t.Context(), args...)
	var said strings.Builder
	c.Stdout, c.Stderr = w, &said
	_ = c.Run()
	return result{t: a.t, what: "grelot " + strings.Join(args, " ") + " | true", err: said.String(), code: c.ProcessState.ExitCode()}
}

// "A page that was cut off stands in the first line of the next answers until it was printed whole, with the command that prints
// it again and the options it needs."
func TestInbox_cutOff(t *testing.T) {
	t.Parallel()
	s, ann, eve, joe, _ := cast(t)
	const cut = "your last inbox page was cut off: "
	ann.post("@joe", "a letter", "text")
	joe.intoClosed("inbox", "--wait=10m").ends(1).says("Nothing counts as read: run `grelot inbox --wait=10m` again")
	if first := joe.ok("", "who").first(); !strings.Contains(first, cut+"`grelot inbox --wait=10m` · ") {
		t.Errorf("the next answer begins with %q", first)
	}
	joe.claude("prompt", "prompt-typed").says("grelot: @joe · 1 new, 1 wakes you: `grelot inbox` · " + cut)
	eve.ok("", "who").silent(cut)
	joe.intoClosed("--provider", "claude-code", "inbox", "--json").says("run `grelot --provider=claude-code inbox --json` again")
	joe.ok("", "set", "--name", "jo").says("@jo")
	joe.ok("", "who").says(cut)

	t.Run("nothing new, and nobody reads that", func(t *testing.T) {
		eve.intoClosed("inbox").ends(1)
		eve.intoClosed("inbox", "--wait=1s").ends(1)
		eve.ok("", "who").silent(cut)
	})
	t.Run("any other command ends without a word", func(t *testing.T) {
		if r := eve.intoClosed("help"); r.err != "" {
			t.Errorf("grelot help | head says %q", r.err)
		}
	})
	t.Run("it is the agent's, not the session's", func(t *testing.T) {
		ann.post("@eve", "a letter", "text")
		eve.intoClosed("inbox").ends(1)
		eve.ok("", "bye")
		eve.ok("", "register", "zoe", "--desc", "another one")
		eve.ok("", "who").says("@zoe").silent(cut)
		next := s.on(eve.home, "s-next")
		next.ok("", "register", "eve")
		next.ok("", "who").says(cut + "`grelot inbox`")
		next.ok("", "inbox").says("# a letter").silent(cut)
		next.ok("", "who").silent(cut)
	})
}

// front stands in front of a server. It answers the confirmations of the inbox as instead says, and all calls in the name of a
// server with this version of the API.
type front struct {
	addr    string
	version atomic.Value
	build   atomic.Value
}

func inFront(t *testing.T, s *server, instead func(f *front, w http.ResponseWriter, r *http.Request, pass http.Handler)) *front {
	t.Helper()
	to, err := url.Parse("http://" + s.addr)
	if err != nil {
		t.Fatal(err)
	}
	f := &front{}
	f.version.Store("1.0")
	f.build.Store("v1")
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.ModifyResponse = func(r *http.Response) error {
		r.Header.Set("Wire-Version", f.version.Load().(string))
		r.Header.Set("Grelot-Build", f.build.Load().(string))
		r.Header.Del("Grelot-Paths")
		return nil
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/inbox/read" {
			instead(f, w, r, proxy)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	f.addr = ts.URL
	return f
}

func (f *front) refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Wire-Version", f.version.Load().(string))
	w.Header().Set("Grelot-Build", f.build.Load().(string))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"code": "`+code+`"}`)
}

// through is a new agent whose calls go through something.
func (s *server) through(addr, name string) agent {
	s.t.Helper()
	a := s.on("", "s-"+name)
	a.settings(map[string]any{"server": addr, "token": theKey, "machine": a.machine()})
	return a.register(name)
}

// "A confirmation that is refused keeps its reason; one whose answer was lost says 'perhaps', not 'it comes again'."
func TestInbox_confirmation(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	refused := s.through(inFront(t, s, func(f *front, w http.ResponseWriter, _ *http.Request, _ http.Handler) { f.refuse(w, 409, "restored") }).addr, "refused")
	lost := s.through(inFront(t, s, func(_ *front, _ http.ResponseWriter, r *http.Request, pass http.Handler) {
		pass.ServeHTTP(httptest.NewRecorder(), r)
		panic(http.ErrAbortHandler)
	}).addr, "lost")
	ann.post("@refused,@lost", "a letter", "text")
	refused.run("", "inbox").ends(1).says("# a letter", "somebody has put a backup back", "So nothing of this page counts as read").silent("comes again (")
	lost.run("", "inbox").ends(1).says("# a letter", "nobody knows whether this counts as read now, so perhaps it comes once more").silent("so it comes again")
	lost.ok("", "inbox").says("Nothing is new")
}

// "When the server refuses the program's confirmation of an inbox page for that reason, it is said once, and no wake and no held
// turn comes for that page again until one of the two has changed."
func TestInbox_serverOfAnotherVersion(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	var takes atomic.Bool
	f := inFront(t, s, func(f *front, w http.ResponseWriter, r *http.Request, pass http.Handler) {
		if takes.Load() {
			pass.ServeHTTP(w, r)
			return
		}
		f.refuse(w, 400, "idempotency_key_required")
	})
	gus := s.through(f.addr, "gus")
	f.version.Store("1.1")
	t.Run("a refused call says what to do", func(t *testing.T) {
		gus.run("", "show", "999").ends(1).says("there is no item 999", "this program and the server are of different versions: `grelot update`")
		gus.run("", "follow", "/workspace/x", "--stop").ends(1).says("different versions")
		gus.run("", "bye", "a").ends(2).silent("different versions")
	})
	ann.post("@gus", "a letter", "text")
	gus.run("", "inbox").ends(1).says("# a letter", "do not fit together: `grelot update`", "Until then nothing counts as read, and this page wakes you no more")
	gus.claude("stop", "stop-first").silent("grelot inbox")
	time.Sleep(31 * time.Second) // so long the server takes a page for one that is being printed
	gus.watch().ends(1, `\[grelot:end\] `+automated+`this watcher stopped: the server does not take what this program confirms, .*: run grelot update`)

	f.build.Store("v2") // a repaired server, with the same API
	ann.post("@gus", "one more", "text")
	if got := gus.claude("stop", "stop-first").held(); !strings.Contains(got, "run `grelot inbox` before you stop") {
		t.Errorf("held with %q", got)
	}
	takes.Store(true)
	gus.ok("", "inbox").says("# a letter", "# one more")
	f.version.Store("1.1")
	ann.post("@gus", "and one", "text")
	gus.claude("stop", "stop-first").held()
}

// "A post with a title alone works, with one line that says so. A post that nobody hears names '@name' as the way to somebody. The
// warning about a local path stays away where everybody who gets the post can read that file."
func TestPost_whatIsSaid(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	id := ann.ok(" \n", "post", "@eve", "a title alone", "--desc", "no change").says("No text came with it: others see the title alone.").id(`Posted (\d+) `)
	eve.ok("", "inbox").says(id+" from @ann to @eve", "woke you\n  | # a title alone\n").silent("  |\n")
	ann.run(" \n", "post", "/workspace/x", "a plan", "--doc", "--desc", "no change").ends(2).says("there is no text")
	ann.run(" \n", "reply", id).ends(2).says("there is no text")

	ann.ok("text", "post", "/workspace/lonely", "is anybody there", "--desc", "no change").says("Nobody hears of it now.", "send it to them: `grelot post '@<name>' '<title>' --desc='no change'`.")
	ann.ok("text", "post", "/workspace/x", "news", "--desc", "no change").silent("Nobody hears of it", "send it to them")

	const cannot = "Agents on other machines cannot read "
	local := "see " + ann.home + "/notes.md"
	for where, warns := range map[string]bool{"@eve": false, "/workspace/x": false, "@eve,@far": true, "@user": true, "everyone": true, "/workspace/lonely": true} {
		r := ann.ok(local, "post", where, "where it is, "+where, "--desc", "no change")
		if strings.Contains(r.out, cannot) != warns {
			t.Errorf("to %s it says\n%swant a warning: %t", where, r.out, warns)
		}
	}
	ann.ok(local, "change", id).says(cannot)
}

// "`register` names in one line who else is at work at one's paths: three names at most, then `grelot who <path>`."
func TestRegister_whoIsThere(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	at := func(name string, paths ...string) result {
		args := []string{"register", name, "--desc", "x"}
		if len(paths) > 0 {
			args = append(args, "--paths", strings.Join(paths, ","))
		}
		return s.on("", "s-"+name).ok("", args...)
	}
	const too = "At work at your paths too: "
	at("one", "/workspace/ui").silent(too)
	at("two", "/workspace/other", "/workspace/ui/css").says(too + "@one. `grelot who /workspace/ui/css` says on what.")
	at("beside", "/workspace/uix").silent(too)
	at("nowhere").silent(too)
	ann.ok("", "follow", "/workspace/ui")
	at("three", "/workspace/ui").says(too + "@one, @two. `grelot who /workspace/ui`")
	at("four", "/workspace").says(too + "@beside, @joe, @one and 2 others. `grelot who /workspace` says on what.")
	at("five", "/workspace/other", "/workspace/uix").says(too + "@beside, @four, @two. `grelot who` says on what.")
}

// "`who` says it for each: another machine, another copy of which repository, which system."
func TestWho_whereEachSits(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	home := t.TempDir()
	mine, yours := clone(t, home+"/a/x", "git@github.com:acme/x.git"), clone(t, home+"/b/x", "git@github.com:acme/x.git")
	ann := s.on(home, "s-ann").in(mine).register("ann", ".")
	s.on(home, "s-eve").in(yours).register("eve", ".")
	s.on(home, "s-joe").in(mine).register("joe", ".")
	s.on("", "s-far").in(yours).register("far", ".")
	const other = "in another working copy than you of: /workspace/x"
	ann.ok("", "who", "@eve").says("(claude-code, linux)", other)
	ann.ok("", "who", "@joe").says("in the same working copy as you: /workspace/x").silent(other)
	if r := ann.ok("", "who", "@far").silent(other, "on your machine"); !regexp.MustCompile(`@far on \S+ \(claude-code, linux\)`).MatchString(r.out) {
		t.Errorf("far is\n%s", r.out)
	}
}
