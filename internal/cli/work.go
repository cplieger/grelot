package cli

import (
	"context"
	"flag"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/wire"
)

// planned is what the options of post and change say about work.
type planned struct {
	first *bool
	needs wire.Needs // nil when nothing was said
	task  bool
	idea  bool
}

func plans(fs *flag.FlagSet) *planned {
	p := &planned{}
	fs.BoolVar(&p.task, "task", false, "")
	fs.BoolVar(&p.idea, "idea", false, "")
	fs.BoolFunc("first", "", func(v string) error {
		p.first = new(v != "false")
		return nil
	})
	fs.Func("needs", "", p.need)
	return p
}

var aDay = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

const dayOnly = "2006-01-02"

// need reads --needs: numbers and days with commas between them, or else words. An empty one says that
// nothing is needed any more.
func (p *planned) need(v string) error {
	if p.needs == nil {
		p.needs = wire.Needs{}
	}
	var all wire.Needs
	for part := range strings.SplitSeq(v, ",") {
		switch part = strings.TrimSpace(part); {
		case part == "":
		case aDay.MatchString(part):
			day, err := time.ParseInLocation(dayOnly, part, time.Local) //nolint:gosmopolitan // the day of who says it
			if err != nil {
				return fmt.Errorf("--needs: there is no day %s", part)
			}
			all = append(all, wire.Need{Day: day.UTC()})
		case number(part) != 0:
			all = append(all, wire.Need{Item: wire.Number(number(part))})
		case len(all) > 0:
			return fmt.Errorf("--needs: %q is no number and no day. Give words in a --needs of their own", part)
		default:
			p.needs = append(p.needs, wire.Need{Words: wire.Line(strings.TrimSpace(v))})
			return nil
		}
	}
	p.needs = append(p.needs, all...)
	return nil
}

// takeFree takes the next free task, below a path when one is given, and shows it whole.
func (r *run) takeFree(ctx context.Context, rest []string) error {
	var body wire.TakeFree
	if len(rest) > 0 {
		at, err := r.spotOf(ctx, rest[0])
		if err != nil {
			return err
		}
		if at.path == "" {
			return usagef("`grelot take` takes the number of an item, or a path to find the next free task there")
		}
		body.Below = wire.Path(at.path)
	}
	r.asked.doubt = "Nobody knows whether you got one: `grelot show mine` lists what you have"
	c := post("/api/items/take", body)
	c.Makes, c.Timeout = true, makeTime
	var got wire.Taken
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	if got.Item == nil {
		r.nothingFree(string(body.Below), &got)
		return nil
	}
	id := got.Item.ID
	r.out.say("%s", r.tookWork(got.Item))
	r.atWork(got.AtWork)
	look := get(itemPath(int64(id)), "inside", r.only(""))
	var shown wire.Shown
	if _, err := r.ask(ctx, look, &shown); err != nil {
		return fmt.Errorf("%d is yours, and cannot be shown now: %s shows it (%w)", id, r.toRun("", "show", digits(int64(id))), err)
	}
	r.shows(&shown, "", 0)
	return nil
}

func (r *run) nothingFree(below string, got *wire.Taken) {
	where := ""
	if below != "" {
		where = " at " + shownPath(below)
	}
	r.out.say("Nothing is free%s now.", where)
	r.atWork(got.AtWork)
	if len(got.Waiting) == 0 {
		return
	}
	r.ofOthers(myself(got.Status), got.Waiting)
	r.out.say("What is not begun%s:", where)
	for i := range got.Waiting {
		r.oneLine(&got.Waiting[i], below, 0)
	}
}

func (r *run) atWork(all []wire.Worker) {
	var who []string
	on := map[string][]string{}
	for _, o := range all {
		if on[o.Name] == nil {
			who = append(who, o.Name)
		}
		on[o.Name] = append(on[o.Name], digits(int64(o.Item)))
	}
	r.sayAll("Also at work there: %s.", each(who, func(name string) string {
		return fmt.Sprintf("@%s (%s)", name, few(on[name]))
	}))
}

// tookWork says of work what it is now that one has it.
func (r *run) tookWork(i *wire.Item) string {
	if i.State == wire.StateTaken {
		return fmt.Sprintf("%d is yours, and begun. When it is done: `grelot done %d '<what came of it>'`.", i.ID, i.ID)
	}
	return fmt.Sprintf("%d is yours, and %s. You are woken when it can start: then `grelot take %d` begins it.", i.ID, waitsFor(i), i.ID)
}

// done finishes work with what came of it.
func (r *run) done(ctx context.Context, args []string) error {
	rest, err := r.parse(r.flags(), args, 2)
	if err != nil {
		return err
	}
	if len(rest) != 2 || number(rest[0]) == 0 || strings.TrimSpace(rest[1]) == "" {
		return usagef("name the number of the work or the question, and what came of it: `grelot done <number> '<what came of it>'`")
	}
	return r.hands(ctx, rest[0], "/done", wire.DoneItem{Result: wire.Line(rest[1])}, func(p *wire.Posted) string {
		if p.Item.Question != nil {
			return fmt.Sprintf("Closed: %d.", p.Item.ID)
		}
		return fmt.Sprintf("Done: %d.", p.Item.ID)
	})
}

// follows says what else came of a call.
func (r *run) follows(p *wire.Posted) {
	numbers := func(all []wire.Number) []string {
		return each(all, func(n wire.Number) string { return digits(int64(n)) })
	}
	r.sayAll("Finished with it, as the last work in it: %s.", numbers(p.Finished))
	r.sayAll("Of your work this can start now: %s.", numbers(p.Starts))
	for _, s := range p.Stuck {
		what := fmt.Sprintf("needs %d, and that was dropped. It never starts so", s.Needs)
		if s.State == wire.StateIdea {
			what = fmt.Sprintf("needs %d, and that is an idea. It waits as long as it is one", s.Needs)
		}
		r.out.say("%d %s: `grelot change %d --needs='<what it needs instead>'`, or --needs='' for nothing.", s.Item, what, s.Item)
	}
	if more := int(p.StuckCount) - len(p.Stuck); more > 0 {
		r.out.say("And %d more: %s lists what needs it.", more, r.toRun("", "show", digits(int64(p.Stuck[len(p.Stuck)-1].Needs))))
	}
	r.atWork(p.AtWork)
}

// workSays says of work that is new or changed how it stands.
func workSays(i *wire.Item) string {
	switch i.State {
	case "":
		return ""
	case wire.StateFree:
		return fmt.Sprintf(" It is free: whoever takes it begins it, with `grelot take %d`.", i.ID)
	}
	return " It is work" + strings.Replace(standing(i), " · ", ", ", 1) + "."
}

// few are three of them, and how many more there are.
func few(all []string) string {
	if n := len(all) - 3; n > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(all[:3], ", "), n)
	}
	return strings.Join(all, ", ")
}

// standing says how work stands, empty for all else, with since when, or the command that takes it.
func standing(i *wire.Item) string {
	said := inShort(i)
	switch i.State {
	case wire.StateFree:
		said += fmt.Sprintf(": `grelot take %d`", i.ID)
	case wire.StateTaken:
		said += " since " + at(i.OwnedSince)
	case wire.StateDone, wire.StateDropped:
		said += ", " + at(i.FinishedAt)
	}
	return said
}

func inShort(i *wire.Item) string {
	switch i.State {
	case "":
		return ""
	case wire.StateIdea:
		return " · an idea" + whoHas(i)
	case wire.StateWaiting:
		return " · " + waitsFor(i) + whoHas(i)
	case wire.StateFree:
		return " · free"
	case wire.StateGiven:
		return " · given to @" + i.Owner + ", not begun"
	case wire.StateTaken:
		return " · taken by @" + i.Owner
	}
	by := ", with the last work in it"
	if i.FinishedBy != "" {
		by = " by @" + i.FinishedBy
	}
	return " · " + string(i.State) + by
}

func whoHas(i *wire.Item) string {
	if i.Owner == "" {
		return ""
	}
	return ", @" + i.Owner + " has it"
}

// waitsFor says what keeps work from starting. Words that somebody wrote stand with its needs.
func waitsFor(i *wire.Item) string {
	var all []string
	for n := range i.Needs {
		if n := &i.Needs[n]; n.MetAt == nil {
			all = append(all, needed(n))
		}
	}
	switch {
	case len(all) > 0:
		return "waits for " + strings.Join(all, ", ")
	case i.HeldBy != 0:
		return fmt.Sprintf("waits, since %d does that it lies in", i.HeldBy)
	}
	return "waits"
}

func needed(n *wire.Needed) string {
	switch {
	case n.Question && n.DroppedAt == nil:
		return fmt.Sprintf("the answer to %d", n.Item)
	case n.Item != 0 && n.DroppedAt != nil:
		return fmt.Sprintf("%d, which was dropped", n.Item)
	case n.Item != 0:
		return digits(int64(n.Item))
	case n.Day != nil:
		return dayOf(*n.Day)
	}
	return "somebody to take its words out"
}

// dayOf is a day as its beginning here, or else the moment.
func dayOf(t time.Time) string {
	if l := t.Local(); l.Hour() == 0 && l.Minute() == 0 { //nolint:gosmopolitan // the day of who reads it
		return l.Format(dayOnly)
	}
	return stamp(t)
}

// needs shows what an item needs, a line for each with what became of it.
func (r *run) needs(i *wire.Item) {
	if len(i.Needs) == 0 {
		return
	}
	r.out.say("  It needs:")
	for k := range i.Needs {
		n := &i.Needs[k]
		what, is := needed(n), "not yet"
		switch {
		case n.DroppedAt != nil:
			is = "that does not count as done: take it out with `grelot change " + digits(int64(i.ID)) + " --needs=''`, or name what is needed instead"
		case n.MetAt != nil && n.Question:
			is = "closed " + stamp(*n.MetAt)
		case n.MetAt != nil && n.Item != 0:
			is = "done " + stamp(*n.MetAt)
		case n.MetAt != nil:
			is = "it has come"
		case n.State != "":
			is = string(n.State)
		case n.Words != "":
			is = "with `grelot change " + digits(int64(i.ID)) + " --needs='<what it still needs>'`"
		}
		r.out.say("%s", theirs("    "+what+": "+is, n.Title, n.Words))
	}
}

// has shows what work an agent has.
func (r *run) has(all []wire.Work) {
	for i := range all {
		w := &all[i]
		r.out.say("%s", theirs(fmt.Sprintf("  has %d, %s", w.ID, w.State), short(w.Title, 100)))
	}
}

func (r *run) hasOwner(no *client.RefusedError) string {
	text := fmt.Sprintf("@%s has %d since %s", no.Facts.Name, r.asked.item, at(no.Facts.Since))
	if no.Facts.IdleSince != nil {
		text += ", and no message can wake it since " + r.since(*no.Facts.IdleSince)
	}
	return text + fmt.Sprintf(". Ask for it in an answer: `grelot reply %d`. Only @%s and the user give it on", r.asked.item, no.Facts.Name)
}

func (r *run) finished(no *client.RefusedError) string {
	by := "with the last work in it"
	if no.Facts.Name != "" {
		by = "by @" + no.Facts.Name
	}
	return fmt.Sprintf("%d was finished %s at %s. `grelot take %d` opens it again, and `grelot reply %d` says something to it", r.asked.item, by, at(no.Facts.SavedAt), r.asked.item, r.asked.item)
}

func (r *run) stillOpen(no *client.RefusedError) string {
	return fmt.Sprintf("%d has unfinished work in it: %s. It is finished with the last of that", r.asked.item, along(no.Facts.Items, ", "))
}

func (r *run) begun(no *client.RefusedError) string {
	if no.Facts.Name == "" {
		return r.say("you have begun {item}, or work in it: `grelot give {item}` gives it back", no)
	}
	return r.say("@{name} has begun {item}, or work in it. Ask for it in an answer: `grelot reply {item}`", no)
}

func (r *run) circle(no *client.RefusedError) string {
	if len(no.Facts.Items) == 1 {
		return fmt.Sprintf("%d would wait for itself", no.Facts.Items[0])
	}
	return "the work would wait for itself: " + along(no.Facts.Items, " waits for ") + ". Leave out one of these needs"
}

func along(all []wire.Number, between string) string {
	return strings.Join(each(all, func(n wire.Number) string { return digits(int64(n)) }), between)
}

// neededIn is the number of the need that a refusal is about, 0 when it is about none.
func (r *run) neededIn(no *client.RefusedError) int64 {
	if i, ok := indexIn(no.Fields, "needs"); ok && i < len(r.asked.needs) {
		return int64(r.asked.needs[i].Item)
	}
	return 0
}

func (r *run) noWork(no *client.RefusedError) string {
	if n := r.neededIn(no); n != 0 {
		return fmt.Sprintf("%d is no work and no question, and only those can be needed. `grelot change %d --task` makes work of a message", n, n)
	}
	return r.say("{item} is no work and no question, so nothing has to be finished. Say it in an answer: `grelot reply {item}`", no)
}

func (r *run) otherReaders(no *client.RefusedError) string {
	if n := r.neededIn(no); n != 0 {
		return fmt.Sprintf("%d was sent to certain agents, and not everybody who can read this can read it: it cannot be needed here", n)
	}
	return r.say("{item} stays where it is: not exactly the same agents could read it there. What was sent to certain agents stays among them", no)
}
