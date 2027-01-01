package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/transport"
	"github.com/cplieger/grelot/internal/wire"
)

const (
	// The pauses of a watcher while nobody answers it.
	watchPause     = time.Second
	watchPauseMost = 30 * time.Second
	// hostRecheck is when a watcher looks again whether its host is really gone.
	hostRecheck = time.Second
	// execLasts is how long a program may take that a watcher runs for a wake.
	execLasts = 10 * time.Second
)

// execPauses are between the tries to hand over one wake.
var execPauses = []time.Duration{2 * time.Second, 5 * time.Second}

// watcher waits for the wakes of a session, and hands each to its agent through a door of the
// tool.
type watcher struct {
	*run
	api   *client.API
	door  *provider.Door
	wait  wire.Wait
	data  provider.Data
	pause time.Duration // the last one, 0 while the server answers
}

// watch is grelot watch: it waits until something is new that wakes, and ends with that on
// its output where the tool wakes its agent by the end of a command.
func (r *run) watch(ctx context.Context, args []string) error {
	fs := r.flags()
	name := fs.String("door", "", "")
	if _, err := r.parse(fs, args, 0); err != nil {
		return err
	}
	if r.helper != "" {
		return usagef("a helper has no inbox of its own: what is for it goes to its agent, whose watcher runs without --as")
	}
	if c, ok := r.Stdin.(io.Closer); ok {
		_ = c.Close() // a tool can wait for whoever holds it open
	}
	p, err := r.provider()
	if err != nil {
		return err
	}
	w := &watcher{run: r}
	if w.door, err = doorOf(p, *name); err != nil {
		return err
	}
	err = w.start(ctx, p)
	if _, over := errors.AsType[*exitError](err); over {
		return err
	}
	return w.broken(ctx, err)
}

func (w *watcher) start(ctx context.Context, p *provider.Provider) (err error) {
	if w.api, err = w.calls(); err != nil {
		return err
	}
	w.api.Once = true
	_, w.data.Session, _ = strings.Cut(w.session, ":")
	w.wait.StartedAt = w.Now().UTC()
	// Only its session starts such a watcher again. One with a hold is started by its tool.
	w.wait.Exits = w.door.Transport == provider.TransportExit && w.door.Hold == 0
	return w.goOn(ctx, w.orphaned(p))
}

// doorOf is the door of a tool with a name, or its first one.
func doorOf(p *provider.Provider, name string) (*provider.Door, error) {
	var known []string
	for i := range p.Doors {
		d := &p.Doors[i]
		if d.Transport == provider.TransportHTTP {
			continue
		}
		if name == "" || d.Name == name {
			return d, nil
		}
		known = append(known, d.Name)
	}
	if len(known) == 0 {
		return nil, usagef("%s has no way to be woken from outside: wait inside a turn with `grelot inbox --wait=10m`", p.Name)
	}
	return nil, usagef("%s has no door %q. It has %s", p.Name, name, strings.Join(known, ", "))
}

// orphaned reports whether the program is gone that started this watcher. Nobody reads what
// it prints then, and its session would count as one that can be woken.
func (w *watcher) orphaned(p *provider.Provider) func() bool {
	host := proctree.Host(w.tree(), p.Session.Process)
	if w.door.Transport == provider.TransportExec || len(host) == 0 {
		return func() bool { return false }
	}
	gone := func() bool { return !proctree.Running(w.Processes, &host[0]) }
	return func() bool {
		if !gone() {
			return false
		}
		time.Sleep(hostRecheck) // a look that failed for a moment is no proof
		return gone()
	}
}

// goOn waits again and again, until the watcher ends with an *exitError.
func (w *watcher) goOn(ctx context.Context, orphaned func() bool) error {
	var until time.Time // for a door that its tool opens again
	if w.door.Hold > 0 {
		until = w.Now().Add(w.door.Hold)
	}
	for !orphaned() {
		left := hold
		if !until.IsZero() {
			left = min(hold, until.Sub(w.Now()).Round(time.Millisecond))
		}
		if left <= 0 {
			return w.idle()
		}
		got, err := w.once(ctx, left)
		if err == nil {
			w.pause = 0
			err = w.wake(ctx, got)
		} else {
			err = w.wrong(ctx, err, until)
		}
		if err != nil {
			return err
		}
	}
	return w.end("the program that started it is gone", exitOK)
}

// wrong ends the watcher, or waits when the error can be gone the next time.
func (w *watcher) wrong(ctx context.Context, err error, until time.Time) error {
	if no, ok := errors.AsType[*client.RefusedError](err); ok && over[no.Code] {
		return w.end(w.words(no), w.exitOf(no.Code))
	}
	if ctx.Err() != nil || !passes(err) {
		return err
	}
	return w.rest(ctx, err, until)
}

// rest waits before the next try, longer each time. It says once what is wrong.
func (w *watcher) rest(ctx context.Context, err error, until time.Time) error {
	if w.pause == 0 {
		w.errs.say("grelot: %s. This watcher goes on trying", w.inWords(err))
	}
	w.pause = min(max(2*w.pause, watchPause), watchPauseMost)
	pause := w.pause
	if !until.IsZero() {
		pause = min(pause, max(until.Sub(w.Now()), 0))
	}
	return sleep(ctx, pause)
}

// over are the refusals that end a watcher for good.
var over = map[string]bool{codeReplaced: true, codePushed: true, codeEnded: true, codeNoName: true, codeTaken: true}

// exitOf is 0 when another watcher, the server or nobody goes on, and nothing is to be done.
func (w *watcher) exitOf(code string) int {
	if code == codeReplaced || code == codePushed || code == codeEnded {
		return 0
	}
	return w.door.EndExit
}

// passes reports an error that can be gone the next time.
func passes(err error) bool {
	if _, ok := errors.AsType[*client.UnreachableError](err); ok {
		return true
	}
	no, ok := errors.AsType[*client.RefusedError](err)
	return ok && (no.Status == http.StatusTooManyRequests || no.Status >= 500)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (w *watcher) once(ctx context.Context, long time.Duration) (got wire.Waited, err error) {
	w.wait.WaitMS = wire.HoldMS(max(long.Milliseconds(), 1))
	c := post("/api/events/wait", &w.wait)
	c.Timeout = long + holdMargin
	_, err = w.api.Do(ctx, c, &got)
	return got, err
}

// wake hands a wake to the agent, if there is one. A watcher that prints one line and exits
// ends with it.
func (w *watcher) wake(ctx context.Context, got wire.Waited) error {
	if got.Wake == "" {
		return nil
	}
	if w.unconfirmed() {
		return w.end("the server does not take what this program confirms, so what is new would wake you again and again: run grelot update", w.door.EndExit)
	}
	var s wire.Status
	if got.Status != nil {
		s = *got.Status
	}
	w.data.Wake, w.data.Line = got.Wake, transport.SignalLine(got.Wake, int(s.New), int(s.Waking))
	if w.door.Transport == provider.TransportExec {
		if err := w.queue(ctx); err != nil {
			return err
		}
		w.wait.Got = wire.Mark(got.Wake)
		return nil
	}
	text, err := w.door.RenderLine(&w.data)
	if err == nil {
		err = w.prints(text, map[string]any{"wake": got.Wake, "new": s.New, "waking": s.Waking})
	}
	if err == nil && w.door.Transport == provider.TransportExit {
		err = &exitError{exitOK}
	}
	w.wait.Got = wire.Mark(got.Wake)
	return err
}

func (w *watcher) idle() error {
	text, err := w.door.RenderIdle(&w.data)
	if err == nil {
		err = w.prints(text, map[string]any{})
	}
	if err != nil {
		return err
	}
	return &exitError{exitOK}
}

func (w *watcher) end(why string, code int) error {
	w.data.Line, w.data.Wake = transport.EndLine(why), ""
	if w.door.Transport == provider.TransportExec {
		if err := w.exec(context.Background()); err != nil {
			w.errs.say("grelot: %s", err)
		}
		return &exitError{code}
	}
	text, err := w.door.RenderEnd(&w.data)
	if err == nil {
		err = w.prints(text, map[string]any{codeEnded: why})
	}
	if err != nil {
		return err
	}
	return &exitError{code}
}

// broken ends a watcher that something has stopped: a signal, or an error that waiting again
// would not pass.
func (w *watcher) broken(ctx context.Context, err error) error {
	switch {
	case ctx.Err() == nil:
		code := w.fail(err)
		if ended, ok := errors.AsType[*exitError](w.end("an error ended it", max(code, w.door.EndExit))); ok {
			return ended
		}
		return &exitError{code}
	case w.door.Transport != provider.TransportExit: // whoever has stopped it reads no more
		return &exitError{exitFailed}
	case w.door.Hold > 0:
		return w.idle()
	}
	return w.end("it was stopped", w.door.EndExit)
}

func (w *watcher) prints(text string, facts map[string]any) error {
	if w.asJSON {
		if err := w.outJSON(facts); err != nil {
			return err
		}
	} else {
		w.out.text(text)
	}
	return w.out.lost()
}

// queue runs the program of a door until it has taken a wake, three times at most.
func (w *watcher) queue(ctx context.Context) error {
	for _, pause := range execPauses {
		err := w.exec(ctx)
		if err == nil || ctx.Err() != nil {
			return err
		}
		w.errs.say("grelot: %s. It is run again", err)
		if stopped := sleep(ctx, pause); stopped != nil {
			return stopped
		}
	}
	return w.exec(ctx)
}

// exec runs the program of a door, without a shell. What it prints goes nowhere: the output
// of a watcher can be what its tool reads.
func (w *watcher) exec(ctx context.Context) error {
	argv, err := w.door.RenderArgv(&w.data)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, execLasts)
	defer cancel()
	if err = exec.CommandContext(ctx, argv[0], argv[1:]...).Run(); err != nil { //nolint:gosec // the user's own file for the tool names it
		return fmt.Errorf("%s did not take the wake: %w", argv[0], err)
	}
	return nil
}
