//go:build linux

package server

import (
	"context"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/transport"
)

const (
	// The wait before a tool is asked once more, when it says nothing and within what it can say.
	askLater, askSoonest, askLatest = 15 * time.Second, 5 * time.Second, time.Minute
	// stays is how often the store hears that an agent can still be woken by its tool, or its name would end.
	stays = 10 * time.Minute
	// Why a connection sends nothing: its file is not there, or leads to another server than the one that it was saved for.
	noFile, otherServer = "no_file", "other_server"

	ofConnection          = "connection"
	condConnectionRefused = "connection_key_refused"
	condConnectionFailing = "connection_failing"

	refusedKeys sealed.Label = "grelot refused keys of connections"
)

// tools are the connections that are at work.
type tools struct {
	changed chan struct{} // somebody has come, or a connection is another one
	all     map[int64]*tool
	mu      sync.Mutex
}

// look has the server look soon whom it has to wake.
func (t *tools) look() {
	select {
	case t.changed <- struct{}{}:
	default:
	}
}

// drop lets a connection begin anew, as after a test that went well.
func (t *tools) drop(id int64) {
	t.mu.Lock()
	if one := t.all[id]; one != nil {
		one.end()
		delete(t.all, id)
	}
	t.mu.Unlock()
	t.look()
}

func (t *tools) get(id int64) *tool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.all[id]
}

// tool is one of them.
type tool struct {
	template webhook.Template
	values   webhook.Values
	gate     *callgate.Gate
	key      *callgate.Binding
	end      context.CancelFunc
	serves   map[served]context.CancelFunc
	troubles map[store.Session]webhook.Result // why it takes nothing for a session
	c        store.Connection
	why      string     // it sends nothing, empty when it does
	silent   silence    // that of the last try without an answer
	mu       sync.Mutex // of troubles and silent
	shut     bool       // nobody can open what it keeps
}

// silence holds back every other try for a while, so that one tool that hangs does not keep each agent waiting for its turn.
type silence struct {
	until time.Time
	r     webhook.Result
}

// errNotDue ends a try that has sent nothing.
var errNotDue = errors.New("nothing is due any more")

type served struct {
	on    store.Session
	agent int64
}

// relay wakes the agents whose tool can be called, each by a goroutine of its own, until ctx ends.
func (s *Server) relay(ctx context.Context) {
	var all sync.WaitGroup
	defer all.Wait()
	for {
		if err := s.serve(ctx, &all); err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "connections.read.failed", "error_type", errorType(err))
		}
		t := time.NewTimer(s.beat)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.tools.changed:
		case <-t.C:
		}
		t.Stop()
	}
}

// serve has every connection serve those that it should now.
func (s *Server) serve(ctx context.Context, all *sync.WaitGroup) error {
	connections, err := s.store.Connections(ctx)
	if err != nil {
		return err
	}
	templates := s.templates.load(ctx)
	s.tools.mu.Lock()
	defer s.tools.mu.Unlock()
	s.tools.clear(connections, templates)
	var errs []error
	for i := range connections {
		c := &connections[i]
		if !c.Active || c.Again() {
			continue
		}
		t := s.tools.all[c.ID]
		if t == nil {
			if t, err = s.toolOf(ctx, c, templates); err != nil {
				errs = append(errs, err)
				continue
			}
			s.tools.all[c.ID] = t
		}
		if t.why == "" && !t.shut {
			errs = append(errs, s.serveBy(ctx, t, all))
		}
	}
	return errors.Join(errs...)
}

// clear ends those that are another one now, or gone.
func (t *tools) clear(connections []store.Connection, templates *webhook.Templates) {
	for id, one := range t.all {
		i := slices.IndexFunc(connections, func(c store.Connection) bool { return c.ID == id })
		if now, _ := templates.Get(one.c.Template); i < 0 || connections[i].Revision != one.c.Revision || !reflect.DeepEqual(now, one.template) {
			one.end()
			delete(t.all, id)
		}
	}
}

// toolOf sets a connection to work. Where it can send nothing, it only says so.
func (s *Server) toolOf(ctx context.Context, c *store.Connection, from *webhook.Templates) (*tool, error) {
	t := &tool{c: *c, serves: map[served]context.CancelFunc{}, troubles: map[store.Session]webhook.Result{}}
	t.end = func() {
		for _, end := range t.serves {
			end()
		}
	}
	t.template, _ = from.Get(c.Template)
	secrets, err := c.Open(s.secrets)
	if t.shut = err != nil; t.shut {
		return t, nil //nolint:nilerr // another start or another save helps, and a condition says so
	}
	t.values = webhook.Values{}
	for id, v := range c.Shown {
		t.values[id] = masked.NewSecret(v)
	}
	var key strings.Builder
	for _, id := range c.Secrets {
		t.values[id] = secrets[id]
		key.WriteString(id + "\n" + secrets[id].Reveal() + "\n")
	}
	switch {
	case t.template.ID == "":
		t.why = noFile
	case serverOf(&t.template, forSession(&t.template, t.values, anySession)) != c.Server: // somebody has changed the file
		t.why = otherServer
	}
	if t.gate, err = callgate.New(callgate.Config{
		Service: ofConnection, Classify: ofKey, Disables: &refusals{s, c.ID}, Logger: s.log.With(ofConnection, c.Name),
	}); err == nil {
		t.key = t.gate.Bind(ctx, masked.NewSecret(key.String()))
	}
	return t, err
}

// ofKey is what an answer says of the key. All else is for the session alone.
func ofKey(err error) callgate.Answer {
	if e, is := errors.AsType[*webhook.Error](err); is && e.Reason == webhook.ReasonForbidden {
		return callgate.Answer{Kind: callgate.Refused, Status: e.Status}
	}
	return callgate.Answer{Kind: callgate.OK}
}

// serveBy begins with who has come, and ends with who has gone.
func (s *Server) serveBy(ctx context.Context, t *tool, all *sync.WaitGroup) error {
	there, err := s.store.Served(ctx, t.c.Tool, t.c.MachineID)
	if err != nil {
		return err
	}
	now := map[served]bool{}
	for _, a := range there {
		who := served{a.On, a.Agent}
		if now[who] = true; t.serves[who] != nil {
			continue
		}
		within, end := context.WithCancel(ctx)
		t.serves[who] = end
		p := s.sessions.pushes(who.on, who.agent)
		all.Go(func() {
			defer end()
			defer p.close()
			s.wakes(within, t, p, who.agent)
		})
	}
	for who, end := range t.serves {
		if !now[who] {
			end()
			delete(t.serves, who)
		}
	}
	return nil
}

// wakes gives an agent its wakes by its tool until ctx ends, or somebody else has the session.
func (s *Server) wakes(ctx context.Context, t *tool, p *pushed, agent int64) {
	defer t.well(p.on)
	s.resumes(ctx, p.wait)
	var heard time.Time // when the store was told last that the agent can be woken
	for {
		n := p.next()
		now := s.now()
		switch {
		case n.over:
			return
		case !n.off && t.key.State().Code == callgate.StateCredentialDisabled: // known before anything is due
			s.lost(ctx, t, p, agent, time.Time{}, true, &webhook.Result{Reason: webhook.ReasonForbidden})
			continue
		case n.lost:
			heard = time.Time{}
		case now.Sub(heard) >= stays:
			t.well(p.on)
			_, err := s.store.Reachable(ctx, p.on)
			s.noted(ctx, err)
			if err == nil {
				heard = now
			}
		}
		if n.at.IsZero() {
			if s.push(ctx, t, p, agent) {
				continue
			}
			n.at = now.Add(stays)
		}
		if !s.sleep(ctx, n.changed, n.at, now.Add(stays)) && ctx.Err() != nil {
			return
		}
	}
}

// push hands the wake that is due to the tool, and says whether there was one. It can wait for others of the same tool, so what is due is
// read once it is its turn.
func (s *Server) push(ctx context.Context, t *tool, p *pushed, agent int64) bool {
	if is, err := s.store.Wakes(ctx, p.on, p.missed()); err == nil && !is {
		return false
	} else if err != nil {
		s.noted(ctx, err)
		p.fails(s.now().Add(askLater), false)
		return true
	}
	var wake store.Wake
	var r webhook.Result
	err := t.key.Call(ctx, callgate.Background, func(ctx context.Context) error {
		if n := p.next(); n.over || !n.at.IsZero() {
			return errNotDue
		}
		if is := t.silence(); s.now().Before(is.until) {
			s.lost(ctx, t, p, agent, is.until, false, &is.r)
			return errNotDue
		}
		m, err := s.due(ctx, p, agent, &wake)
		if err != nil {
			return err
		}
		values := forSession(&t.template, t.values, p.on.ID)
		r = s.sender.Send(ctx, &t.template, values, m, reachOf(&t.template, values))
		t.hears(ctx, &r, s.now().Add(askLater)) // before the slot is free, or the next one waits as long for the same silence
		return r.Err
	})
	switch {
	case errors.Is(err, errNotDue), ctx.Err() != nil && err != nil: // the next start of the server gives it once more
		return true
	case r.Outcome != 0:
		s.numbers.pushes.Inc(r.Outcome.String())
	}
	if err != nil {
		s.declined(ctx, t, p, agent, &r, err)
		return true
	}
	again := p.took(wake) > 1
	t.well(p.on)
	s.noted(ctx, s.store.Took(ctx, p.on, wake))
	_, err = s.store.Reachable(ctx, p.on)
	s.noted(ctx, err)
	s.nudged(ctx, p.on, viaPush, again)
	return true
}

// due takes the wake that goes out now, and writes its line.
func (s *Server) due(ctx context.Context, p *pushed, agent int64, wake *store.Wake) (m webhook.Message, err error) {
	*wake, err = s.store.Wake(ctx, p.on, p.missed())
	if err == nil && wake.Number == 0 {
		return m, errNotDue
	}
	var st store.Standing
	if err == nil {
		st, err = s.store.Standing(ctx, agent, false)
	}
	can := p.tries(*wake)
	if err != nil {
		s.noted(ctx, err)
		p.fails(s.now().Add(askLater), false)
	}
	if err != nil || !can {
		return m, errNotDue
	}
	return webhook.Message{
		Text: transport.SignalLine(wakeOf(*wake), st.New.Waking+st.New.Quiet, st.New.Waking), App: app,
		ID: strconv.FormatInt(agent, 10) + "-" + wakeOf(*wake), // the same for each try, so that the tool can leave a repeat out
	}, nil
}

// declined decides what comes after a wake that the tool did not take. A refused key is for all its sessions, and the rest for this one.
func (s *Server) declined(ctx context.Context, t *tool, p *pushed, agent int64, r *webhook.Result, err error) {
	now := s.now()
	retry, lost := time.Time{}, true
	_, held := errors.AsType[*callgate.RefusedError](err)
	switch {
	case held || r.Reason == webhook.ReasonForbidden:
		r.Reason = webhook.ReasonForbidden
		if st := t.key.State(); st.Code != callgate.StateCredentialDisabled {
			retry = later(st.Until, now.Add(askLater))
		}
	case r.Outcome == webhook.Again:
		wait := askLater
		if r.After > 0 {
			wait = min(max(r.After, askSoonest), askLatest)
		}
		retry, lost = now.Add(wait), false
	}
	s.lost(ctx, t, p, agent, retry, lost, r)
}

// lost notes that a wake did not go out by the tool, as [pushed.fails] has it, and says so once the agent needs a watcher.
func (s *Server) lost(ctx context.Context, t *tool, p *pushed, agent int64, retry time.Time, lost bool, r *webhook.Result) {
	if !p.fails(retry, lost) {
		return
	}
	if r.Reason != webhook.ReasonForbidden && r.Reason != webhook.ReasonNotFound {
		t.ill(p.on, r)
	}
	st, _ := s.store.Standing(ctx, agent, false) // without it the line has no name
	s.log.InfoContext(ctx, "connections.agent.lost", "connection", t.c.Name, "agent", st.Name, "reason", r.Reason.String(), "cause", r.Cause, "status", r.Status)
}

// hears notes whether the tool gives answers. A try that ended since its agent has left says nothing about that.
func (t *tool) hears(ctx context.Context, r *webhook.Result, until time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case r.Err == nil:
		t.silent = silence{}
	case ctx.Err() == nil && r.Outcome == webhook.Again && r.Status == 0:
		t.silent = silence{until, *r}
	}
}

func (t *tool) silence() silence {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.silent
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (t *tool) ill(on store.Session, r *webhook.Result) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.troubles[on] = *r
}

func (t *tool) well(on store.Session) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.troubles, on)
}

// conditions are what is wrong with a connection that is at work.
func (t *tool) conditions() (all []health.Condition) {
	if t.shut {
		return []health.Condition{condition(condConnectionKey)}
	}
	if t.why != "" {
		c := condition(condConnectionFailing)
		c.Facts.SetText(labelReason, health.Text(t.why))
		return []health.Condition{c}
	}
	if st := t.key.State(); st.Health != callgate.HealthOK {
		c := condition(condConnectionRefused)
		c.Facts.SetText(labelState, health.Text(st.Code))
		c.Facts.SetText("status", health.Text(strconv.Itoa(st.Status)))
		all = append(all, c)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, r := range t.troubles { // one tells of all, since the tool is the same
		c := condition(condConnectionFailing)
		c.Facts.SetText(labelReason, health.Text(r.Reason.String()))
		return append(all, c)
	}
	return all
}

// refusals keep beside a connection that its key was refused for good.
type refusals struct {
	s  *Server
	id int64
}

// Disables is the one that there is.
func (r *refusals) Disables(ctx context.Context, _ string) ([]callgate.Record, error) {
	c, err := r.s.store.Connection(ctx, r.id)
	if err != nil || c.RefusedKey() == "" {
		return nil, err
	}
	return []callgate.Record{{At: c.Off, Fingerprint: c.RefusedKey(), Reason: callgate.DisableRepeated, Status: c.Status}}, nil
}

// PutDisable keeps it.
func (r *refusals) PutDisable(ctx context.Context, _ string, is callgate.Record) error {
	return r.s.store.RefuseKey(ctx, r.id, is.Fingerprint, is.At, is.Status)
}

// DeleteDisable lets the key go again.
func (r *refusals) DeleteDisable(ctx context.Context, _, _ string) error {
	return r.s.store.RefuseKey(ctx, r.id, "", time.Time{}, 0)
}

// Hash marks a key, so that nobody can try which one it was.
func (r *refusals) Hash(_ context.Context, key masked.Secret) (string, error) {
	id, tag, err := r.s.secrets.MAC(refusedKeys, []byte(key.Reveal()))
	return hex.EncodeToString(tag) + "." + id, err
}

// Verify says whether a mark is of a key.
func (r *refusals) Verify(_ context.Context, mark string, key masked.Secret) (bool, error) {
	text, id, _ := strings.Cut(mark, ".")
	tag, err := hex.DecodeString(text)
	if err != nil {
		return false, nil //nolint:nilerr // no mark of ours is of no key
	}
	if _, err = r.s.secrets.VerifyMAC(refusedKeys, []byte(key.Reveal()), id, tag); err != nil {
		return false, nil //nolint:nilerr // it is of another key, or its own is no longer there
	}
	return true, nil
}
