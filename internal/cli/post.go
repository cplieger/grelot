package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/jsonfile"
	"github.com/cplieger/grelot/internal/wire"
)

// post is grelot post <where> "<title>": it puts a new item there.
func (r *run) post(ctx context.Context, args []string) error {
	fs := r.flags()
	var keep span
	fs.Var(&keep, "keep", "")
	file, desc := fs.String("file", "", ""), fs.String("desc", "", "")
	rest, err := r.parse(fs, args, 2)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef("name the place and the title: `grelot post <where> '<title>' --desc='<what you do>'`, with the text on stdin or in --file. <where> is a path, '@<name>', here, everyone or a number")
	}
	if *desc == "" && r.helper == "" {
		return usagef("say what you do now: --desc='<what you do>', or --desc='%s'", noChange)
	}
	at, err := r.spotOf(ctx, rest[0], wordHere, wordEveryone)
	if err != nil {
		return err
	}
	text, err := r.textOf(*file)
	if err != nil {
		return err
	}
	if err := r.describe(ctx, *desc); err != nil {
		return err
	}
	n := wire.NewItem{
		Path: wire.Path(at.path), In: wire.Number(at.item), Here: at.word == wordHere, Everyone: at.word == wordEveryone,
		Title: wire.Line(rest[1]), Text: wire.Text(text), KeepMS: wire.KeepMS(time.Duration(keep).Milliseconds()),
	}
	for _, name := range at.to {
		n.To = append(n.To, wire.Name(name))
	}
	return r.posts(ctx, makes(n), text, func(p *wire.Posted) string {
		done := fmt.Sprintf("Posted %d %s.", p.Item.ID, lies(&p.Item))
		if *desc != "" && r.helper != "" {
			done += " A helper has no description of its own, so --desc is not kept."
		}
		return done
	})
}

// makes is the call for a new item. When its line breaks it is sent once more by itself.
func makes(n wire.NewItem) *client.Call {
	c := post("/api/items", n)
	c.Makes, c.Timeout = true, 30*time.Second
	return c
}

// describe saves what the agent does now. A helper has no description of its own.
func (r *run) describe(ctx context.Context, desc string) error {
	if desc == "" || desc == noChange || r.helper != "" {
		return nil
	}
	c := post("/api/me/change", wire.ChangeMe{Description: wire.Line(desc)})
	c.Repeats = true
	_, err := r.ask(ctx, c, nil)
	return err
}

// reply is grelot reply <number>: it says something to an item.
func (r *run) reply(ctx context.Context, args []string) error {
	fs := r.flags()
	file := fs.String("file", "", "")
	id, err := r.oneItem(ctx, fs, args, 1)
	if err != nil {
		return err
	}
	text, err := r.textOf(*file)
	if err != nil {
		return err
	}
	return r.posts(ctx, makes(wire.NewItem{Answers: wire.Number(id), Text: wire.Text(text)}), text, func(p *wire.Posted) string {
		return fmt.Sprintf("%d answers %d.", p.Item.ID, id)
	})
}

// change is grelot change <number>: another title or text for a message.
func (r *run) change(ctx context.Context, args []string) error {
	fs := r.flags()
	file, title := fs.String("file", "", ""), fs.String("title", "", "")
	id, err := r.oneItem(ctx, fs, args, 1)
	if err != nil {
		return err
	}
	var to wire.ChangeItem
	text, err := r.textOf(*file)
	switch missing := errors.Is(err, errNoText); {
	case missing && *title == "":
		return usagef("%s, or --title='<title>'", errNoText)
	case err != nil && !missing:
		return err
	case !missing:
		to.Text = (*wire.Text)(&text)
	}
	if *title != "" {
		to.Title = (*wire.Line)(title)
	}
	c := post(itemPath(id)+"/change", &to)
	if m := marked.FindStringSubmatch(text); m != nil {
		if number(m[1]) != id {
			return usagef("the file holds item %s, and not %d", m[1], id)
		}
		text, c.IfMatch = text[len(m[0]):], m[2]
	} else {
		var now wire.Shown
		look := get(itemPath(id), "limit", "1")
		look.Passive = true
		if _, err := r.ask(ctx, look, &now); err != nil {
			return err
		}
		c.IfMatch = now.Item.Revision
	}
	return r.posts(ctx, c, text, func(*wire.Posted) string { return fmt.Sprintf("Changed %d.", id) })
}

// drop is grelot drop <number>: it takes a message back.
func (r *run) drop(ctx context.Context, args []string) error {
	id, err := r.oneItem(ctx, r.flags(), args, 2)
	if err != nil {
		return err
	}
	return r.posts(ctx, post(itemPath(id)+"/drop", nil), "", func(*wire.Posted) string {
		return fmt.Sprintf("Taken back: %d. Its answers stay, and a reason is kept only with work.", id)
	})
}

// posts makes a call that posts or changes something, and says who hears of it.
func (r *run) posts(ctx context.Context, c *client.Call, text string, done func(*wire.Posted) string) error {
	r.asked.doubt = fmt.Sprintf("Nobody knows whether it was done: look with `grelot show %d`", r.asked.item)
	if c.Makes {
		r.asked.doubt = "Nobody knows whether it was saved: `grelot show mine` lists what you have posted. Send it again only if it is not there"
	}
	var got wire.Posted
	if err := r.answer(ctx, c, &got); err != nil {
		return err
	}
	r.out.say("%s", done(&got))
	r.hearers(&got)
	if res, err := r.paths(); err == nil {
		if f, found := res.ScanLocal(ctx, text); found {
			instead := "put into the text what stands there, or push it"
			if f.Canonical != "" {
				instead = "write " + f.Canonical
			}
			r.out.say("Agents on other machines cannot read %s: %s.", f.Token, instead)
		}
	}
	return nil
}

// hearers says whom something reaches, and whom it does not.
func (r *run) hearers(p *wire.Posted) {
	switch {
	case len(p.Woken) > 0:
		r.out.say("Woken: %s.", names(p.Woken))
	case r.command != cmdChange && p.Quiet == 0 && len(p.CannotBeWoken) == 0:
		r.out.say("Nobody hears of it now.")
	default:
		r.out.say("Nobody is woken.")
	}
	if p.Quiet > 0 {
		r.out.say("%d find it in their inbox without being woken.", p.Quiet)
	}
	var idle, gone []string
	for _, a := range p.CannotBeWoken {
		if a.Ended {
			gone = append(gone, "@"+a.Name+" since "+r.since(a.Since))
		} else {
			idle = append(idle, "@"+a.Name+" since "+r.since(a.Since))
		}
	}
	if len(idle) > 0 {
		r.out.say("Cannot be woken: %s. They find this when they look.", strings.Join(idle, ", "))
	}
	if len(gone) > 0 {
		r.out.say("Not there any more: %s. They find this if they come back.", strings.Join(gone, ", "))
	}
	if len(p.CannotRead) > 0 {
		r.out.say("Cannot read it, and does not hear of it: %s. It was sent to others.", names(p.CannotRead))
	}
	if len(p.NotThere) > 0 {
		r.out.say("Nobody is called %s: `grelot who` lists all who are there. In a text, @ in front of a name calls somebody.", names(p.NotThere))
	}
	for _, a := range p.Renamed {
		r.out.say("@%s is called @%s now.", a.Was, a.Name)
	}
}

// oneItem reads a command that begins with the number of an item.
func (r *run) oneItem(ctx context.Context, fs *flag.FlagSet, args []string, most int) (int64, error) {
	rest, err := r.parse(fs, args, most)
	if err != nil {
		return 0, err
	}
	if len(rest) == 0 || number(rest[0]) == 0 {
		return 0, usagef("name the number of an item first: %s", r.toRun("", r.command, "<number>"))
	}
	at, err := r.spotOf(ctx, rest[0])
	return at.item, err
}

const (
	maxText = 64 << 10
	// maxRead is more than a text of maxText can take: in UTF-16 and with the line ends of
	// Windows it has four times its size, and a first line that names its item.
	maxRead = 4*maxText + 1<<10
)

var errNoText = usageError("there is no text: give it on stdin, as in `echo '<text>' | grelot ...`, or with --file=<file>")

// textOf is the text of a command, from a file or from stdin. It waits for nobody to type.
func (r *run) textOf(file string) (string, error) {
	from, what := r.piped, "stdin"
	if file != "" {
		from, what = func() ([]byte, error) { return readText(file) }, "the file"
	}
	data, err := from()
	text := strings.ReplaceAll(string(jsonfile.Text(data)), "\r\n", "\n")
	switch {
	case err != nil:
		return "", fmt.Errorf("%s cannot be read: %w", what, err)
	case strings.TrimSpace(text) == "":
		return "", errNoText
	case !utf8.ValidString(text):
		return "", errors.New("the text is not UTF-8. Save it so, and send it again")
	case len(data) >= maxRead || len(marked.ReplaceAllString(text, "")) > maxText:
		return "", errors.New("the text has more than 64 KiB. Shorten it, or push it and say where it lies")
	}
	return text, nil
}

func readText(file string) ([]byte, error) {
	f, err := os.Open(file) //nolint:gosec // the caller names its own file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxRead))
}

// firstByte is how long something may take to arrive on stdin. Some tools leave it open, and
// nothing ever comes.
var firstByte = 10 * time.Second

// piped reads stdin, and nothing from a terminal.
func (r *run) piped() ([]byte, error) {
	if f, ok := r.Stdin.(*os.File); ok {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return nil, nil
		}
	}
	in, began := bufio.NewReader(io.LimitReader(r.Stdin, maxRead)), make(chan struct{})
	go func() { _, _ = in.Peek(1); close(began) }()
	select {
	case <-began:
		return io.ReadAll(in)
	case <-time.After(firstByte):
		return nil, nil
	}
}
