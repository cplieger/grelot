package cli

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/where"
	"github.com/cplieger/grelot/internal/wire"
)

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
		return usagef("name yourself: %s", r.newName())
	}
	r.asked.name = strings.TrimPrefix(rest[0], "@")
	body := wire.Register{Name: wire.Name(r.asked.name), Description: wire.Line(*desc)}
	if body.Paths, err = r.workAt(ctx, paths); err != nil {
		return err
	}
	body.System = wire.Mark(runtime.GOOS)
	body.Environment = wire.Mark(where.Environment(ctx, where.EnvironmentFile(r.ConfigDir), r.InContainer()))
	return r.me(ctx, "/api/register", body)
}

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

func (r *run) described(ctx context.Context) (string, error) {
	var me wire.Me
	_, err := r.ask(ctx, get("/api/me"), &me)
	return me.Agent.Description, err
}

func (r *run) me(ctx context.Context, path string, body any) error {
	var got wire.Me
	c := post(path, body)
	c.Repeats = true
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	r.agent(&got.Agent, true)
	if r.command == cmdRegister {
		r.whoToo(got.Beside, got.BesideAt)
		r.out.say("The manual is `grelot help`, if you have not read it.")
		if len(got.Agent.Follows) == 0 && !r.started(got.Status) && !hook.OneShot(r.prov, r.Lookup, r.tree) {
			r.marks().Set(markStarter, r.session)
			path := "<path>"
			if len(got.Agent.Paths) > 0 {
				path = got.Agent.Paths[0]
			}
			r.out.say("You follow nothing yet, so nothing new at a path wakes you: %s changes that.", r.toRun("`grelot follow` with a path", "follow", quoted(path)))
		}
	}
	return nil
}

// whoToo names who else is at work at a path of the agent, and at says which when it is one for all.
func (r *run) whoToo(all []string, at string) {
	n := len(all)
	if n == 0 {
		return
	}
	who, look := names(all[:min(n, 3)]), []string{"who"}
	if n > 3 {
		who += " and " + count(n-3, "other")
	}
	if at != "" {
		look = append(look, quoted(at))
	}
	r.out.say("At work at your paths too: %s. %s says on what.", who, r.toRun("`grelot who` with that path", look...))
}

// bye ends one's name.
func (r *run) bye(ctx context.Context, args []string) error {
	if _, err := r.parse(r.flags(), args, 0); err != nil {
		return err
	}
	c := post("/api/me/leave", nil)
	c.Makes, c.Timeout = true, makeTime
	var got wire.Gone
	err := r.answer(ctx, c, &got)
	hook.NewMarks(r.ConfigDir, r.Now).First(markAsked, r.session) // the end of this turn asks for no name
	switch {
	case err != nil:
		return err
	case got.Name == "":
		r.out.say("You have no name here.")
		return nil
	}
	r.out.say("Your name @%s has ended. Until %s, %s brings it back.", got.Name, at(got.Until), r.toRun("", cmdRegister, quoted(got.Name)))
	r.sayAll("Nobody has this any more, and others can take it: %s.", each(got.Free, func(n wire.Number) string { return digits(int64(n)) }))
	return nil
}

// startsOut notes that an agent knows how to follow, and started says whether it does.
func (r *run) startsOut(s *wire.Status) {
	r.marks().Touch(markStarted, r.agentOf(s), hookedRefresh)
}

func (r *run) started(s *wire.Status) bool { return r.marks().Has(markStarted, r.agentOf(s)) }

// agentOf names an agent of a server, whatever it is called and in whatever session it speaks.
func (r *run) agentOf(s *wire.Status) string {
	if s == nil {
		return r.cfg.Server
	}
	return r.cfg.Server + " " + digits(int64(s.Agent))
}

func (r *run) who(ctx context.Context, args []string) error {
	rest, err := r.parse(r.flags(), args, 1)
	if err != nil {
		return err
	}
	c, word := get("/api/agents"), ""
	if len(rest) > 0 {
		at, wrong := r.spotOf(ctx, rest[0], wordHere, anyWord)
		switch {
		case wrong != nil:
			return wrong
		case at.item != 0 || len(at.to) > 1:
			return usagef("`grelot who` takes a path, one agent as '@<name>', here, or a word")
		case at.word == wordHere:
			c.Query.Set(wordHere, "true")
		case at.word != "":
			word = at.word
		case len(at.to) == 1:
			c.Query.Set("name", at.to[0])
		default:
			c.Query.Set(wordPath, at.path)
		}
	}
	all, err := pages[wire.Agent](ctx, r, c)
	if err != nil {
		return err
	}
	there := len(all.Items)
	all.Items = slices.DeleteFunc(all.Items, func(a wire.Agent) bool {
		return !has(word, append([]string{a.Name, a.Description, a.Machine}, a.Paths...)...)
	})
	all.Ended = slices.DeleteFunc(all.Ended, func(name string) bool { return !has(word, name) })
	all.Total = int64(len(all.Items))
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
	switch {
	case len(all.Items) > 0:
	case word != "":
		r.out.say("Nobody fits %q, of %s: %s lists all.", word, count(there, "agent"), r.toRun("", "who"))
	default:
		r.out.say("Nobody is there%s.", map[bool]string{true: " by that name", false: ""}[c.Query.Has("name")])
	}
	r.sayAll("Names that have ended and can still come back: %s.", each(all.Ended, func(name string) string { return "@" + name }))
	return nil
}

// has says that each word of what somebody looks for stands in one of these texts, whatever its case and its accents.
func has(words string, texts ...string) bool {
	in := plain(strings.Join(texts, "\n"))
	return !slices.ContainsFunc(strings.Fields(plain(words)), func(w string) bool { return !strings.Contains(in, w) })
}

// accented are the letters that carry something, behind the one that they are without it. The standard library cannot take it off.
const accented = "aàáâãäåāăą cçćĉċč dďđð eèéêëēĕėęě gĝğġģ hĥħ iìíîïĩīĭįı jĵ kķ lĺļľł nñńņň oòóôõöøōŏő rŕŗř sśŝşšș tţťŧț uùúûüũūŭůűų wŵ yýÿŷ zźżž"

func plain(text string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		switch at := strings.IndexRune(accented, r); {
		case unicode.Is(unicode.Mn, r):
			return -1
		case r > unicode.MaxASCII && at > 0:
			return rune(accented[strings.LastIndexByte(accented[:at], ' ')+1])
		}
		return r
	}, text)
}

type page[T any] struct {
	wire.Answer
	NextCursor string   `json:"next_cursor,omitempty"`
	Items      []T      `json:"items"`
	Total      int64    `json:"total"`
	Ended      []string `json:"ended,omitempty"` // of agents: names that can come back
	Left       int      `json:"left,omitempty"`  // of items: how many lines of ended work it does not list
	More       string   `json:"more,omitempty"`  // the command for the rest of a text that was too long alone
}

// pages reads all pages of a list.
func pages[T any](ctx context.Context, r *run, c *client.Call) (all page[T], err error) {
	c.Query.Set("limit", "200")
	for more := true; more; more = all.NextCursor != "" {
		c.Query.Set("cursor", all.NextCursor)
		var p page[T]
		if _, err = r.ask(ctx, c, &p); err != nil {
			return all, err
		}
		p.Items = append(all.Items, p.Items...)
		all = p
	}
	return all, nil
}

func (r *run) agent(a *wire.Agent, me bool) {
	head := []string{"@" + a.Name + " on " + a.Machine + " (" + strings.Join(slices.DeleteFunc([]string{a.Tool, a.System}, func(s string) bool { return s == "" }), ", ") + ")"}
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
		if !a.SameEnvironment && r.self != "" {
			same += ", in another container"
		}
		head = append(head, same)
	}
	r.out.say("%s", strings.Join(head, " · "))
	r.out.say("%s", theirs("  does", a.Description))
	r.has(a.Work)
	r.sayAll("  works at: %s", each(a.Paths, shownPath))
	r.sayAll("  follows: %s", slices.Sorted(slices.Values(each(a.Follows, followed))))
	if !me {
		r.sayAll("  in the same working copy as you: %s", each(a.SameCopy, shownPath))
		r.sayAll("  in another working copy than you of: %s", each(a.OtherCopy, shownPath))
	}
}

func followed(s wire.Spot) string {
	if s.Item != 0 {
		return digits(int64(s.Item))
	}
	return shownPath(string(s.Path))
}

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
	r.startsOut(got.Status)
	r.followed(at.path, *stop, &got)
	r.sayAll("You follow: %s", slices.Sorted(slices.Values(each(got.Follows, followed))))
	return nil
}

// followed says what a follow of a path or an item has changed, and what brings an agent what is new there anyway.
func (r *run) followed(path string, stop bool, got *wire.Following) {
	var wider []string
	for _, f := range got.Follows {
		if p := string(f.Path); p != "" && p != path && protopath.Under(path, p) {
			wider = append(wider, shownPath(p))
		}
	}
	if stop {
		r.out.say("You do not follow %s any more.", r.asked.spot)
		r.sayAll("What is new there wakes you all the same, since you follow %s.", wider)
	} else {
		r.out.say("What is new in %s wakes you from now on.", r.asked.spot)
		r.sayAll("It did so before, since you follow %s.", wider)
	}
	switch {
	case stop && len(wider) == 0 && slices.ContainsFunc(got.Paths, func(p string) bool { return protopath.Under(path, p) }):
		r.out.say("What is new there still comes without waking you, since you work there.")
	case !stop && got.Nothing:
		r.out.say("Nothing lies there or below it yet: is the path right?")
	}
}
