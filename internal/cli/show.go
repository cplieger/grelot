package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// show is grelot show: an item with all that lies in it, or a list.
func (r *run) show(ctx context.Context, args []string) error {
	opts := r.flags()
	since, find := opts.String("since", "", ""), opts.String("find", "", "")
	folder, more := opts.String("to", "", ""), opts.String("more", "", "")
	rest, err := r.parse(opts, args, 1)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usagef("name what to show: a number, a path, '@<name>', everyone or mine")
	}
	at, err := r.spotOf(ctx, rest[0], wordEveryone, wordMine)
	if err != nil {
		return err
	}
	if at.item == 0 {
		if *folder != "" {
			return usagef("--to writes one item: `grelot show <number> --to=<folder>`")
		}
		moment, err := r.moment(*since)
		if err != nil {
			return err
		}
		return r.showList(ctx, at, listing{find: *find, since: moment, more: *more})
	}
	switch {
	case *find != "" || *since != "":
		return usagef("--find and --since look through a list: a path, '@<name>', everyone or mine")
	case *folder != "":
		return r.writeOut(ctx, at.item, *folder)
	}
	return r.showItem(ctx, at.item, *more)
}

// moment is when --since begins: so long ago, or the time that an answer has named.
func (r *run) moment(since string) (string, error) {
	if _, err := time.Parse(time.RFC3339, since); since == "" || err == nil {
		return since, nil
	}
	var ago span
	if err := ago.Set(since); err != nil {
		return "", usagef("--since: %s", err)
	}
	return r.Now().Add(-time.Duration(ago)).UTC().Format(time.RFC3339), nil
}

// showList shows what lies at a place, what was sent to everyone, or what an agent wrote and
// was sent.
func (r *run) showList(ctx context.Context, at spot, l listing) (err error) {
	switch {
	case at.word == wordMine:
		if at.to, err = r.whoIAm(ctx); err != nil {
			return err
		}
	case at.word == wordEveryone:
		return r.list(ctx, l.of(wordEveryone, "true", "sent to everyone"))
	case len(at.to) == 0:
		return r.list(ctx, l.of("at", at.path, "at "+at.path))
	case len(at.to) > 1:
		return usagef("name one agent: `grelot show '@<name>'`")
	}
	who := at.to[0]
	r.asked.name = who
	return r.list(ctx, l.of("by", who, "written by @"+who), l.of("with", who, "sent to @"+who))
}

// whoIAm is the name of the agent, also for its helper.
func (r *run) whoIAm(ctx context.Context) ([]string, error) {
	var got page[wire.Agent]
	c := get("/api/agents", "limit", "1")
	c.Passive = true
	_, err := r.ask(ctx, c, &got)
	return []string{myself(got.Status)}, err
}

// listing is one list to show.
type listing struct {
	which, what       string // the list, by the name and the value of its parameter
	is                string // in words
	find, since, more string
}

func (l listing) of(which, what, is string) listing {
	l.which, l.what, l.is = which, what, is
	return l
}

// listed is how many items of a list are shown at once.
const listed = 50

// list shows lists of items, a line for each. With more only the one that it belongs to.
func (r *run) list(ctx context.Context, all ...listing) error {
	bodies := map[string]json.RawMessage{}
	for _, l := range all {
		which, cursor, going := strings.Cut(l.more, ".")
		if going && which != l.which {
			continue
		}
		var got page[wire.Item]
		body, err := r.ask(ctx, get("/api/items", l.which, l.what, "find", l.find, "since", l.since, "cursor", cursor, "limit", strconv.Itoa(listed)), &got)
		if err != nil {
			return err
		}
		if bodies[l.which] = body; !r.asJSON {
			r.status(got.Status)
			r.listed(l, &got)
		}
	}
	switch {
	case len(bodies) == 0:
		return usagef("--more takes only what grelot has printed there")
	case !r.asJSON:
		return nil
	case len(all) == 1:
		r.out.json(bodies[all[0].which])
		return nil
	}
	return r.outJSON(bodies)
}

func (r *run) listed(l listing, p *page[wire.Item]) {
	is := l.is
	if l.find != "" {
		is += fmt.Sprintf(", with %q", l.find)
	}
	if len(p.Items) == 0 {
		r.out.say("Nothing is %s.", is)
		return
	}
	r.ofOthers(myself(p.Status), p.Items)
	r.out.say("%d %s, the newest first:", p.Total, is)
	for i := range p.Items {
		r.oneLine(&p.Items[i], map[bool]string{true: l.what}[l.which == "at"])
	}
	if p.NextCursor == "" {
		return
	}
	place := map[string]string{"at": l.what, "by": "@" + l.what, "with": "@" + l.what, wordEveryone: wordEveryone}[l.which]
	since, more := opt("since", l.since), opt("more", l.which+"."+p.NextCursor)
	otherwise := strings.Join(strings.Fields("this command once more, with "+since+" "+more), " ")
	r.out.say("Older ones: %s", r.toRun(otherwise, "show", quoted(place), opt("find", l.find), since, more))
}

// showItem shows an item, what lies in it and who has read it. more is where to go on: at a
// line of its text, or behind an item in it.
func (r *run) showItem(ctx context.Context, id int64, more string) error {
	what, n, _ := strings.Cut(more, "-")
	from, err := strconv.Atoi(cmp.Or(n, "0"))
	if err != nil || more != "" && what != moreLine && what != moreItem {
		return usagef("--more takes only what grelot has printed there")
	}
	c := get(itemPath(id))
	if what == moreItem {
		c.Query.Set("after", n)
	}
	var got wire.Shown
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	r.ofOthers(myself(got.Status), append([]wire.Item{got.Item}, got.Inside...))
	room := r.room()
	if what != moreItem {
		why := ""
		if e := got.Item.EndsAt; e != nil {
			why = "goes " + stamp(*e)
		}
		if len(got.Inside) > 0 {
			room /= 2
		}
		r.whole(&got.Item, why, from, room)
	}
	if what == moreLine {
		return nil
	}
	r.inside(&got, room)
	r.readers(got.Readers)
	return nil
}

// inside shows what lies in an item, a line for each.
func (r *run) inside(got *wire.Shown, room int) {
	if len(got.Inside) == 0 {
		return
	}
	r.out.say("In it:")
	next := got.Next
	for i := range got.Inside {
		in := &got.Inside[i]
		known := ""
		if in.Answers != 0 && in.Answers != got.Item.ID {
			known = fmt.Sprintf(", answers %d", in.Answers)
		}
		in.RootTitle, in.LastWord = "", nil
		words, all := inOneLine(in, known, 300)
		if !all {
			words, _ = inOneLine(in, known+fmt.Sprintf(" · whole: `grelot show %d`", in.ID), 300)
		}
		if room -= len([]rune(words)); room < 0 && i > 0 {
			next = got.Inside[i-1].ID
			break
		}
		r.out.say("  %s", words)
	}
	if next != 0 {
		r.out.say("  The next ones: %s", r.more(got.Item.ID, moreItem, int(next)))
	}
}

func (r *run) readers(all []wire.Reader) {
	var read, not []string
	for _, a := range all {
		if a.ReadAt != nil {
			read = append(read, "@"+a.Name+" ("+stamp(*a.ReadAt)+")")
		} else {
			not = append(not, "@"+a.Name)
		}
	}
	if len(read) > 0 {
		r.out.say("Read by %s.", strings.Join(read, ", "))
	}
	if len(not) > 0 {
		r.out.say("Not yet read by %s.", strings.Join(not, ", "))
	}
}

// marked is the first line of a file that show --to wrote: which item it is, and in which
// state.
var marked = regexp.MustCompile(`^<!-- grelot (\d+) ([A-Za-z0-9_.:-]+) -->\r?\n`)

// writeOut writes an item as a file into a folder.
func (r *run) writeOut(ctx context.Context, id int64, folder string) error {
	var got wire.Shown
	body, err := r.ask(ctx, get(itemPath(id)), &got)
	if err != nil {
		return err
	}
	file := filepath.Join(folder, fmt.Sprintf("%d-%s.md", id, fileName(got.Item.Title)))
	if err = os.MkdirAll(folder, 0o755); err != nil { //nolint:gosec // the caller's own folder, for its own tools
		return fmt.Errorf("the folder cannot be made: %w", err)
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // as above
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s is there already, and what you may have changed in it is not thrown away. Name another folder, or delete the file", file)
	}
	if err == nil {
		_, err = fmt.Fprintf(f, "<!-- grelot %d %s -->\n%s", id, got.Item.Revision, got.Item.Text)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		return fmt.Errorf("the file cannot be written: %w", err)
	}
	if r.asJSON {
		r.out.json(body)
		return nil
	}
	r.status(got.Status)
	r.out.say("Written: %s", file)
	otherwise := fmt.Sprintf("change %d and --file, with the path in the quotes that your shell wants", id)
	r.out.say("Save it back with %s. Leave its first line as it is.", r.toRun(otherwise, cmdChange, digits(id), opt("file", file)))
	return nil
}

// fileName is a title as a part of a file's name on every system.
func fileName(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	name := strings.Join(words, "-")
	return strings.Trim(cmp.Or(name[:min(len(name), 60)], "item"), "-")
}
