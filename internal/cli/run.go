package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cplieger/grelot/v2/internal/canon"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/hook"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/protopath"
	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/where"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// run is one command's state. Each piece is read once, when first needed,
// so a command pays only for what it uses.
type run struct {
	*Env
	cfg      *client.Config
	prov     *provider.Provider
	api      *client.API
	resolver *canon.Resolver
	place    *wire.Where
	released func()
	// again is inbox's or wait's command as parsed, which a page it could
	// not write whole asks to run again: a wider read could ack more.
	again        string
	verb         string
	providerFlag string
	// handle is the delegate a grelot as command acts as.
	handle string
	// hookSession is the session a hook acts as, set when it runs.
	hookSession string
	root        string
	ancestors   []proctree.Process
	readTree    bool
	self        bool
	// jsonOut prints the raw rows a command read, set by its --json.
	jsonOut     bool
	statusShown bool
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
	// A hook's output streams are its provider's, so only a command warns.
	if w := cfg.PinExpiry(r.now()); w != "" && r.verb != verbHook {
		fmt.Fprintln(r.Stderr, w)
	}
	return cfg, nil
}

// printJSON prints v, the raw rows a command read, as indented JSON.
func (r *run) printJSON(v any) error {
	e := json.NewEncoder(r.Stdout)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func (r *run) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *run) tree() []proctree.Process {
	if !r.readTree {
		r.readTree = true
		if r.Processes != nil {
			r.ancestors = proctree.Ancestors(r.Processes, r.PID)
		}
	}
	return r.ancestors
}

func (r *run) provider() (*provider.Provider, error) {
	if r.prov != nil {
		return r.prov, nil
	}
	cfg, err := r.config()
	if err != nil {
		return nil, err
	}
	p, err := client.Choose(r.Providers, r.providerFlag, cfg, client.Shell{Lookup: r.Lookup, Ancestors: proctree.Names(r.tree())})
	if err != nil {
		return nil, err
	}
	r.prov = p
	return p, nil
}

// client is the API for this command. An identity command needs the
// session; any other sends it when the shell has one.
func (r *run) client(identity bool) (*client.API, error) {
	if r.api != nil {
		return r.api, nil
	}
	cfg, err := r.config()
	if err != nil {
		return nil, err
	}
	newAPI := client.NewAPI
	if r.verb == verbHook {
		newAPI = client.NewOnceAPI
	}
	a, err := newAPI(cfg, r.Version, r.ConfigDir, r.Lookup)
	if err != nil {
		return nil, err
	}
	session, err := r.session()
	if err != nil && identity {
		return nil, err
	}
	a.Session, a.Self, a.As = session, r.self, r.handle
	r.api = a
	return a, nil
}

func (r *run) session() (string, error) {
	if r.hookSession != "" {
		return r.hookSession, nil
	}
	p, err := r.provider()
	if err != nil {
		return "", err
	}
	return client.Session(p, r.Lookup)
}

// call sends req, an identity request, as this command's answer and
// prints its status line.
func (r *run) call(ctx context.Context, req *client.Request, out any) error {
	a, err := r.client(true)
	if err != nil {
		return err
	}
	resp, err := a.Do(ctx, r.bounded(req), out)
	if err != nil {
		return err
	}
	r.printStatus(resp.Status)
	return nil
}

func (r *run) bounded(req *client.Request) *client.Request {
	if req.Timeout == 0 {
		req.Timeout = r.Timeout
	}
	return req
}

// peek sends req before the command's answer, printing nothing.
func (r *run) peek(ctx context.Context, req *client.Request, out any) error {
	a, err := r.client(true)
	if err != nil {
		return err
	}
	_, err = a.Do(ctx, r.bounded(req), out)
	return err
}

// statusLine is the line printed before an answer whose Grelot-Status is
// server.
func (r *run) statusLine(server string) string {
	s := client.Status{
		Server: server, Client: r.Version,
		ServerVersion: client.LoadFacts(r.ConfigDir).Version, Invalid: client.Invalid(r.Providers),
	}
	if r.prov != nil {
		s.Start = client.FirstStart(r.prov)
		s.HooksLost = r.hooksLost()
	}
	return s.Line()
}

// inboxCommand is the inbox that reads the identity this command read, with
// the --provider it was given.
func (r *run) inboxCommand() string { return r.command("inbox", r.self) }

// command is grelot verb with the --provider this command was given, then
// as <handle>, or --self when self. A digit-leading word is joined or
// quoted: a PowerShell command check refuses it bare (parsesafe_test.go).
func (r *run) command(verb string, self bool) string {
	cmd := "grelot"
	if r.providerFlag != "" {
		cmd += " --provider"
		if digitLeading(r.providerFlag) {
			cmd += "="
		} else {
			cmd += " "
		}
		cmd += r.providerFlag
	}
	switch {
	case r.handle != "" && digitLeading(r.handle):
		return cmd + " as '" + r.handle + "' " + verb
	case r.handle != "":
		return cmd + " as " + r.handle + " " + verb
	case self:
		return cmd + " --self " + verb
	}
	return cmd + " " + verb
}

func digitLeading(w string) bool { return w != "" && w[0] >= '0' && w[0] <= '9' }

// catchPipe turns a closed stdout or stderr into a write error until the
// command's diagnostic is printed, so inbox and wait can leave a page they
// could not print unread and say so. Other verbs keep the platform default.
// r.released ends it.
func (r *run) catchPipe() {
	if r.CatchPipe != nil && r.released == nil {
		r.released = r.CatchPipe()
	}
}

func (r *run) releasePipe() {
	if r.released != nil {
		r.released()
	}
}

// trackOutput sends this command's stdout through a firstErr from here on,
// so a write it loses fails the command; it answers that firstErr.
func (r *run) trackOutput() *firstErr {
	w := &firstErr{w: r.Stdout}
	env := *r.Env
	env.Stdout = w
	r.Env = &env
	return w
}

// hooksLost is the provider's fix for hooks it stopped running, for a
// session's own command when this session's hooks never ran on a machine
// where the host's did; "" otherwise. A delegate (grelot as) acts for an
// identity another session's hooks serve, and a one-shot run needs none.
func (r *run) hooksLost() string {
	fix := r.prov.Hooks.LostFix
	if fix == "" || r.handle != "" || r.api == nil || r.api.Session == "" {
		return ""
	}
	m := hook.ReadMarks(r.ConfigDir, r.now)
	if !m.Has(hook.MarkHostHooked, r.prov.Name) || m.Has(hook.MarkSessionHooked, r.api.Session) || hook.OneShot(r.prov, r.Lookup, r.tree) {
		return ""
	}
	return fix
}

func (r *run) printStatus(server string) {
	if r.statusShown {
		return
	}
	r.statusShown = true
	if line := r.statusLine(server); line != "" {
		fmt.Fprintln(r.Stdout, line)
	}
}

func (r *run) paths() (*canon.Resolver, error) {
	if r.resolver != nil {
		return r.resolver, nil
	}
	cfg, err := r.config()
	if err != nil {
		return nil, err
	}
	r.root = protopath.DefaultRoot
	r.resolver = canon.New(r.root, cfg.Repos, canon.NewClones(r.ConfigDir))
	return r.resolver, nil
}

// machineAndEnvironment are this process's machine and environment ids,
// read once.
func (r *run) machineAndEnvironment(ctx context.Context) wire.Where {
	if r.place == nil {
		w := wire.Where{Environment: wire.PlaceHash(where.Environment(ctx, where.EnvironmentFile(r.ConfigDir), r.InContainer()))}
		w.Machine = wire.MachineID(r.Machine(ctx))
		r.place = &w
	}
	return *r.place
}
