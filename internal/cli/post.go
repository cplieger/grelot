package cli

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/jsonfile"
	"github.com/cplieger/grelot/internal/wire"
)

func (r *run) post(ctx context.Context, args []string) error {
	fs := r.flags()
	var keep span
	fs.Var(&keep, "keep", "")
	plan, ask := plans(fs), asking(fs)
	file, desc, doc := fs.String("file", "", ""), fs.String("desc", "", ""), fs.Bool("doc", false, "")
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
	err = onlyMarkdown(*doc, *file)
	if err != nil {
		return err
	}
	at, err := r.spotOf(ctx, rest[0], wordHere, wordEveryone)
	if err != nil {
		return err
	}
	text, err := r.textOrNone(*file, *doc)
	if err != nil {
		return err
	}
	err = r.describe(ctx, *desc)
	if err != nil {
		return err
	}
	text = firstLines.ReplaceAllString(text, "") // of a file of another item
	r.asked.needs, r.asked.asks = plan.needs, ask.Ask
	n := wire.NewItem{
		Asking: *ask,
		Path:   wire.Path(at.path), In: wire.Number(at.item), Here: at.word == wordHere, Everyone: at.word == wordEveryone,
		Title: wire.Line(rest[1]), Text: wire.Text(text), KeepMS: wire.KeepMS(time.Duration(keep).Milliseconds()), Document: *doc,
		Task: plan.task, Idea: plan.idea, Needs: plan.needs, First: plan.first != nil && *plan.first,
	}
	for _, name := range at.to {
		n.To = append(n.To, wire.Name(name))
	}
	_, err = r.posts(ctx, makes(n), text, func(p *wire.Posted) string {
		done := fmt.Sprintf("Posted %d %s.%s", p.Item.ID, lies(&p.Item), isYours(&p.Item)+workSays(&p.Item)+questionSays(&p.Item))
		if *desc != "" && r.helper != "" {
			done += " A helper has no description of its own, so --desc is not kept."
		}
		if text == "" {
			done += " No text came with it: others see the title alone."
		}
		return done
	})
	return err
}

// textOrNone is the text of something new. A document has one.
func (r *run) textOrNone(file string, document bool) (string, error) {
	if document {
		return r.textOf(file, maxDocument)
	}
	text, err := r.textOf(file, maxText)
	if errors.Is(err, errNoText) {
		return "", nil
	}
	return text, err
}

// onlyMarkdown refuses a file of another kind as a document.
func onlyMarkdown(document bool, file string) error {
	if ext := strings.ToLower(filepath.Ext(file)); document && file != "" && ext != ".md" && ext != ".markdown" {
		return usagef("a document is a Markdown text: leave the file where it is and name its path")
	}
	return nil
}

// isYours says of a document of one's own how it is read and saved.
func isYours(i *wire.Item) string {
	if !i.Document {
		return ""
	}
	return fmt.Sprintf(" It is a document, and yours: `grelot show %d --to=<folder>` writes it as a file, to read, edit and save.", i.ID)
}

// makes is the call for a new item. When its line breaks it is sent once more by itself.
func makes(n wire.NewItem) *client.Call {
	c := post("/api/items", n)
	c.Makes, c.Timeout = true, makeTime
	return c
}

// makeTime is how long a call that is known when it comes again may take with its repeats.
const makeTime = 30 * time.Second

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

func (r *run) reply(ctx context.Context, args []string) error {
	fs := r.flags()
	file, choice := fs.String("file", "", ""), fs.String("choice", "", "")
	id, err := r.oneItem(ctx, fs, args, 1)
	if err != nil {
		return err
	}
	text, err := r.textOf(*file, maxText)
	if err != nil && (*choice == "" || !errors.Is(err, errNoText)) {
		return err
	}
	_, err = r.posts(ctx, makes(wire.NewItem{Answers: wire.Number(id), Text: wire.Text(text), Choice: wire.Chosen(*choice)}), text, func(p *wire.Posted) string {
		return fmt.Sprintf("%d is your answer to %d.", p.Item.ID, id)
	})
	return err
}

// changing is a change as its command says it.
type changing struct {
	wire.ChangeItem
	plan  *planned
	ask   *wire.Asking
	text  string // its first line can name the state that it comes from
	file  string
	title string
	in    string
	keep  span
}

func (r *run) change(ctx context.Context, args []string) error {
	fs, c := r.flags(), changing{}
	c.plan, c.ask = plans(fs), asking(fs)
	fs.StringVar(&c.file, "file", "", "")
	fs.StringVar(&c.title, "title", "", "")
	fs.StringVar(&c.in, "in", "", "")
	fs.BoolVar(&c.Document, "doc", false, "")
	fs.BoolVar(&c.ForgetOlder, "forget-older", false, "")
	fs.Var(&c.keep, "keep", "")
	id, err := r.oneItem(ctx, fs, args, 1)
	if err == nil {
		err = onlyMarkdown(c.Document, c.file)
	}
	if err == nil {
		err = r.reads(ctx, &c)
	}
	if err != nil {
		return err
	}
	from, err := r.fromFile(id, &c)
	if err != nil {
		return err
	}
	if from == nil {
		var tag string
		if tag, err = r.stateOf(ctx, id, &c); err == nil {
			_, err = r.posts(ctx, save(id, tag, &c.ChangeItem), c.text, c.done)
		}
		return err
	}
	r.asked.file = c.file
	got, err := r.posts(ctx, save(id, from.tag, &c.ChangeItem), c.text, c.done)
	if no, stale := errors.AsType[*client.RefusedError](err); stale && no.Code == "stale_version" && reflect.DeepEqual(c.ChangeItem, wire.ChangeItem{Text: c.Text}) {
		if tag := r.sameText(ctx, id, from); tag != "" {
			got, err = r.posts(ctx, save(id, tag, &c.ChangeItem), c.text, c.done)
		}
	}
	return r.savedFrom(&c, from, got, err)
}

// sameText is the state that an item is in now, when its text is still the one that a file was written
// from: only its title or its place have changed since, and a save of the text alone writes over
// nothing. It is empty otherwise, and after a backup was put back: the number can stand for another item.
func (r *run) sameText(ctx context.Context, id int64, from *origin) string {
	var now wire.Shown
	look := get(itemPath(id), "limit", "1")
	look.Passive = true
	if _, err := r.ask(ctx, look, &now); err != nil || sum(now.Item.Text) != from.sum {
		return ""
	}
	_, then := wire.Tag(from.tag).Parts()
	if _, mark := wire.Tag(now.Tag).Parts(); mark != then {
		return ""
	}
	return now.Tag
}

// fromFile takes the first line off a text that comes from a file of show --to. It is nil for any
// other text.
func (r *run) fromFile(id int64, c *changing) (*origin, error) {
	if c.file == "" && strings.HasPrefix(c.text, lineBegins) { // it would keep its old first line
		return nil, usagef("this is the text of a file that grelot wrote: give it with --file=<file>, so that the file can be saved again")
	}
	from, err := firstOf(c.text)
	switch {
	case err != nil:
		return nil, fmt.Errorf("the first line of %s was changed, so that nobody knows which state the text is from. Nothing was saved. Write the item out anew: %s", c.file, r.beside(id, c.file))
	case from == nil:
		return nil, nil //nolint:nilnil // as firstOf
	case from.item != id:
		return nil, usagef("the file holds item %d, and not %d", from.item, id)
	}
	c.text = c.text[len(from.line):]
	return from, nil
}

// reads takes the text of a change and the place that it names.
func (r *run) reads(ctx context.Context, c *changing) (err error) {
	if c.Path, c.In, err = r.placeOf(ctx, c.in); err != nil {
		return err
	}
	if c.KeepMS = wire.KeepMS(time.Duration(c.keep).Milliseconds()); c.title != "" {
		c.Title = (*wire.Line)(&c.title)
	}
	c.Task, c.Idea, c.First, c.Needs, c.Asking = c.plan.task, c.plan.idea, c.plan.first, c.plan.needs, *c.ask
	r.asked.needs, r.asked.asks = c.Needs, c.Ask
	switch c.text, err = r.textOf(c.file, maxDocument); {
	case err == nil:
		c.Text = (*wire.Text)(&c.text)
	case !errors.Is(err, errNoText):
		return err
	case reflect.DeepEqual(c.ChangeItem, wire.ChangeItem{}):
		return usagef("%s, or --title='<title>'", errNoText)
	}
	return nil
}

func (c *changing) done(p *wire.Posted) string {
	done := fmt.Sprintf("Changed %d.", p.Item.ID)
	if c.Document {
		done += isYours(&p.Item)
	}
	if c.ForgetOlder {
		done += " Its older versions are deleted"
		if p.Versions > 0 {
			done += fmt.Sprintf(", but for what @user wrote in %s of them: only they delete that", digits(int64(p.Versions)))
		}
		done += ". A backup from before still has them."
	}
	if c.Task || c.Idea || c.Needs != nil {
		done += workSays(&p.Item)
	}
	if !reflect.DeepEqual(c.Asking, wire.Asking{}) {
		done += questionSays(&p.Item)
	}
	if c.in != "" {
		done += fmt.Sprintf(" It lies %s now.", lies(&p.Item))
	}
	if c.keep != 0 && p.Item.EndsAt != nil {
		done += " It ends on " + stamp(*p.Item.EndsAt) + ", unless something is said to it."
	}
	return done
}

// take makes work or a document one's own, the next free task when no number is given.
func (r *run) take(ctx context.Context, args []string) error {
	fs := r.flags()
	rest, err := r.parse(fs, args, 1)
	if err != nil {
		return err
	}
	if len(rest) == 0 || number(rest[0]) == 0 {
		return r.takeFree(ctx, rest)
	}
	return r.hands(ctx, rest[0], "/take", nil, func(p *wire.Posted) string {
		if !p.Item.Document {
			return r.tookWork(&p.Item)
		}
		return fmt.Sprintf("%d is yours now: `grelot show %d --to=<folder>` writes it as a file, to read, edit and save.", p.Item.ID, p.Item.ID)
	})
}

// give hands work or a document on, or leaves it to nobody.
func (r *run) give(ctx context.Context, args []string) error {
	rest, err := r.parse(r.flags(), args, 2)
	if err != nil {
		return err
	}
	if len(rest) == 0 || number(rest[0]) == 0 || len(rest) == 2 && !strings.HasPrefix(rest[1], "@") {
		return usagef("name the number of work or a document, and who gets it: `grelot give <number> '@<name>'`. Without a name others can take it")
	}
	var to wire.GiveItem
	if len(rest) == 2 {
		at, err := r.spotOf(ctx, rest[1])
		if err != nil {
			return err
		}
		if len(at.to) > 1 {
			return usagef("one alone can have it: name one agent")
		}
		to.To = wire.Name(at.to[0])
	}
	return r.hands(ctx, rest[0], "/give", &to, func(p *wire.Posted) string {
		if p.Item.Owner == "" {
			return fmt.Sprintf("Nobody has %d now. Whoever goes on with it takes it: `grelot take %d`.", p.Item.ID, p.Item.ID)
		}
		return fmt.Sprintf("%d is @%s's now.", p.Item.ID, p.Item.Owner)
	})
}

// hands makes a call that gives work or a document another owner, or finishes it.
func (r *run) hands(ctx context.Context, item, call string, body any, done func(*wire.Posted) string) error {
	r.asked.item = number(item)
	c := post(itemPath(r.asked.item)+call, body)
	c.Makes, c.Timeout = true, makeTime
	_, err := r.posts(ctx, c, "", done)
	return err
}

func (r *run) drop(ctx context.Context, args []string) error {
	rest, err := r.parse(r.flags(), args, 2)
	if err != nil {
		return err
	}
	var body wire.DropItem
	if len(rest) == 2 {
		body.Why, rest = wire.Line(rest[1]), rest[:1]
	}
	id, err := r.oneItem(ctx, r.flags(), rest, 1)
	if err != nil {
		return err
	}
	_, err = r.posts(ctx, post(itemPath(id)+"/drop", body), "", func(p *wire.Posted) string {
		if p.Item.State != wire.StateDropped {
			return fmt.Sprintf("Taken back: %d. Its answers stay.", id)
		}
		until := ""
		if p.Item.EndsAt != nil {
			until = " until " + stamp(*p.Item.EndsAt)
		}
		return fmt.Sprintf("Dropped: %d. It can be read%s, and `grelot take %d` brings it back.", id, until, id)
	})
	return err
}

// placeOf is where --in puts an item: at a path, or into another item.
func (r *run) placeOf(ctx context.Context, in string) (wire.Path, wire.Number, error) {
	if in == "" {
		return "", 0, nil
	}
	item := r.asked.item
	at, err := r.spotOf(ctx, in)
	r.asked.item, r.asked.in = item, at.item
	if err == nil && len(at.to) > 0 {
		err = usagef("--in takes a path or the number of an item: what was sent to certain agents stays among them")
	}
	return wire.Path(at.path), wire.Number(at.item), err
}

// behindAll is behind the last item that can lie in another: whoever goes on there gets no whole text.
const behindAll = "9007199254740991"

// stateOf is the state that an item is in now, for a change that names none.
func (r *run) stateOf(ctx context.Context, id int64, c *changing) (tag string, err error) {
	var now wire.Shown
	look := get(itemPath(id), "after", behindAll)
	look.Passive = true
	if _, err := r.ask(ctx, look, &now); err != nil {
		return "", err
	}
	switch no := now.Item.Blocked("items.save"); {
	case no != nil:
		return "", &client.RefusedError{Code: no.Blocked, Facts: *cmp.Or(no.Detail, &wire.Facts{})}
	case now.Item.Document && c.Text != nil:
		return "", fmt.Errorf("%d is a document. So that nothing newer is lost, it is saved only from the file that `grelot show %d --to=<folder>` writes", id, id)
	}
	return now.Tag, nil
}

// posts makes a call that posts or changes something, and says who hears of it.
func (r *run) posts(ctx context.Context, c *client.Call, text string, done func(*wire.Posted) string) (*wire.Posted, error) {
	r.asked.doubt = fmt.Sprintf("Nobody knows whether it was done: look with `grelot show %d`", r.asked.item)
	if c.Makes && (r.command == cmdPost || r.command == cmdReply) {
		r.asked.doubt = "Nobody knows whether it was saved: `grelot show mine` lists what you have posted. Send it again only if it is not there"
	}
	var got wire.Posted
	if err := r.answer(ctx, c, &got); err != nil {
		return &got, err
	}
	r.out.say("%s", done(&got))
	r.secret(&got)
	switch {
	case got.Again:
		r.out.say("Just this was saved already, by a try before.")
	case got.Item.Question != nil, r.command != cmdTake && r.command != cmdDone && (r.command != cmdGive || got.Item.Owner != "") || len(got.Woken)+len(got.CannotBeWoken) > 0:
		r.hearers(&got)
	}
	r.follows(&got)
	if r.command == cmdPost && got.Item.Path != "" {
		r.startsOut(got.Status)
	}
	if got.Unheard {
		r.out.say("What others put at %s does not reach you: %s wakes you for it.", shownPath(got.Item.Path), r.toRun("`grelot follow` with that path", "follow", quoted(got.Item.Path)))
	}
	r.localPath(ctx, &got, text)
	return &got, nil
}

// localPath warns of a path in a text that somebody who gets it cannot read, or who comes later.
func (r *run) localPath(ctx context.Context, p *wire.Posted, text string) {
	heard := len(p.Woken) + len(p.CannotBeWoken) + int(p.Quiet)
	res, err := r.paths(ctx)
	if err != nil || r.command != cmdChange && heard > 0 && p.Outside == 0 {
		return
	}
	if f, found := res.ScanLocal(ctx, text); found {
		instead := "put into the text what stands there, or push it"
		if f.Canonical != "" {
			instead = "write " + f.Canonical
		}
		r.out.say("Agents on other machines cannot read %s: %s.", f.Token, instead)
	}
}

// secret says where something that went out looks like a password or a key, and how to take it back: a message goes altogether,
// all else gets other words, and of a document the versions before go too.
func (r *run) secret(p *wire.Posted) {
	s := p.Secret
	if s == nil {
		return
	}
	id, field := digits(int64(s.Item)), s.Field[strings.LastIndex(s.Field, ".")+1:]
	where := options[field]
	if field == "text" {
		where = fmt.Sprintf("line %d of the text", s.Line)
	}
	r.out.say("It looks as if a password or a key stands in %s (%s). If so, %s. A backup made before still has it.", where, s.Kind, r.takeBack(s, id, field))
}

func (r *run) takeBack(s *wire.Secret, id, field string) string {
	document, take, opened, older := s.Of == wire.KindDocument, r.toRun("", cmdTake, id), "", ""
	if s.TakeBlocked != "" {
		take = "taking one of the tasks in it"
	}
	if s.State.Finished() {
		opened = take + " opens it again, and then "
	}
	if document || s.Of == wire.KindWork {
		older = ", and " + r.toRun("", cmdChange, id, "--forget-older") + " deletes the versions before that"
	}
	switch {
	case field == fieldWhy && s.Of == wire.KindQuestion:
		return "tell the user: it was taken back, and nobody can change that any more"
	case field == fieldWhy, field == fieldResult && s.State == wire.StateDropped:
		return take + " brings it back, to be dropped with other words"
	case field == fieldResult:
		return r.toRun("", cmdDone, id, quoted("<what came of it>")) + " puts other words in its place"
	case s.Of == wire.KindMessage:
		return r.toRun("", "drop", id) + " takes it back, for one hour"
	case field == fieldTitle:
		return opened + r.toRun("", cmdChange, id, "--title='<title>'") + " gives it another one" + older
	case document:
		return "take it out of the file that " + r.toRun("", "show", id, "--to='<folder>'") + " writes, save that" + older
	}
	return opened + r.toRun("", cmdChange, id, "--file='<file>'") + " puts another text in its place" + older
}

func (r *run) hearers(p *wire.Posted) {
	switch {
	case len(p.Woken) > 0:
		r.out.say("Woken: %s.", names(p.Woken))
	case r.command != cmdChange && p.Quiet == 0 && len(p.CannotBeWoken) == 0:
		r.out.say("Nobody hears of it now.")
		if p.Item.Path != "" {
			r.out.say("If somebody has to know, send it to them: %s.", r.toRun("", cmdPost, "'@<name>'", "'<title>'", "--desc='no change'"))
		}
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
	r.sayAll("Cannot be woken: %s. They find it with their next `grelot inbox`.", idle)
	r.sayAll("Not there any more: %s. They find this if they come back.", gone)
	if p.Elsewhere > 0 {
		r.out.say("On another machine or in another working copy: %d of them. They see only what is pushed.", p.Elsewhere)
	}
	if len(p.CannotRead) > 0 {
		r.out.say("Cannot read it, and does not hear of it: %s. It was sent to others.", names(p.CannotRead))
	}
	if len(p.NotThere) > 0 {
		r.out.say("Nobody is called %s: `grelot who` lists all who are there. In a text, @ in front of a name calls somebody.", names(p.NotThere))
	}
	if p.SameText != "" {
		r.out.say("@%s got the same text from you: '%s' sends it to both at once.", p.SameText, strings.ReplaceAll(names(append([]string{p.SameText}, r.asked.names...)), " ", ""))
	}
	for _, a := range p.Renamed {
		r.out.say("@%s is called @%s now.", a.Was, a.Name)
	}
}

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

// How long the text of a message can be, and of a document.
const (
	maxText     = 64 << 10
	maxDocument = 2 << 20
)

// maxRead is more than a text of so many bytes can take: in UTF-16 and with the line ends of
// Windows it has four times its size, and a first line that names its item.
func maxRead(most int) int { return 4*most + 1<<10 }

var errNoText = usageError("there is no text: give it on stdin, as in `echo '<text>' | grelot ...`, or with --file=<file>")

// textOf is the text of a command, of so many bytes at most, from a file or from stdin. It waits
// for nobody to type.
func (r *run) textOf(file string, most int) (string, error) {
	from, what := r.piped, "stdin"
	if file != "" {
		from, what = func(most int) ([]byte, error) { return readText(file, most) }, "the file"
	}
	data, err := from(maxRead(most))
	text := strings.ReplaceAll(string(jsonfile.Text(data)), "\r\n", "\n")
	switch {
	case err != nil:
		return "", fmt.Errorf("%s cannot be read: %w", what, err)
	case len(data) >= maxRead(most) || len(firstLines.ReplaceAllString(text, "")) > most:
		return "", fmt.Errorf("the text has more than %s. Shorten it, or push it and say where it lies", size(most))
	case strings.TrimSpace(text) == "":
		return "", errNoText
	case !utf8.ValidString(text):
		return "", errors.New("the text is not UTF-8. Save it so, and send it again")
	}
	return text, nil
}

// size is a number of bytes in words.
func size(bytes int) string {
	if bytes >= 1<<20 {
		return fmt.Sprintf("%.3g MiB", float64(bytes)/(1<<20))
	}
	return fmt.Sprintf("%d KiB", (bytes+1<<10-1)>>10)
}

func readText(file string, most int) ([]byte, error) {
	f, err := os.Open(file) //nolint:gosec // the caller names its own file
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, int64(most)))
}

// firstByte is how long something may take to arrive on stdin. Some tools leave it open, and
// nothing ever comes.
var firstByte = 10 * time.Second

// piped reads stdin, and nothing from a terminal.
func (r *run) piped(most int) ([]byte, error) {
	if f, ok := r.Stdin.(*os.File); ok {
		if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return nil, nil
		}
	}
	in, began := bufio.NewReader(io.LimitReader(r.Stdin, int64(most))), make(chan struct{})
	go func() { _, _ = in.Peek(1); close(began) }()
	select {
	case <-began:
		return io.ReadAll(in)
	case <-time.After(firstByte):
		return nil, nil
	}
}
