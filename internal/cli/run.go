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
	release   func() // of the closed pipe that the inbox catches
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
	empty        string // the option that was given without a value
	said         bool   // and that others can read the key
}

func (r *run) config() (*client.Config, error) {
	if r.cfg != nil {
		return r.cfg, nil
	}
	cfg, err := client.LoadConfig(r.ConfigDir, r.Lookup)
	if err != nil {
		return nil, err
	}
	r.cfg = cfg
	r.warn(cfg)
	return cfg, nil
}

// settings are the config without its key, for what needs none.
func (r *run) settings() (*client.Config, error) {
	if r.cfg != nil {
		return r.cfg, nil
	}
	cfg, err := client.LoadSettings(r.ConfigDir)
	if err == nil {
		r.warn(cfg)
	}
	return cfg, err
}

// warn says once that others can read the key. A hook runs at every turn, and its output is the agent's to read.
func (r *run) warn(cfg *client.Config) {
	if w := cfg.Warning(); w != "" && r.command != cmdHook && !r.said {
		r.said = true
		r.errs.say("grelot: %s", w)
	}
}

func (r *run) marks() *hook.Marks { return hook.NewMarks(r.ConfigDir, r.Now) }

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
	cfg, err := r.settings()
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
		if parent := r.marks().Value(hook.MarkParent, r.session); r.helper != "" && parent != "" {
			r.session = parent
		}
		r.otherSession(cfg)
	}
	a, err := client.NewAPI(cfg, r.Lookup)
	if err != nil {
		return nil, err
	}
	a.Session, a.As, a.Once = r.session, r.helper, r.command == cmdHook
	r.api = a
	return a, nil
}

// otherSession says once to a session that was chosen with --provider that a command without it speaks as another one.
func (r *run) otherSession(cfg *client.Config) {
	if r.providerFlag == "" {
		return
	}
	bare, err := r.Providers.Detect(cfg.Provider, r.Lookup, proctree.Names(r.tree()))
	if (err != nil || bare.Name != r.prov.Name) && r.marks().First(markProvider, r.session) {
		r.errs.say("grelot: without --provider=%s a command in this shell speaks as another session, or as none. To leave it out, add \"provider\": %q to %s", r.prov.Name, r.prov.Name, client.ConfigFile(r.ConfigDir))
	}
}

func (r *run) ask(ctx context.Context, c *client.Call, out any) ([]byte, error) {
	a, err := r.calls()
	if err != nil {
		return nil, err
	}
	defer func() { r.learnt(a.Paths) }()
	return a.Do(ctx, c, out)
}

// learnt keeps where the server says that all repositories lie, for the commands after this one.
func (r *run) learnt(root string) {
	if root == "" || r.cfg == nil {
		return
	}
	m := r.marks()
	if at, _ := m.When(markPaths, r.cfg.Server); m.Value(markPaths, r.cfg.Server) != root || r.Now().Sub(at) >= hookedRefresh {
		m.SetTo(markPaths, r.cfg.Server, root)
	}
}

// root is where all repositories lie, as far as this program knows.
func (r *run) root() string {
	if cfg, err := r.settings(); err == nil {
		if root := r.marks().Value(markPaths, cfg.Server); protopath.IsCanonical(root) && root != "/" {
			return root
		}
	}
	return protopath.DefaultRoot
}

// newName is the command by which an agent takes a name.
func (r *run) newName() string {
	const with = "`grelot register <repository>-<what you do> --desc='<what you do>' --paths='/workspace/<repository>'`"
	return strings.Replace(with, protopath.DefaultRoot, r.root(), 1)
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
		parts = append(parts, count(n, "question")+map[bool]string{true: " waits", false: " wait"}[n == 1]+" for your answer: "+r.toRun("", "show", wordMine))
	}
	if again := r.cutPage(s); again != "" && r.command != cmdInbox { // that one prints it
		parts = append(parts, "your last inbox page was cut off: `"+again+"`")
	}
	door := r.watcher()
	switch {
	case s.IdleSince == nil:
		parts = append(parts, "you can be woken")
	case door != nil && door.Start != "":
		parts = append(parts, "no message can wake you since "+r.since(*s.IdleSince)+". Start your watcher: "+door.Start)
	default:
		parts = append(parts, "no message can wake you since "+r.since(*s.IdleSince)+". Wait for one with "+r.toRun("", cmdInbox, "--wait=10m"))
	}
	for _, a := range s.Asks {
		if a == wire.AskDescription {
			parts = append(parts, "is it still true what you say you do? "+r.toRun("", "set", "--desc='<what you do>'")+", or "+r.toRun("", "set", "--desc='no change'")+" if it is")
		}
		if a == wire.AskWork {
			parts = append(parts, "do your tasks still hold? "+r.toRun("", "show", wordMine)+" lists what you have had for a day or longer. Finish it, or give it on: "+r.toRun("", cmdGive, "<number>")+" leaves it to others")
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
	return fresh(s) + ": " + r.toRun("", cmdInbox)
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
	m := r.marks()
	if !m.Has(hook.MarkHostHooked, r.prov.Name) || m.Has(hook.MarkSessionHooked, r.session) || hook.OneShot(r.prov, r.Lookup, r.tree) {
		return ""
	}
	return r.prov.Hooks.LostFix
}

// paths names the paths of this machine. The first command on a machine asks the server where all repositories lie. One that
// says nothing of it is older than that.
func (r *run) paths(ctx context.Context) (*canon.Resolver, error) {
	if r.resolver == nil {
		cfg, err := r.config()
		if err != nil {
			return nil, err
		}
		if r.marks().Value(markPaths, cfg.Server) == "" {
			c := get("/api/version")
			c.Passive, c.Timeout = true, askRoot
			if _, err := r.ask(ctx, c, nil); err == nil && r.api.Paths == "" {
				r.learnt(protopath.DefaultRoot)
			}
		}
		r.resolver = canon.New(r.root(), cfg.Repos)
	}
	return r.resolver, nil
}
