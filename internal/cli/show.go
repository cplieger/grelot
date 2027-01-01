package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/hook"
	"github.com/cplieger/grelot/internal/wire"
)

func (r *run) show(ctx context.Context, args []string) error {
	opts := r.flags()
	since, find := opts.String("since", "", ""), opts.String("find", "", "")
	until, by, limit := opts.String("until", "", ""), opts.String("by", "", ""), opts.Int("limit", listed, "")
	full := opts.Bool("full", false, "")
	folder, more := opts.String("to", "", ""), opts.String("more", "", "")
	opts.StringVar(&r.asked.then, "at", "", "")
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
		if r.asked.then != "" {
			return usagef("--at shows one document or work as it was: `grelot show <number> --at=2026-12-28`")
		}
		if *folder != "" {
			return usagef("--to writes one item: `grelot show <number> --to=<folder>`")
		}
		l := listing{find: *find, more: *more, by: strings.TrimPrefix(*by, "@"), limit: *limit, full: *full}
		if l.since, err = r.moment("since", *since); err == nil {
			l.until, err = r.moment("until", *until)
		}
		if err != nil {
			return err
		}
		return r.showList(ctx, at, l)
	}
	switch {
	case cmp.Or(*find, *since, *until, *by) != "" || *limit != listed:
		return usagef("--find, --since, --until, --by and --limit look through a list: a path, '@<name>', everyone or mine")
	case *folder != "":
		return r.writeOut(ctx, at.item, *folder)
	}
	r.asked.full = *full
	return r.showItem(ctx, at.item, *more)
}

// moment is a time that an option names: so long ago, or one that an answer has named.
func (r *run) moment(option, since string) (string, error) {
	if _, err := time.Parse(time.RFC3339, since); since == "" || err == nil {
		return since, nil
	}
	var ago span
	if err := ago.Set(since); err != nil {
		return "", usagef("--%s: %s", option, err)
	}
	return r.Now().Add(-time.Duration(ago)).UTC().Format(time.RFC3339), nil
}

// showList shows what lies at a place, what was sent to everyone, or what an agent has, wrote and
// was sent.
func (r *run) showList(ctx context.Context, at spot, l listing) error {
	r.asked.by = l.by
	switch {
	case at.word == wordMine && l.by != "":
		return usagef("--by goes with a path, '@<name>' or everyone")
	case at.word == wordMine:
		return r.list(ctx, l.of(wordMine, "true", "yours"))
	case at.word == wordEveryone:
		return r.list(ctx, l.of(wordEveryone, "true", "sent to everyone"))
	case len(at.to) == 0:
		return r.list(ctx, l.of("at", at.path, "at "+at.path))
	case len(at.to) > 1:
		return usagef("name one agent: `grelot show '@<name>'`")
	}
	who := at.to[0]
	r.asked.name = who
	if l.by != "" {
		return r.list(ctx, l.of("with", who, "sent to @"+who))
	}
	return r.list(ctx, l.of("has", who, "in the hands of @"+who), l.of("by", who, "written by @"+who), l.of("with", who, "sent to @"+who))
}

type listing struct {
	which, what       string // the list, by the name and the value of its parameter
	is                string // in words
	find, since, more string
	until, by         string
	limit             int
	full              bool
	room              int // for the whole texts, 0 for a line of each item
}

func (l listing) of(which, what, is string) listing {
	l.which, l.what, l.is = which, what, is
	return l
}

const listed = 50

// before is the last moment before a time, as the server takes it, which counts in thousandths of a second.
func before(until string) string {
	t, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return until
	}
	return t.Add(-time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00")
}

// list shows lists of items, a line for each. With more only the one that it belongs to. Whole texts share the room of one answer: what
// a list leaves the next one has.
func (r *run) list(ctx context.Context, all ...listing) error {
	bodies, used, alone := map[string]json.RawMessage{}, 0, len(all) == 1
	which, cursor, going := strings.Cut(all[0].more, ".")
	if going {
		all = slices.DeleteFunc(all, func(l listing) bool { return l.which != which })
	}
	for i, l := range all {
		var got page[wire.Item]
		c := get("/api/items", l.which, l.what, "q", l.find, "said_from", l.since, "created_to", before(l.until), "by", l.by, "cursor", cursor, "limit", strconv.Itoa(l.limit))
		body, err := r.ask(ctx, c, &got)
		if err == nil && l.full {
			l.room = max((r.room()-used)/(len(all)-i), 1) // only now it is known which tool this is
			body, err = r.inFull(ctx, c, &got, l.room)
		}
		if err != nil {
			return err
		}
		if bodies[l.which] = body; r.asJSON {
			used += r.length(func(r *run) { r.out.json(body) })
			continue
		}
		r.status(got.Status)
		used += r.length(func(r *run) { r.listed(l, &got) })
		r.listed(l, &got)
	}
	switch {
	case len(bodies) == 0:
		return usagef("--more takes only what grelot has printed there")
	case !r.asJSON:
		return nil
	case alone:
		r.out.json(bodies[all[0].which])
		return nil
	}
	return r.outJSON(bodies)
}

// alone prints an item of a list as it is asked for, to see how long it is.
func (r *run) alone(i *wire.Item) {
	if r.asJSON {
		_ = r.outJSON(i)
		return
	}
	r.whole(i, "", 0, r.room())
}

// inFull puts the whole texts into a page, as many as have room, and ends it there.
func (r *run) inFull(ctx context.Context, list *client.Call, p *page[wire.Item], room int) ([]byte, error) {
	left := room
	for n := range p.Items {
		if err := r.fill(ctx, &p.Items[n]); err != nil {
			return nil, err
		}
		if left -= r.length(func(r *run) { r.alone(&p.Items[n]) }); left < 0 && n > 0 {
			list.Query.Set("limit", strconv.Itoa(n)) // which says where the rest begins
			fit := p.Items[:n]
			p.Items = nil
			if _, err := r.ask(ctx, list, p); err != nil {
				return nil, err
			}
			p.Items = fit
			break
		}
	}
	if r.asJSON && len(p.Items) == 1 {
		p.More = r.beginning(&p.Items[0], room, func(r *run) { _ = r.outJSON(p) })
	}
	return r.pageJSON(p, room)
}

// pageJSON refuses a page that no cut has made short enough: what is no text of an item can be long too, and JSON writes some
// letters with six.
func (r *run) pageJSON(p *page[wire.Item], room int) ([]byte, error) {
	body, err := json.Marshal(p)
	if err != nil || !r.asJSON || len(p.Items) == 0 || r.length(func(r *run) { r.out.json(body) }) <= room+roomBeside*room/r.room() {
		return body, err
	}
	return nil, fmt.Errorf("this is longer than your tool takes as JSON, so nothing is printed. Look with %s", r.toRun("", "show", digits(int64(p.Items[0].ID))))
}

// first says what comes before all else in a list.
func (l listing) first(items []wire.Item) string {
	switch {
	case l.which == wordMine:
		return "what waits for your answer, your work, your documents and then what you have posted, "
	case l.which == "has":
		return "its unfinished work and then its documents, "
	case l.which == "at" && l.find+l.by == "" && slices.ContainsFunc(items, func(i wire.Item) bool { return i.State != "" && !i.State.Finished() }):
		return "what is unfinished work, and then all else, "
	}
	return ""
}

func (r *run) listed(l listing, p *page[wire.Item]) {
	is := l.is
	if l.find != "" {
		is += fmt.Sprintf(", with %q", l.find)
	}
	if l.by != "" && l.which != "by" {
		is += ", by @" + l.by
	}
	if p.Left > 0 {
		defer r.out.say("Not in this list is what is left of what has ended, finished work and questions to @user, %s: add --find='<word>'.", count(p.Left, "line"))
	}
	if len(p.Items) == 0 {
		r.out.say("Nothing is %s.", is)
		return
	}
	r.ofOthers(myself(p.Status), p.Items)
	r.out.say("%d %s, %sthe newest first:", p.Total, is, l.first(p.Items))
	for i := range p.Items {
		r.oneLine(&p.Items[i], map[bool]string{true: l.what}[l.which == "at"], l.room)
	}
	if p.NextCursor == "" {
		return
	}
	place := map[string]string{"at": l.what, "by": "@" + l.what, "has": "@" + l.what, "with": "@" + l.what, wordEveryone: wordEveryone, wordMine: wordMine}[l.which]
	by, limit, full := "", "", map[bool]string{true: "--full"}[l.room > 0]
	if l.by != "" {
		by = opt("by", "@"+l.by)
	}
	if l.limit != listed {
		limit = opt("limit", strconv.Itoa(l.limit))
	}
	since, until, more := opt("since", l.since), opt("until", l.until), opt("more", l.which+"."+p.NextCursor)
	otherwise := strings.Join(strings.Fields(strings.Join([]string{"this command once more, with", since, until, full, more}, " ")), " ")
	r.out.say("Older ones: %s", r.toRun(otherwise, "show", quoted(place), opt("find", l.find), since, until, by, limit, full, more))
}

// goesOn reads what --more goes on with, and from which line or behind which item.
func goesOn(more string) (what string, from int, err error) {
	what, n, _ := strings.Cut(more, "-")
	from, err = strconv.Atoi(cmp.Or(n, "0"))
	if err != nil || from < 0 || more != "" && what != moreLine && what != moreItem && what != moreFinished {
		err = usagef("--more takes only what grelot has printed there")
	}
	return what, from, err
}

// only is which of what lies in an item the server gives: as JSON all of it, as long as nobody asks for what is finished.
func (r *run) only(what string) string {
	switch {
	case what == moreFinished:
		return string(wire.InsideFinished)
	case r.asJSON:
		return ""
	}
	return string(wire.InsideUnfinished)
}

// showItem shows an item, what lies in it and who has read it. more is where to go on: at a
// line of its text, or behind an item in it.
func (r *run) showItem(ctx context.Context, id int64, more string) error {
	what, from, err := goesOn(more)
	if err != nil {
		return err
	}
	r.asked.full = r.asked.full && what != moreLine // the rest of its own text is all there is then
	then, err := r.then()
	if err != nil {
		return err
	}
	c := get(itemPath(id), "at", then, "inside", r.only(what))
	if what != moreLine && from > 0 {
		c.Query.Set("after", strconv.Itoa(from))
	}
	var got wire.Shown
	if r.asked.full {
		_, err = r.ask(ctx, c, &got)
		if err == nil {
			err = r.insideInFull(ctx, &got, what)
		}
		if err == nil && r.asJSON {
			return r.outJSON(&got)
		}
		r.status(got.Status)
	} else {
		err = r.answer(ctx, c, &got)
	}
	if err != nil {
		return err
	}
	if what == "" {
		err = r.asItWas(ctx, &got)
	}
	r.shows(&got, what, from)
	return err
}

// fill puts the whole text into an item that has only its beginning.
func (r *run) fill(ctx context.Context, i *wire.Item) error {
	if int(i.TextBytes) <= len(i.Text) {
		return nil
	}
	c, got := get(itemPath(int64(i.ID)), "limit", "1"), wire.Shown{}
	c.Passive = true
	_, err := r.ask(ctx, c, &got)
	if err == nil {
		i.Text = got.Item.Text
	}
	return err
}

// insideInFull puts the whole texts into what lies in an item, as many as have room, and ends it there.
func (r *run) insideInFull(ctx context.Context, got *wire.Shown, what string) error {
	room := r.room()
	switch {
	case r.asJSON:
		head := *got
		head.Inside = nil
		room -= r.length(func(r *run) { _ = r.outJSON(&head) })
	case what == "": // as shows has it
		room /= 2
	}
	for n := range got.Inside {
		i := &got.Inside[n]
		part := i.Text
		if err := r.fill(ctx, i); err != nil {
			return err
		}
		if room -= r.length(func(r *run) { r.alone(i) }); room >= 0 {
			continue
		}
		if n == 0 { // its text says itself where it goes on, which JSON cannot
			if n = 1; r.asJSON {
				i.Text = part
			}
		}
		if n < len(got.Inside) {
			got.Next, got.Inside = got.Inside[n-1].ID, got.Inside[:n]
		}
		break
	}
	return nil
}

// The clock where the program runs, to the thousandth of a second, since an agent can save twice within one, and with its zone: the
// reader can sit in another.
const (
	exactTime = "15:04:05.000Z07:00"
	exactly   = "2006-01-02T" + exactTime
)

// timesShown is how many versions of one day are named.
const timesShown = 20

// then is the time of --at for the server: just that one, or the end of that day, minute or second.
func (r *run) then() (string, error) {
	said := r.asked.then
	if said == "" {
		return "", nil
	}
	at, err := time.Parse(time.RFC3339, said)
	for layout, end := range map[string]func(time.Time) time.Time{
		time.DateOnly:         func(t time.Time) time.Time { return t.AddDate(0, 0, 1) },
		"2006-01-02T15:04":    func(t time.Time) time.Time { return t.Add(time.Minute) },
		"2006-01-02T15:04:05": func(t time.Time) time.Time { return t.Add(time.Second) },
	} {
		begins, no := time.ParseInLocation(layout, said, r.Now().Location())
		if no != nil {
			continue
		}
		if at, err = begins, nil; !strings.Contains(said, ".") { // the last one takes a part of a second too
			at = end(begins).Add(-time.Millisecond)
		}
	}
	if err != nil {
		return "", usagef("--at takes a day or a time, as in --at=2026-12-28 or --at=2026-12-28T14:00")
	}
	return at.UTC().Format(time.RFC3339Nano), nil
}

// asItWas says which version of a document an answer holds, and which days there are.
func (r *run) asItWas(ctx context.Context, got *wire.Shown) error {
	v := got.Version
	if v == nil {
		return nil
	}
	c := get(itemPath(int64(got.Item.ID)) + "/versions")
	c.Passive = true
	all, err := pages[wire.SavedVersion](ctx, r, c)
	if err != nil {
		return err
	}
	here := r.Now().Location()
	saved := fmt.Sprintf("@%s saved it at %s", v.SavedBy, v.SavedAt.In(here).Format(exactly))
	if v.Current {
		r.out.say("This is what it says today: %s.", saved)
	} else {
		r.out.say("This is an older version, and not what it says today: %s.", saved)
	}
	var days []string
	times := map[string][]string{}
	for _, v := range slices.Backward(all.Items) {
		at := v.SavedAt.In(here)
		day := at.Format(time.DateOnly)
		if times[day] == nil {
			days = append(days, day)
		}
		times[day] = append(times[day], at.Format(exactTime))
	}
	for i, day := range days {
		at := times[day]
		if n := len(at); n > timesShown {
			at = append([]string{fmt.Sprintf("%d earlier ones", n-timesShown)}, at[n-timesShown:]...)
		}
		days[i] += " (" + strings.Join(at, ", ") + ")"
	}
	r.sayAll("Older versions there are, by the clock here: %s. --at=<day> shows the last one of a day, --at=<day>T<time> each of them.", days)
	return nil
}

// itself prints an opened item without what lies in it, from a line of its text on, and says how much room is left.
func (r *run) itself(got *wire.Shown, from, room int) int {
	why := ""
	if e := got.Item.EndsAt; e != nil {
		why = "goes " + stamp(*e)
	}
	if got.Item.Left {
		why = strings.TrimSuffix("all that is left of it, "+why, ", ")
	}
	if len(got.Inside) > 0 {
		room /= 2
	}
	r.whole(&got.Item.Item, why, from, room)
	title, text := got.UserTitleAt, got.UserTextAt
	if title != nil && text != nil && title.Equal(*text) {
		r.ofUser(got, "words", title)
		title, text = nil, nil
	}
	r.ofUser(got, "title", title)
	r.ofUser(got, "text", text)
	for _, s := range got.UserSaid {
		r.out.say("%s", theirs("The user said of it on "+stamp(s.At), s.Line))
	}
	return room
}

// shows prints an opened item, or what of it is asked for.
func (r *run) shows(got *wire.Shown, what string, from int) {
	r.ofOthers(myself(got.Status), append([]wire.Item{got.Item.Item}, got.Inside...))
	room := r.room()
	if what == "" || what == moreLine {
		room = r.itself(got, from, room)
	}
	if what == moreLine {
		return
	}
	r.inside(got, what, room)
	r.sayAll("Needed by %s.", each(got.NeededBy, func(n wire.Number) string { return digits(int64(n)) }))
	r.readers(got.Readers)
	if got.Unheard && hook.NewMarks(r.ConfigDir, r.Now).First(hook.MarkFollow, r.session+" "+digits(int64(got.Item.ID))) {
		r.out.say("What is said in it next does not reach you: %s wakes you for it.", r.toRun("", "follow", digits(int64(got.Item.ID))))
	}
}

// ofUser names the command that shows a title or a text of the user, when the item says something else now.
func (r *run) ofUser(got *wire.Shown, what string, at *time.Time) {
	if at != nil {
		r.out.say("The user's own %s, of %s: %s", what, stamp(*at), r.toRun("", "show", digits(int64(got.Item.ID)), opt("at", at.In(r.Now().Location()).Format(exactly))))
	}
}

// handful is how many items in another stand there with all that is known of them. Of more the line is brief.
const handful = 5

// inside shows what lies in an item, what is unfinished before the number of what is not.
func (r *run) inside(got *wire.Shown, what string, room int) {
	brief := got.Item.Count > handful && !r.asked.full
	more := func(what string) string {
		return r.toRun("", "show", digits(int64(got.Item.ID)), map[bool]string{true: "--full"}[r.asked.full], opt("at", r.asked.then), "--more="+what)
	}
	switch {
	case len(got.Inside) == 0:
	case brief && what == moreFinished:
		r.out.say("In it, each whole with `grelot show <number>`:")
	case brief:
		r.out.say("In it, each whole with `grelot show <number>`, and what is free is yours with `grelot take <number>`:")
	default:
		r.out.say("In it:")
	}
	next := got.Next
	for i := range got.Inside {
		in := &got.Inside[i]
		if r.asked.full {
			in.RootTitle = ""
			r.whole(in, "", 0, room)
			continue
		}
		words := insideLine(in, &got.Item.Item, brief)
		if room -= len([]rune(words)); room < 0 && i > 0 {
			next = got.Inside[i-1].ID
			break
		}
		r.out.say("  %s", words)
	}
	if next != 0 {
		r.out.say("  The next ones: %s", more(fmt.Sprintf("%s-%d", cmp.Or(what, moreItem), next)))
	}
	if n := int(got.Finished); n > 0 {
		r.out.say("Finished or dropped in it: %d. %s lists them.", n, more(moreFinished))
	}
}

// insideLine is an item in the list of what lies in another. A brief one leaves out what stands above the list, who wrote it and when
// where that is as of the item it lies in, and since when it stands so.
func insideLine(in, above *wire.Item, brief bool) string {
	who, known, stands := wrote(in), "", whose(in)
	if in.Answers != 0 && in.Answers != above.ID {
		known = fmt.Sprintf(", answers %d", in.Answers)
	}
	if brief {
		if who == wrote(above) {
			who = ""
		}
		if in.State != "" && !in.Document {
			stands = inShort(in) + asks(in)
		}
	}
	in.RootTitle, in.LastWord = "", nil
	words, all := inOneLine(in, who, known+stands, 300)
	if !all && !brief {
		words, _ = inOneLine(in, who, known+stands+fmt.Sprintf(" · whole: `grelot show %d`", in.ID), 300)
	}
	return words
}

func (r *run) readers(all []wire.Reader) {
	var read, not, gone []string
	for _, a := range all {
		switch {
		case a.ReadAt != nil:
			read = append(read, "@"+a.Name+" ("+stamp(*a.ReadAt)+")")
		case a.Gone:
			gone = append(gone, "@"+a.Name)
		default:
			not = append(not, "@"+a.Name)
		}
	}
	r.sayAll("Read by %s.", read)
	r.sayAll("Not yet read by %s.", not)
	r.sayAll("Gone for good without reading it: %s.", gone)
}
