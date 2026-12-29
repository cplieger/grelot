package cli

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/cplieger/grelot/internal/canon"
	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/wire"
)

// run is one command. What it reads of its surroundings it reads once, when it needs it.
type run struct {
	*Env
	out, errs *printer
	command   string
	asJSON    bool
	helper    string // for whom it speaks, without its agent
	// asked is what the caller has named, for the words of a refusal.
	asked asked

	providerFlag string
	session      string // set by a hook, which knows it from elsewhere
	cfg          *client.Config
	prov         *provider.Provider
	api          *client.API
	resolver     *canon.Resolver
	ancestors    []proctree.Process
	readTree     bool
	self         string // the name of the agent that calls, once an answer has said it
	stood        bool   // the status line is out
	warned       bool   // it is said what the words of others are
}

func (r *run) config() (*client.Config, error) {
	if r.cfg != nil {
		return r.cfg, nil
	}
	cfg, err := client.LoadConfig(r.ConfigDir, r.Lookup, r.Hostname)
	if err != nil {
		return nil, err
	}
	r.cfg = cfg
	// A hook runs at every turn, and its output is the agent's to read.
	if w := cfg.Warning(); w != "" && r.command != cmdHook {
		r.errs.say("grelot: %s", w)
	}
	return cfg, nil
}

func (r *run) tree() []proctree.Process {
	if !r.readTree {
		r.readTree = true
		r.ancestors = proctree.Ancestors(r.Processes, r.PID)
	}
	return r.ancestors
}

func (r *run) provider() (*provider.Provider, error) {
	if r.prov != nil {
		return r.prov, nil
	}
	cfg, err := r.config()
	if err == nil {
		r.prov, err = r.Providers.Detect(cmp.Or(r.providerFlag, cfg.Provider), r.Lookup, proctree.Names(r.tree()))
	}
	return r.prov, err
}

// calls is the API for the session that the command runs in.
func (r *run) calls() (*client.API, error) {
	if r.api != nil {
		return r.api, nil
	}
	cfg, err := r.config()
	if err != nil {
		return nil, err
	}
	if r.session == "" {
		var p *provider.Provider
		if p, err = r.provider(); err != nil {
			return nil, err
		}
		if r.session, err = p.SessionID(r.Lookup); err != nil {
			return nil, err
		}
		r.session = p.Name + ":" + r.session
		// A helper with a session of its own speaks for the agent that started it.
		if parent := hook.NewMarks(r.ConfigDir, r.Now).Value(hook.MarkParent, r.session); r.helper != "" && parent != "" {
			r.session = parent
		}
	}
	a, err := client.NewAPI(cfg, r.Lookup)
	if err != nil {
		return nil, err
	}
	a.Session, a.As, a.Once = r.session, r.helper, r.command == cmdHook
	r.api = a
	return a, nil
}

func (r *run) ask(ctx context.Context, c *client.Call, out any) ([]byte, error) {
	a, err := r.calls()
	if err != nil {
		return nil, err
	}
	return a.Do(ctx, c, out)
}

// answer makes the call of the command, and begins with how the agent stands. Where JSON is
// wanted, the answer as it came is all, and an *exitError ends the command.
func (r *run) answer(ctx context.Context, c *client.Call, out interface{ Stands() *wire.Status }) error {
	body, err := r.ask(ctx, c, out)
	if err != nil {
		return err
	}
	if r.asJSON {
		r.out.json(body)
		return cmp.Or(r.out.lost(), error(&exitError{exitOK}))
	}
	r.status(out.Stands())
	return nil
}

func get(path string, query ...string) *client.Call {
	q := url.Values{}
	for i := 0; i+1 < len(query); i += 2 {
		if query[i+1] != "" {
			q.Set(query[i], query[i+1])
		}
	}
	return &client.Call{Method: http.MethodGet, Path: path, Query: q}
}

func post(path string, body any) *client.Call {
	return &client.Call{Method: http.MethodPost, Path: path, Body: body}
}

// save is a call that changes an item in the state that its tag names. When its line breaks it is
// sent once more by itself.
func save(id int64, tag string, body any) *client.Call {
	return &client.Call{Method: http.MethodPut, Path: itemPath(id), Body: body, IfMatch: tag, Timeout: makeTime}
}

func itemPath(id int64) string { return fmt.Sprintf("/api/items/%d", id) }

// status prints the line that every answer begins with: who one is, what is new, whether
// one can be woken, and what is asked.
func (r *run) status(s *wire.Status) {
	if s == nil || r.stood {
		return
	}
	r.stood, r.self = true, myself(s)
	r.out.say("%s", r.stands(s))
}

func (r *run) stands(s *wire.Status) string {
	parts := []string{"grelot: @" + s.Name, r.isNew(s)}
	if strings.Contains(s.Name, "/") { // what comes, and the watcher, are its agent's
		return strings.Join(parts, " · ")
	}
	if n := int(s.Questions); n > 0 {
		parts = append(parts, count(n, "question")+map[bool]string{true: " waits", false: " wait"}[n == 1]+" for your answer: `grelot show mine`")
	}
	door := r.watcher()
	switch {
	case s.IdleSince == nil:
		parts = append(parts, "you can be woken")
	case door != nil && door.Start != "":
		parts = append(parts, "no message can wake you since "+r.since(*s.IdleSince)+". Start your watcher: "+door.Start)
	default:
		parts = append(parts, "no message can wake you since "+r.since(*s.IdleSince)+". Wait for one with `grelot inbox --wait=10m`")
	}
	for _, a := range s.Asks {
		if a == wire.AskDescription {
			parts = append(parts, "is it still true what you say you do? `grelot set --desc='<what you do>'`, or `grelot set --desc='no change'` if it is")
		}
		if a == wire.AskWork {
			parts = append(parts, "do your tasks still hold? `grelot show mine` lists what you have had for a day or longer. Finish it, or give it on: `grelot give <number>` leaves it to others")
		}
	}
	if fix := r.hooksLost(); fix != "" {
		parts = append(parts, "grelot's hooks did not run in this session. Ask the user to "+fix)
	}
	return strings.Join(parts, " · ")
}

func (r *run) isNew(s *wire.Status) string {
	switch {
	case s.New == 0:
		return "nothing new"
	case r.command == cmdInbox:
		return fresh(s)
	}
	return fresh(s) + ": `grelot inbox`"
}

func fresh(s *wire.Status) string {
	text := fmt.Sprintf("%d new", s.New)
	switch s.Waking {
	case 0:
		return text
	case 1:
		return text + ", 1 of them wakes you"
	}
	return fmt.Sprintf("%s, %d of them wake you", text, s.Waking)
}

// watcher is the first way in which this tool can be woken from outside, nil without one.
func (r *run) watcher() *provider.Door {
	if r.prov == nil {
		return nil
	}
	d, _ := doorOf(r.prov, "")
	return d
}

// hooksLost is what the user has to do when a tool runs grelot's hooks no longer, "" while
// there is no sign of that: they ran on this machine, and never in this session.
func (r *run) hooksLost() string {
	if r.prov == nil || r.prov.Hooks.LostFix == "" || r.command == cmdHook {
		return ""
	}
	m := hook.NewMarks(r.ConfigDir, r.Now)
	if !m.Has(hook.MarkHostHooked, r.prov.Name) || m.Has(hook.MarkSessionHooked, r.session) || hook.OneShot(r.prov, r.Lookup, r.tree) {
		return ""
	}
	return r.prov.Hooks.LostFix
}

func (r *run) paths() (*canon.Resolver, error) {
	if r.resolver == nil {
		cfg, err := r.config()
		if err != nil {
			return nil, err
		}
		r.resolver = canon.New(protopath.DefaultRoot, cfg.Repos)
	}
	return r.resolver, nil
}
