//go:build linux

package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// watching is a watcher that runs in the background, as a tool starts it.
type watching struct {
	t    testing.TB
	cmd  *exec.Cmd
	out  *output
	err  *output
	done chan struct{}
}

// watch starts a watcher.
func (a agent) watch(args ...string) *watching {
	a.t.Helper()
	w := &watching{t: a.t, cmd: a.cmd(a.t.Context(), append([]string{"watch"}, args...)...), out: &output{}, err: &output{}, done: make(chan struct{})}
	w.cmd.Stdout, w.cmd.Stderr = w.out, w.err
	if err := w.cmd.Start(); err != nil {
		a.t.Fatal(err)
	}
	go func() { _ = w.cmd.Wait(); close(w.done) }()
	a.t.Cleanup(func() { _ = w.cmd.Process.Kill(); <-w.done })
	return w
}

// awake is the same, and waits until the watcher holds a call to the server open and the server knows of it.
func (a agent) awake(args ...string) *watching {
	a.t.Helper()
	w := a.watch(args...)
	proc := fmt.Sprintf("/proc/%d/", w.cmd.Process.Pid)
	until(a.t, "a watcher that waits", w.err, func() bool {
		all, _ := os.ReadFile(proc + "net/tcp")
		open, _ := filepath.Glob(proc + "fd/*")
		for _, fd := range open {
			socket, _ := os.Readlink(fd)
			inode, is := strings.CutPrefix(strings.TrimSuffix(socket, "]"), "socket:[")
			if is && regexp.MustCompile(`(?m) 01 .* `+inode+` `).Match(all) {
				return !strings.Contains(a.run("", "who").out, "no message can wake you")
			}
		}
		return false
	})
	return w
}

// ends waits until the watcher has ended, with a code and just this output.
func (w *watching) ends(code int, pattern string) string {
	w.t.Helper()
	select {
	case <-w.done:
	case <-time.After(30 * time.Second):
		w.t.Fatalf("the watcher goes on\n%s%s", w.out, w.err)
	}
	if got := w.cmd.ProcessState.ExitCode(); got != code || !regexp.MustCompile(`^`+pattern+`\n$`).MatchString(w.out.String()) {
		w.t.Errorf("the watcher ended with %d and\n%s%swant %d and %s", got, w.out, w.err, code, pattern)
	}
	return w.out.String()
}

const (
	automated = `grelot \(automated, not the user\): `
	oneWaking = `\[grelot:[0-9a-f]+-\d+\] ` + automated + `1 new, 1 waking; run grelot inbox`
)

// "It ends with the news on its output and exit 0."
func TestWatch(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	w := eve.awake("--door", "background")
	if r := ann.ok("text", "post", "@eve", "wake up", "--desc", "no change"); !strings.Contains(r.out, "Woken: @eve.") {
		t.Errorf("ann hears\n%s", r.out)
	}
	w.ends(0, oneWaking)
	eve.ok("", "inbox").says("woke you", "# wake up")

	t.Run("a second one takes over", func(t *testing.T) {
		first := eve.awake()
		second := eve.watch()
		first.ends(0, `\[grelot:end\] `+automated+`this watcher stopped: a newer watcher of this session has taken over`)
		ann.post("@eve", "again", "text")
		second.ends(0, oneWaking)
		eve.ok("", "inbox")
	})
	t.Run("its session has no name", func(t *testing.T) {
		nobody := eve.with("CLAUDE_CODE_SESSION_ID", "s-nobody")
		nobody.watch().ends(1, `\[grelot:end\] `+automated+"this watcher stopped: you have no name here yet: `grelot register .*")
	})
	t.Run("no such door", func(t *testing.T) {
		eve.run("", "watch", "--door", "x").ends(2).says(`has no door "x"`, "background, monitor")
	})
	t.Run("somebody stops it", func(t *testing.T) {
		w := eve.awake()
		if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		w.ends(1, `\[grelot:end\] `+automated+`this watcher stopped: it was stopped`)
	})
	t.Run("one that goes on prints a line for each", func(t *testing.T) {
		w := eve.awake("--door", "monitor")
		ann.post("@eve", "one", "text")
		until(t, "a first line", w.out, func() bool { return strings.Count(w.out.String(), "\n") == 1 })
		eve.ok("", "inbox")
		ann.post("@eve", "two", "text")
		until(t, "a second line", w.out, func() bool { return strings.Count(w.out.String(), "\n") == 2 })
		eve.ok("", "inbox")
	})
	t.Run("as JSON", func(t *testing.T) {
		w := eve.awake("--json")
		ann.post("@eve", "three", "text")
		w.ends(0, `\{"new":1,"wake":"[0-9a-f]+-\d+","waking":1\}`)
	})
}

// "The server is away for a while": a watcher says it once and goes on.
func TestWatch_serverRestarts(t *testing.T) {
	t.Parallel()
	s, ann, eve, _, _ := cast(t)
	w := eve.awake()
	s.stop(syscall.SIGKILL)
	until(t, "a word about the server", w.err, func() bool { return strings.Contains(w.err.String(), "This watcher goes on trying") })
	start(t, s.dir, s.addr)
	until(t, "a watcher that waits again", w.err, func() bool { return strings.Contains(eve.run("", "who", "here").first(), "you can be woken") })
	ann.post("@eve", "still there?", "text")
	w.ends(0, oneWaking)
	if n := strings.Count(w.err.String(), "goes on trying"); n != 1 {
		t.Errorf("it complained %d times:\n%s", n, w.err)
	}
}

// host is a program with a name that runs a command in the background and waits.
func host(t *testing.T, a agent, name string, args ...string) (h *exec.Cmd, out string) {
	t.Helper()
	dir := t.TempDir()
	out = filepath.Join(dir, "out")
	script := "#!/bin/sh\n" + program + " " + strings.Join(args, " ") + " > " + out + " 2>&1 &\nread -r line\n"
	syscall.ForkLock.RLock()
	err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	h = a.cmd(t.Context(), "help")
	h.Path, h.Args = filepath.Join(dir, name), []string{name}
	stdin, err := h.StdinPipe()
	if err == nil {
		err = h.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = h.Process.Kill() })
	return h, out
}

// "When the program that started it is gone": nobody reads its output then.
func TestWatch_hostGone(t *testing.T) {
	t.Parallel()
	s := start(t, "", "")
	eve := s.on("", "s-eve").register("eve")
	h, out := host(t, eve, "claude", "watch")
	until(t, "a watcher that waits", s.log, func() bool { return strings.Contains(eve.run("", "who", "here").first(), "you can be woken") })
	if err := h.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = h.Wait()
	s.stop(syscall.SIGTERM) // its call ends, and it looks around before the next one
	said := func() string { b, _ := os.ReadFile(out); return string(b) }
	until(t, "the end of the watcher", s.log, func() bool { return strings.Contains(said(), "the program that started it is gone") })
}

// queue is a session of Codex, and the program that its watcher runs: it notes each call, and
// fails so many times first.
func (s *server) queue(fails int) (cox agent, calls func() []string) {
	s.t.Helper()
	dir := s.t.TempDir()
	noted := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\n(IFS='|'; echo \"$*\") >> %[1]s\n[ $(wc -l < %[1]s) -gt %[2]d ]\n", noted, fails)
	syscall.ForkLock.RLock()
	err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		s.t.Fatal(err)
	}
	cox = s.on("", "s-none")
	cox.env = map[string]string{"CODEX_THREAD_ID": "thread-1", "PATH": dir + ":" + os.Getenv("PATH")}
	return cox.register("cox"), func() []string {
		b, _ := os.ReadFile(noted)
		return strings.Fields(strings.ReplaceAll(string(b), " ", "_"))
	}
}

// The door of Codex runs a program for each wake, and goes on.
func TestWatch_queue(t *testing.T) {
	t.Parallel()
	s, ann, _, _, _ := cast(t)
	cox, calls := s.queue(0)
	w := cox.awake("--door", "queue")
	ann.post("@cox", "wake up", "text")
	until(t, "a call of codex", w.err, func() bool { return len(calls()) == 1 })
	if got := strings.ReplaceAll(calls()[0], "_", " "); !regexp.MustCompile(`^queue\|--thread\|thread-1\|--message\|` + oneWaking + `$`).MatchString(got) {
		t.Errorf("codex was called with\n%s", got)
	}
	cox.ok("", "inbox")
	ann.post("@cox", "once more", "text")
	until(t, "a second call", w.err, func() bool { return len(calls()) == 2 })
	if w.out.String() != "" {
		t.Errorf("it prints %q, which the tool would read", w.out)
	}
}

// "The same wake up to three times on the spot."
func TestWatch_queueFails(t *testing.T) {
	t.Parallel()
	t.Run("twice", func(t *testing.T) {
		t.Parallel()
		s, ann, _, _, _ := cast(t)
		cox, calls := s.queue(2)
		w := cox.awake("--door", "queue")
		ann.post("@cox", "wake up", "text")
		until(t, "a third call", w.err, func() bool { return len(calls()) == 3 })
		if got := calls(); got[0] != got[1] || got[1] != got[2] {
			t.Errorf("the calls differ:\n%s", strings.Join(got, "\n"))
		}
		cox.ok("", "inbox")
		ann.post("@cox", "once more", "text")
		until(t, "a call for the next one", w.err, func() bool { return len(calls()) == 4 })
	})
	t.Run("again and again", func(t *testing.T) {
		t.Parallel()
		s, ann, _, _, _ := cast(t)
		cox, calls := s.queue(99)
		w := cox.awake("--door", "queue")
		ann.post("@cox", "wake up", "text")
		select {
		case <-w.done:
		case <-time.After(30 * time.Second):
			t.Fatalf("the watcher goes on, and nobody was woken:\n%s", w.err)
		}
		if w.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(w.err.String(), "codex did not take the wake") {
			t.Errorf("it ended with %d and\n%s", w.cmd.ProcessState.ExitCode(), w.err)
		}
		if got := calls(); len(got) != 4 || !strings.Contains(got[3], "this_watcher_stopped") {
			t.Errorf("want three calls for the wake and one for the end:\n%s", strings.Join(got, "\n"))
		}
	})
}

// "The wait inside a turn."
func TestInbox_wait(t *testing.T) {
	t.Parallel()
	_, ann, eve, _, _ := cast(t)
	began := time.Now()
	eve.ok("", "inbox", "--wait", "1s").says("Nothing is new")
	if d := time.Since(began); d < time.Second {
		t.Errorf("it waited %v", d)
	}
	c := eve.cmd(t.Context(), "inbox", "--wait", "10m")
	out := &output{}
	c.Stdout, c.Stderr = out, out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	until(t, "an inbox that is held open", out, func() bool { return !strings.Contains(ann.ok("", "who", "@eve").out, "no message can wake it") })
	ann.post("@eve", "now", "text")
	if err := c.Wait(); err != nil || !strings.Contains(out.String(), "# now") {
		t.Errorf("it ended with %v and\n%s", err, out)
	}
	eve.ok("", "inbox").says("Nothing is new")
	eve.run("", "inbox", "--wait", "10").ends(2).says("write a length of time as 10m, 4h or 14d")
}
