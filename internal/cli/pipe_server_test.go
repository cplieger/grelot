//go:build !windows

package cli

import (
	"testing"
	"time"
)

// pipeCatch records when a command catches SIGPIPE and when it releases it.
type pipeCatch struct {
	caught, released int
	stdoutAtCatch    int
	stderrAtRelease  int
}

func catchOn(a *agent) *pipeCatch {
	p := &pipeCatch{}
	a.env.CatchPipe = func() func() {
		p.caught++
		p.stdoutAtCatch = a.stdout.Len()
		return func() {
			p.released++
			p.stderrAtRelease = a.stderr.Len()
		}
	}
	return p
}

func TestRun_onlyInboxAndWaitCatchAClosedPipe(t *testing.T) {
	ts := newServer(t)
	ts.clock.run()
	defer func(d time.Duration) { maxHold = d }(maxHold)
	maxHold = 100 * time.Millisecond
	shell := withDelegate(t, ts)
	p := catchOn(shell)
	for _, args := range [][]string{{"--self", "who"}, {"help"}, {"--self", "me"}, {"as", "ant-dev/review", "who"}} {
		shell.must(args...)
	}
	if p.caught != 0 {
		t.Errorf("SIGPIPE was caught %d times by verbs other than inbox and wait, want 0", p.caught)
	}
	for _, args := range [][]string{
		{"--self", "inbox"},
		{"as", "ant-dev/review", "inbox"},
		{"--self", "wait", "--timeout=150ms"},
		{"as", "ant-dev/review", "wait", "--timeout=150ms"},
	} {
		*p = pipeCatch{}
		shell.must(args...)
		if p.caught != 1 || p.released != 1 {
			t.Errorf("%q caught SIGPIPE %d times and released it %d times, want once each", args, p.caught, p.released)
		}
		if p.stdoutAtCatch != 0 {
			t.Errorf("%q caught SIGPIPE after %d bytes of stdout, want before its status line", args, p.stdoutAtCatch)
		}
	}
}

func TestInbox_releasesTheClosedPipeAfterItsDiagnostic(t *testing.T) {
	ts := newServer(t)
	a, _ := registerAt(t, ts, "s-1", "ant-dev")
	b, _ := registerAt(t, ts, "s-2", "bee-dev")
	a.must("inbox")
	postLong(b, "@ant-dev")
	p := catchOn(a)
	cutRun(t, ts, a, &closedPipe{n: 400}, "grelot inbox", "inbox")
	if p.released != 1 || p.stderrAtRelease == 0 {
		t.Errorf("released %d times with %d bytes of stderr written, want once after the diagnostic", p.released, p.stderrAtRelease)
	}
}
