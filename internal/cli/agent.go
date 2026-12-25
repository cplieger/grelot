package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/proctree"
	"github.com/cplieger/grelot/internal/protopath"
)

const (
	agentPath = "/api/agent"
	pathParam = "path"
)

// defaultLease is how long a name lasts when nobody says.
const defaultLease = 24 * time.Hour

type profile struct {
	Name     string   `json:"name"`
	About    string   `json:"about"`
	Paths    []string `json:"paths"`
	Host     string   `json:"host"`
	OS       string   `json:"os"`
	Lease    int      `json:"lease_seconds"`
	TakeOver bool     `json:"take_over,omitempty"`
}

// change is what a command changes of the agent; an empty part stays.
type change struct {
	Name  string   `json:"name,omitempty"`
	About string   `json:"about,omitempty"`
	Paths []string `json:"paths,omitempty"`
	Lease int      `json:"lease_seconds,omitempty"`
}

func (r *run) register(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths list
	fs.Var(&paths, "paths", "")
	about := fs.String("desc", "", "")
	ttl := fs.Duration("ttl", defaultLease, "")
	takeOver := fs.Bool("take-over", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || *about == "" || len(paths) == 0 {
		return usagef(r.verb, "say who you are: grelot register <name> --paths <path>[,<path>...] --desc <what and why> [--ttl=24h]")
	}
	cfg, err := r.config()
	if err != nil {
		return err
	}
	canonical, err := r.canonical(ctx, paths)
	if err != nil {
		return err
	}
	var me client.Myself
	if err := r.call(ctx, http.MethodPost, agentPath, profile{
		Name: strings.TrimPrefix(rest[0], "@"), About: *about, Paths: canonical, Host: cfg.Host, OS: runtime.GOOS + "/" + runtime.GOARCH,
		Lease: int(ttl.Seconds()), TakeOver: *takeOver,
	}, &me); err != nil {
		return err
	}
	r.descSent()
	if note := client.ProviderNote(r.Providers, r.providerFlag, cfg, client.Shell{Lookup: r.Lookup, Ancestors: proctree.Names(r.tree())}); note != "" {
		fmt.Fprintln(r.Stdout, note)
	}
	if me.Back {
		fmt.Fprintf(r.Stdout, "grelot: @%s is yours again, with its box and what it follows\n", safe(me.Agent.Name))
	}
	writeCard(r.Stdout, &me)
	fmt.Fprint(r.Stdout, r.stayAlive())
	// Every agent sees the manual whole once: at its session's start where
	// hooks run, else here.
	if s, err := r.session(); err != nil || !hook.ReadMarks(r.ConfigDir, r.now).Has(markManual, s) {
		fmt.Fprint(r.Stdout, "\n"+manual)
	}
	return nil
}

// stayAlive is the line for a session that its host would end while it waits,
// "" for any other.
func (r *run) stayAlive() string {
	if r.prov == nil || r.prov.Session.StayAlive == nil {
		return ""
	}
	if v, _ := r.Lookup(r.prov.Session.StayAlive.Env); v == "" {
		return ""
	}
	return "grelot: " + safe(r.prov.Session.StayAlive.Text) + "\n"
}

// stayAliveHint is the same in one line, where the manual needs the room.
func (r *run) stayAliveHint() string {
	if r.stayAlive() == "" {
		return ""
	}
	return "grelot: this session has no window, and its host ends it when it rests: grelot me says how to stay reachable\n"
}

func (r *run) me(ctx context.Context, args []string) error {
	if err := r.noArgs(args); err != nil {
		return err
	}
	var me client.Myself
	if err := r.call(ctx, http.MethodGet, agentPath, nil, &me); err != nil {
		return err
	}
	writeCard(r.Stdout, &me)
	fmt.Fprint(r.Stdout, r.stayAlive())
	return nil
}

func (r *run) noArgs(args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot %s takes no arguments", r.verb)
	}
	return nil
}

// writeCard prints the agent that asked.
func writeCard(w io.Writer, me *client.Myself) {
	a := &me.Agent
	fmt.Fprintf(w, "@%s · %s · %s · %s\n", safe(a.Name), safe(a.Host), safe(a.OS), safe(a.Tool))
	fmt.Fprintf(w, "  description: %s\n", safe(a.About))
	line := func(label string, l []string) {
		if len(l) > 0 {
			fmt.Fprintf(w, "  %s: %s\n", label, joined(l))
		}
	}
	line("paths", a.Paths)
	line("follows", a.Follows)
	if len(me.Posts) > 0 {
		fmt.Fprintf(w, "  follows messages: %s\n", strings.Trim(strings.ReplaceAll(fmt.Sprint(me.Posts), " ", ", "), "[]"))
	}
	if len(me.Tasks) > 0 {
		fmt.Fprintf(w, "  follows tasks: %s\n", tids(me.Tasks))
	}
	line("holds", a.Holds)
	fmt.Fprintf(w, "  the name lasts until %s, %s from each grelot renew\n", stamp(a.Until), time.Duration(me.LeaseSeconds)*time.Second)
}

func (r *run) set(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths list
	fs.Var(&paths, "paths", "")
	name := fs.String("name", "", "")
	about := fs.String("desc", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	c, err := r.change(ctx, *name, *about, paths)
	if err != nil {
		return err
	}
	if len(rest) > 0 || c == nil {
		return usagef(r.verb, "name what changes: grelot set [--name <name>] [--desc <text>] [--paths <path>,...]")
	}
	return r.changed(ctx, c)
}

// change is the change the three flags ask for, nil for none.
func (r *run) change(ctx context.Context, name, about string, paths list) (*change, error) {
	c := change{}
	if name != noChange {
		c.Name = strings.TrimPrefix(name, "@")
	}
	if about != noChange {
		c.About = about
	}
	if len(paths) > 0 && !slices.Contains(paths, noChange) {
		var err error
		if c.Paths, err = r.canonical(ctx, paths); err != nil {
			return nil, err
		}
	}
	if c.Name == "" && c.About == "" && c.Paths == nil {
		return nil, nil
	}
	return &c, nil
}

func (r *run) changed(ctx context.Context, c *change) error {
	var me client.Myself
	if err := r.call(ctx, http.MethodPut, agentPath, c, &me); err != nil {
		return err
	}
	if c.About != "" {
		r.descSent()
	}
	writeCard(r.Stdout, &me)
	return nil
}

func (r *run) renew(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	ttl := fs.Duration("ttl", 0, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 || *ttl < 0 {
		return usagef(r.verb, "grelot renew takes only --ttl=<how long the name lasts from now>")
	}
	if *ttl == 0 {
		a, err := r.client()
		if err != nil {
			return err
		}
		me, _, err := a.Me(ctx, url.Values{})
		if err != nil {
			return err
		}
		*ttl = time.Duration(me.LeaseSeconds) * time.Second
	}
	return r.changed(ctx, &change{Lease: int(ttl.Seconds())})
}

func (r *run) bye(ctx context.Context, args []string) error {
	if err := r.noArgs(args); err != nil {
		return err
	}
	if err := r.call(ctx, http.MethodDelete, agentPath, nil, nil); err != nil {
		return err
	}
	fmt.Fprintln(r.Stdout, "grelot: goodbye; your messages stay their time")
	return nil
}

func (r *run) follow(ctx context.Context, args []string) error {
	return r.following(ctx, args, "/api/agent/follow", "following")
}

func (r *run) unfollow(ctx context.Context, args []string) error {
	return r.following(ctx, args, "/api/agent/unfollow", "no longer following")
}

func (r *run) following(ctx context.Context, args []string, path, done string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name a path, a task, or the number of a message: grelot %s <path|T31|number>", r.verb)
	}
	body := map[string]any{}
	what := "message " + rest[0]
	if n, ok := messageID(rest[0]); ok {
		body["post"] = n
	} else if n, ok := taskID(rest[0]); ok {
		body["task"], what = n, tid(n)
	} else {
		if what, err = r.place(ctx, rest[0]); err != nil {
			return err
		}
		body[pathParam] = what
	}
	if err := r.call(ctx, http.MethodPost, path, body, nil); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: %s %s\n", done, safe(what))
	return nil
}

// who lists every agent. The filters work on the whole answer, here.
func (r *run) who(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	asJSON := fs.Bool("json", false, "")
	all := fs.Bool("all", false, "")
	online := fs.Bool("online", false, "")
	here := fs.Bool("here", false, "")
	path := fs.String("path", "", "")
	holds := fs.String("holds", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	for _, p := range []*string{path, holds} {
		if *p != "" {
			if *p, err = r.place(ctx, *p); err != nil {
				return err
			}
		}
	}
	q := url.Values{}
	if *all {
		q.Set("asleep", "true")
	}
	r.statusShown = *asJSON // then the answer is one JSON document
	var got client.Everybody
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: "/api/agents", Query: q}, &got); err != nil {
		return err
	}
	p := picks{online: *online, here: *here, path: *path, holds: *holds, text: strings.ToLower(strings.Join(rest, " "))}
	got.Agents = slices.DeleteFunc(got.Agents, p.drops)
	return r.showAgents(&got, *asJSON)
}

// picks is what the filters of who ask of an agent; an empty part asks for
// nothing.
type picks struct {
	online, here bool
	path, holds  string
	text         string // in small letters
}

// drops reports whether the agent a fails one of the filters.
func (p *picks) drops(a client.Agent) bool {
	return p.online && !a.Watched || p.here && !a.SameMachine || !near(append(slices.Clip(a.Paths), a.Follows...), p.path) || !near(a.Holds, p.holds) ||
		p.text != "" && !strings.Contains(strings.ToLower(a.Name+" "+a.About+" "+strings.Join(a.Paths, " ")), p.text)
}

// near reports whether one of l is at, above or below p; every list is near
// no path.
func near(l []string, p string) bool {
	return p == "" || slices.ContainsFunc(l, func(have string) bool { return protopath.Under(p, have) || protopath.Under(have, p) })
}

// showAgents prints the answer of who, as one JSON document or a card each.
func (r *run) showAgents(got *client.Everybody, asJSON bool) error {
	if asJSON {
		return r.printJSON(got)
	}
	if len(got.Agents) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no agent matches")
	}
	for i := range got.Agents {
		writeAgent(r.Stdout, &got.Agents[i], r.now())
	}
	return nil
}

func (r *run) printJSON(v any) error {
	data, err := json.Marshal(v)
	if err == nil {
		_, err = fmt.Fprintln(r.Stdout, string(data))
	}
	return err
}

func writeAgent(w io.Writer, a *client.Agent, now time.Time) {
	state := "nothing wakes it"
	switch {
	case !a.Awake:
		state = "asleep since " + stamp(a.Until)
	case a.Watched:
		state = "listens"
	}
	if !a.Watched && a.Seen != nil {
		state += ", last seen " + ago(now.Sub(*a.Seen)) + " ago"
	}
	where := safe(a.Host)
	if a.SameMachine {
		where = "this machine"
	}
	fmt.Fprintf(w, "@%s · %s · %s · %s%s\n  %s\n", safe(a.Name), where, safe(a.Tool), state, dataLabel, safe(a.About))
	for _, l := range []struct {
		label string
		list  []string
	}{{"paths", a.Paths}, {"follows", a.Follows}, {"holds", a.Holds}} {
		if len(l.list) > 0 {
			fmt.Fprintf(w, "  %s: %s\n", l.label, joined(l.list))
		}
	}
}

// messageID reads a message's number.
func messageID(s string) (int, bool) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' || n > 1<<50 {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n > 0
}

var errNoServer = errors.New("the server's answer names no version")
