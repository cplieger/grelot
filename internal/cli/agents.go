package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/where"
	"github.com/cplieger/grelot/internal/wire"
)

// register is grelot register <name>: it makes the session known, or brings back a name that
// it had.
func (r *run) register(ctx context.Context, args []string) error {
	fs := r.flags()
	var paths list
	fs.Var(&paths, "paths", "")
	desc := fs.String("desc", "", "")
	rest, err := r.parse(fs, args, 1)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usagef("name yourself: " + newName)
	}
	r.asked.name = strings.TrimPrefix(rest[0], "@")
	body := wire.Register{Name: wire.Name(r.asked.name), Description: wire.Line(*desc)}
	if body.Paths, err = r.workAt(ctx, paths); err != nil {
		return err
	}
	body.Environment = wire.Mark(where.Environment(ctx, where.EnvironmentFile(r.ConfigDir), r.InContainer()))
	return r.me(ctx, "/api/register", body)
}

// set is grelot set: what the agent says about itself, new.
func (r *run) set(ctx context.Context, args []string) error {
	fs := r.flags()
	var paths list
	fs.Var(&paths, "paths", "")
	desc, name := fs.String("desc", "", ""), fs.String("name", "", "")
	if _, err := r.parse(fs, args, 0); err != nil {
		return err
	}
	if *desc == "" && *name == "" && len(paths) == 0 {
		return usagef("say what changes: --desc='<what you do>', --paths='<path>' or --name=<name>")
	}
	var err error
	if *desc == noChange { // it still holds: said again it is as good as new
		if *desc, err = r.described(ctx); err != nil {
			return err
		}
	}
	r.asked.name = strings.TrimPrefix(*name, "@")
	body := wire.ChangeMe{Name: wire.Name(r.asked.name), Description: wire.Line(*desc)}
	if body.Paths, err = r.workAt(ctx, paths); err != nil {
		return err
	}
	return r.me(ctx, "/api/me/change", body)
}

// workAt are the places of --paths, nil when they stay as they are.
func (r *run) workAt(ctx context.Context, paths list) (wire.Places, error) {
	if len(paths) == 0 || len(paths) == 1 && paths[0] == noChange {
		return nil, nil
	}
	return r.placesOf(ctx, paths)
}

// described is what the agent says it does.
func (r *run) described(ctx context.Context) (string, error) {
	var me wire.Me
	_, err := r.ask(ctx, get("/api/me"), &me)
	return me.Agent.Description, err
}

// me makes a call that answers with the agent, and shows it.
func (r *run) me(ctx context.Context, path string, body any) error {
	var got wire.Me
	c := post(path, body)
	c.Repeats = true
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	r.agent(&got.Agent, true)
	if r.command == cmdRegister {
		r.out.say("The manual is `grelot help`, if you have not read it.")
	}
	return nil
}

// who is grelot who: who is there, on what, and who cannot be woken.
func (r *run) who(ctx context.Context, args []string) error {
	rest, err := r.parse(r.flags(), args, 1)
	if err != nil {
		return err
	}
	c := get("/api/agents", "limit", "200")
	if len(rest) > 0 {
		at, wrong := r.spotOf(ctx, rest[0], wordHere)
		switch {
		case wrong != nil:
			return wrong
		case at.item != 0 || len(at.to) > 1:
			return usagef("`grelot who` takes a path, one agent as '@<name>', or here")
		case at.word != "":
			c.Query.Set(wordHere, "true")
		case len(at.to) == 1:
			c.Query.Set("name", at.to[0])
		default:
			c.Query.Set(wordPath, at.path)
		}
	}
	all, err := r.agents(ctx, c)
	if err != nil {
		return err
	}
	if r.asJSON {
		return r.outJSON(all)
	}
	r.status(all.Status)
	if slices.ContainsFunc(all.Items, func(a wire.Agent) bool { return a.Name != myself(all.Status) }) {
		r.out.say(othersWrote)
	}
	for i := range all.Items {
		a := &all.Items[i]
		r.agent(a, a.Name == myself(all.Status))
	}
	if len(all.Items) == 0 {
		r.out.say("Nobody is there%s.", map[bool]string{true: " by that name", false: ""}[c.Query.Has("name")])
	}
	return nil
}

// page is one page of a list.
type page[T any] struct {
	wire.Answer
	NextCursor string `json:"next_cursor,omitempty"`
	Items      []T    `json:"items"`
	Total      int64  `json:"total"`
}

// agents reads a list of agents to its end.
func (r *run) agents(ctx context.Context, c *client.Call) (all page[wire.Agent], err error) {
	for more := true; more; more = all.NextCursor != "" {
		c.Query.Set("cursor", all.NextCursor)
		var p page[wire.Agent]
		if _, err = r.ask(ctx, c, &p); err != nil {
			return all, err
		}
		p.Items = append(all.Items, p.Items...)
		all = p
	}
	return all, nil
}

// agent shows an agent.
func (r *run) agent(a *wire.Agent, me bool) {
	head := []string{"@" + a.Name + " on " + a.Machine + " (" + a.Tool + ")"}
	switch {
	case me:
		head = append(head, "that is you")
	case a.EndedAt != nil:
		head = append(head, "its name ended at "+stamp(*a.EndedAt)+", and it can come back until "+at(a.Until))
	case a.IdleSince != nil:
		head = append(head, "no message can wake it since "+r.since(*a.IdleSince))
	}
	if a.Here && !me {
		same := "on your machine"
		if !a.SameEnvironment {
			same += ", in another container"
		}
		head = append(head, same)
	}
	r.out.say("%s", strings.Join(head, " · "))
	r.out.say("%s", theirs("  does", a.Description))
	if len(a.Paths) > 0 {
		r.out.say("  works at: %s", places(a.Paths))
	}
	if len(a.Follows) > 0 {
		r.out.say("  follows: %s", followed(a.Follows))
	}
	if len(a.SameCopy) > 0 && !me {
		r.out.say("  in the same working copy as you: %s", places(a.SameCopy))
	}
}

func places(all []string) string {
	words := make([]string, len(all))
	for i, p := range all {
		words[i] = shownPath(p)
	}
	return strings.Join(words, ", ")
}

func followed(all []wire.Spot) string {
	words := make([]string, len(all))
	for i, s := range all {
		if words[i] = shownPath(string(s.Path)); s.Item != 0 {
			words[i] = fmt.Sprint(s.Item)
		}
	}
	slices.Sort(words)
	return strings.Join(words, ", ")
}

// follow is grelot follow <path|number> [--stop].
func (r *run) follow(ctx context.Context, args []string) error {
	fs := r.flags()
	stop := fs.Bool("stop", false, "")
	rest, err := r.parse(fs, args, 1)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usagef("name what to follow: `grelot follow <path>` or `grelot follow <number>`")
	}
	at, err := r.spotOf(ctx, rest[0])
	if err != nil {
		return err
	}
	if len(at.to) > 0 {
		return usagef("follow a path or an item, not an agent. What it sends you wakes you anyway")
	}
	r.asked.spot = at.String()
	c := post("/api/follows/add", wire.Spot{Path: wire.Path(at.path), Item: wire.Number(at.item)})
	if *stop {
		c = get("/api/follows", wordPath, at.path, "item", digits(at.item))
		c.Method = "DELETE"
	}
	c.Repeats = true
	var got wire.Following
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	switch {
	case *stop:
		r.out.say("You do not follow %s any more.", r.asked.spot)
	default:
		r.out.say("What is new in %s wakes you from now on.", r.asked.spot)
	}
	if len(got.Follows) > 0 {
		r.out.say("You follow: %s", followed(got.Follows))
	}
	return nil
}
