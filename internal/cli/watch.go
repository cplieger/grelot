package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/transport"
)

// maxHold is how long one wait lasts, the server's most; a longer one is
// several requests.
var maxHold = 54 * time.Second

// waitMargin is how long past its hold a wait request may take to answer.
const waitMargin = 15 * time.Second

// hostRecheck is how long after its host process reads as gone a watcher
// looks again before it ends.
var hostRecheck = time.Second

// The watcher's backoff while the server cannot be reached or answers 5xx.
var (
	watchRetry    = time.Second
	watchRetryMax = 30 * time.Second
)

// watch is grelot watch: the layer 2 watcher on the standing wait. Its
// stdout belongs to the door, so it prints no status line, and its own
// lines go to stderr.
func (r *run) watch(ctx context.Context, args []string) error {
	args, argv, dashes := cutDashes(args)
	fs := flags(r.verb)
	doorName := fs.String("door", "", "")
	byHand := fs.String("transport", "", "")
	rest, err := parse(fs, args)
	switch {
	case err != nil:
		return err
	case len(rest) > 0:
		return usagef(r.verb, "unexpected %q: a command for the exec transport goes after --", rest[0])
	case *byHand == string(provider.TransportExec) || dashes:
		return usagef(r.verb, "a watcher that runs a program is set up by the user, in a provider file: --transport takes stdout or exit")
	case *byHand != "" && *doorName != "":
		return usagef(r.verb, "--door and --transport do not combine")
	}
	if c, ok := r.Stdin.(io.Closer); ok {
		_ = c.Close()
	}
	r.statusShown = true
	p, err := r.provider()
	if err != nil {
		return err
	}
	door, err := watchDoor(p, *doorName, *byHand, argv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(r.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	w, err := transport.NewWatch(door, r.Stdout, log)
	if err != nil {
		return err
	}
	ws := &watcher{door: door, w: w, log: log}
	data := &provider.Data{}
	return r.stopWatch(ctx, ws, data, r.startWatch(ctx, p, ws, data))
}

func (r *run) startWatch(ctx context.Context, p *provider.Provider, ws *watcher, data *provider.Data) error {
	api, err := r.client()
	if err != nil {
		return err
	}
	sid, err := p.SessionID(r.Lookup)
	if err != nil {
		return err
	}
	ws.api, data.Session = api, sid
	ws.orphaned = r.orphaned(ws.door, p)
	return ws.run(ctx, data)
}

// orphaned reports whether the host process that started this watcher has
// gone. Nobody then reads a stdout or exit door, and a watcher running on
// would show its session as listening. It is always false for an exec door,
// whose command needs no host, and where no host process is known.
func (r *run) orphaned(door *provider.Door, p *provider.Provider) func() bool {
	host := proctree.Host(r.tree(), p.Session.Process)
	if door.Transport == provider.TransportExec || len(host) == 0 {
		return func() bool { return false }
	}
	gone := func() bool { return !proctree.Running(r.Processes, &host[0]) }
	return func() bool {
		if !gone() {
			return false
		}
		// A look that failed for a moment is no proof.
		time.Sleep(hostRecheck)
		return gone()
	}
}

// The end reasons this client gives a watcher's end line, beside the
// server's: a host process that has gone, another version of the calls, a key
// the server does not take, a cancel
// such as a signal ending an exit door with no hold, and an error ending the
// run.
const (
	endUpgrade   = "upgrade"
	endOrphaned  = "orphaned"
	endRefused   = "refused"
	endCancelled = "cancelled"
	endError     = "error"
)

// stopWatch ends a watcher's run on err. A cancel ends an exit door with
// its idle output, or its end output when it has no hold, because its host
// reads the run's stdout as one result. A cancel adds nothing to a stdout
// door, whose host is the one that stopped it, so a trailing line is no
// delivery, nor to an exec door, which must not start its command after a
// cancel. Any other error ends every door with its end, endError, since
// waiting again would not pass it, and is then printed.
func (r *run) stopWatch(ctx context.Context, ws *watcher, data *provider.Data, err error) error {
	if _, ok := errors.AsType[*exitError](err); ok || err == nil {
		return err
	}
	cancelled := ctx.Err() != nil
	if cancelled && ws.door.Transport != provider.TransportExit {
		return err
	}
	var step transport.Step
	var stopErr error
	if cancelled && ws.door.Hold > 0 {
		step, stopErr = ws.w.Idle(ctx, data)
	} else {
		reason := endError
		if cancelled {
			reason = endCancelled
		}
		data.Line, data.Seq = transport.EndLine(reason), 0
		step, stopErr = ws.w.End(ctx, data)
	}
	if stopErr != nil {
		return joinedError{err, stopErr}
	}
	if !cancelled {
		r.fail(err)
	}
	return &exitError{code: step.Code}
}

// cutDashes splits args at the first --, answering what follows it and
// whether there was one.
func cutDashes(args []string) (before, after []string, found bool) {
	i := slices.Index(args, "--")
	if i < 0 {
		return args, nil, false
	}
	return args[:i], args[i+1:], true
}

// watchDoor is the door a watcher runs: one built by hand for --transport,
// the layer 2 door --door names, or the provider's first layer 2 door.
func watchDoor(p *provider.Provider, name, byHand string, argv []string) (*provider.Door, error) {
	if byHand != "" {
		d, err := provider.ByHand(provider.Transport(byHand), argv)
		if err != nil {
			return nil, usagef("watch", "%v", err)
		}
		return d, nil
	}
	var names []string
	for i := range p.Doors {
		d := &p.Doors[i]
		if name == "" || d.Name == name {
			return d, nil
		}
		names = append(names, d.Name)
	}
	if name == "" {
		return nil, usagef("watch", "provider %s has no watcher door: run one by hand with --transport stdout or exit", p.Name)
	}
	if len(names) == 0 {
		return nil, usagef("watch", "provider %s has no watcher door %q and no other: run one by hand with --transport", p.Name, name)
	}
	return nil, usagef("watch", "provider %s has no watcher door %q: its watcher doors are %s", p.Name, name, strings.Join(names, ", "))
}

// watcher is one grelot watch process.
type watcher struct {
	api  *client.API
	door *provider.Door
	w    *transport.Watch
	log  *slog.Logger
	// orphaned is run.orphaned, read before each wait.
	orphaned func() bool
}

// polled is what one poll came to: a nudge, an end reason (a 410's code,
// upgrade or orphaned), or neither when a door's hold lapsed.
type polled struct {
	nudge *client.Signal
	end   string
}

func (ws *watcher) run(ctx context.Context, data *provider.Data) error {
	for {
		var until time.Time
		if ws.door.Hold > 0 {
			until = time.Now().Add(ws.door.Hold)
		}
		got, err := ws.poll(ctx, until)
		if err != nil {
			return err
		}
		var step transport.Step
		switch {
		case got.nudge != nil:
			data.Line, data.Seq = transport.SignalLine(got.nudge.Newest, got.nudge.Count), got.nudge.Newest
			step, err = ws.w.Nudge(ctx, data)
		case got.end != "":
			data.Line, data.Seq = transport.EndLine(got.end), 0
			step, err = ws.w.End(ctx, data)
			if got.end == transport.EndReplaced {
				// Another watcher of the session runs on, so nothing failed.
				step.Code = 0
			}
		default:
			step, err = ws.w.Idle(ctx, data)
		}
		if err != nil {
			return err
		}
		if step.Exit {
			return &exitError{code: step.Code}
		}
	}
}

// poll takes standing waits until one answers a nudge or a 410, or until
// passes (never when zero). A server that cannot be reached or answers 5xx
// is tried again with backoff, with one WARN line per outage.
func (ws *watcher) poll(ctx context.Context, until time.Time) (polled, error) {
	backoff, failing := watchRetry, false
	for {
		if ws.orphaned() {
			return polled{end: endOrphaned}, nil
		}
		hold := holdUntil(until)
		if hold <= 0 {
			return polled{}, nil
		}
		got, done, err := ws.once(ctx, hold)
		switch {
		case done:
			return got, nil
		case err == nil:
			backoff, failing = watchRetry, false
			continue
		case ctx.Err() != nil:
			return polled{}, ctx.Err()
		case !transient(err):
			return polled{}, err
		}
		if !failing {
			failing = true
			ws.log.Warn("the server did not answer the wait; trying again", "error", err.Error())
		}
		pause := backoff
		if !until.IsZero() {
			pause = min(pause, max(time.Until(until), 0))
		}
		if err := sleep(ctx, pause); err != nil {
			return polled{}, err
		}
		backoff = min(backoff*2, watchRetryMax)
	}
}

// holdUntil is the next standing wait's hold: maxHold, cut to the time
// left before until when until is set.
func holdUntil(until time.Time) time.Duration {
	if until.IsZero() {
		return maxHold
	}
	return min(maxHold, time.Until(until).Round(time.Millisecond))
}

// ends are the refusals that end a watcher for good, with the reason its end
// line names.
var ends = map[string]string{
	client.Replaced: transport.EndReplaced, client.SessionOver: transport.EndEnded, client.NotRegistered: transport.EndNone, client.Asleep: transport.EndDormant, client.OtherVersion: endUpgrade, client.KeyRefused: endRefused,
}

// once sends one wait of at most hold. done is a signal or an end; neither,
// with no error, is a wait that passed with none.
func (ws *watcher) once(ctx context.Context, hold time.Duration) (got polled, done bool, err error) {
	seconds := max(1, int(hold.Round(time.Second)/time.Second))
	q := url.Values{"seconds": {strconv.Itoa(seconds)}}
	if ws.door.Transport == provider.TransportExit && ws.door.Hold == 0 {
		q.Set("leaves", "true") // a polled one comes back by itself
	}
	var n client.Signal
	_, err = ws.api.Do(ctx, &client.Request{
		Method: http.MethodPost, Path: "/api/box/wait", Query: q,
		Timeout: time.Duration(seconds)*time.Second + waitMargin, Once: true,
	}, &n)
	if ae, ok := errors.AsType[*client.APIError](err); ok && ends[ae.Code] != "" {
		return polled{end: ends[ae.Code]}, true, nil
	}
	if err != nil || n.Newest == 0 {
		return polled{}, false, err
	}
	return polled{nudge: &n}, true, nil
}

// transient reports whether err may pass if the request is sent again: no
// answer, a 429 or a 5xx.
func transient(err error) bool {
	if _, ok := errors.AsType[*client.UnreachableError](err); ok {
		return true
	}
	ae, ok := errors.AsType[*client.APIError](err)
	return ok && (ae.HTTP == http.StatusTooManyRequests || ae.HTTP >= 500)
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

// wait is grelot wait: it waits inside the turn until something new is meant
// to wake this agent, and prints it.
func (r *run) wait(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	timeout := fs.Duration("timeout", 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 || *timeout <= 0 {
		return usagef(r.verb, "say how long: grelot wait --timeout=10m")
	}
	api, err := r.client()
	if err != nil {
		return err
	}
	inTime, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	for inTime.Err() == nil {
		me, _, err := api.Me(inTime, url.Values{})
		switch {
		case err != nil && inTime.Err() == nil, ctx.Err() != nil:
			return errors.Join(err, ctx.Err())
		case err == nil && me.You.Wakes > 0:
			return r.showBox(ctx, 50)
		}
		_ = sleep(inTime, waitEvery)
	}
	fmt.Fprintln(r.Stdout, "grelot: nothing new in "+timeout.String())
	return nil
}

// waitEvery is how often wait looks. It does not take the server's wait,
// which would end the session's watcher.
var waitEvery = 5 * time.Second
