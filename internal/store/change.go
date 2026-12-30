//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Edit is what changes about an item. What is nil or not set stays.
type Edit struct {
	Title *string
	Text  *string
	From  string // the [Item.Tag] it was made from, empty for whatever is there
	// Attempt is the same for the same change sent again, and for nothing else. Empty for one
	// that nobody sends again.
	Attempt  string
	To       Spot // the path or the item where it lies from now on
	By       rule.Who
	Keep     time.Duration // how long a message stays after the last word in it
	Item     int64
	Document bool       // a message becomes a document
	Forget   bool       // the older versions are deleted, but what the user wrote and said only by the user
	State    rule.State // a message becomes work, [rule.StateOpen] or [rule.StateIdea], or an idea the one or the other
	Needs    []Need     // of work, in the place of those it has. None at all is not the same as nil
	First    *bool      // of work: it is given out before others
	Ask      *Ask       // a message becomes a question, or one that is open ends at another time
}

func (e *Edit) words() bool { return e.Title != nil || e.Text != nil || e.Document }

// plans says whether it is about work.
func (e *Edit) plans() bool { return e.State != "" || e.Needs != nil || e.First != nil }

// may says whether it is up to whoever sends the change to make it.
func (e *Edit) may(i rule.Item) rule.No {
	if e.words() || e.plans() || e.Keep != 0 || e.Ask != nil || e.Forget {
		return i.Belongs(e.By)
	}
	return i.Move(e.By)
}

// Change gives an item another title or text, makes a document of a message, or puts it somewhere
// else, or says how long it stays. It makes work of a message, and says what that needs. The same change sent again does nothing, unless another one came
// in between. A new title or text is a word, and so is a new place.
//
// Who had read a message gets it once more, as it reached them, and who had not finds only the
// new text. Who is called in it and was not woken by it is woken now. Of a document hears only
// who is called in it for the first time, and its owner of what somebody else does with it.
func (s *Store) Change(ctx context.Context, e Edit) (Posted, error) {
	if err := e.check(); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.reached(ctx, e.By, e.Item)
		if err == nil {
			err = n.refuse(e.may(n.Item), e.By, w.time())
		}
		if err != nil {
			return Posted{}, err
		}
		last, err := w.lastChange(ctx, n.id)
		switch {
		case err != nil:
			return Posted{}, err
		case e.Attempt != "" && last.attempt == e.Attempt && last.from == e.From:
			p := Posted{Again: true}
			p.Item, err = w.as(ctx, n.id)
			return p, err
		}
		was := n.Item
		if err = w.allowed(&n, e); err == nil && e.From != "" && e.From != last.tag {
			err = refuse(Newer, Facts{Name: last.by, Saved: at(last.at)})
		}
		if err != nil {
			return Posted{}, err
		}
		return w.edit(ctx, n, was, e)
	})
}

func (e *Edit) check() error {
	if err := e.Ask.check(e.Document || e.State != ""); err != nil {
		return err
	}
	switch {
	case e.Keep < 0:
		return invalid("keep_ms", errcode.FieldMalformed)
	case e.To.Path != "" && e.To.Item != 0:
		return invalid("in", errcode.FieldDuplicate)
	case e.To.Path != "":
		return checkPath("path", e.To.Path)
	case e.Document && e.State != "":
		return invalid("document", errcode.FieldDuplicate)
	case e.To.Item == 0 && e.Keep == 0 && !e.words() && !e.plans() && e.Ask == nil && !e.Forget:
		return invalid("", errcode.FieldRequired)
	}
	return nil
}

// allowed says whether an item can be changed in this way now. One that becomes a document is one
// from here on, so that its text can be a longer one, at any time.
func (w work) allowed(n *node, e Edit) error {
	if err := w.turns(n, e); err != nil {
		return err
	}
	if e.To != (Spot{}) || e.Keep != 0 {
		if err := n.refuse(n.Move(e.By), e.By, w.time()); err != nil {
			return err
		}
	}
	if err := e.goesWith(n); err != nil || !e.words() {
		return err
	}
	if err := n.refuse(n.Change(e.By, w.time()), e.By, w.time()); err != nil {
		return err
	}
	return e.fits(n)
}

// goesWith refuses what is meant for another kind of item.
func (e *Edit) goesWith(n *node) error {
	field := ""
	switch {
	case n.State == "" && e.Needs != nil:
		field = "needs"
	case n.State == "" && e.First != nil:
		field = "first"
	case e.Forget && !n.holds:
		field = "forget_older"
	case e.Keep != 0 && (n.holds || e.To.Item != 0 || e.To.Path == "" && n.parent != 0):
		field = "keep_ms"
	default:
		return nil
	}
	return invalid(field, errcode.FieldUnknown)
}

// turns makes a document, work or a question of a message, or an idea of work, and work of an idea.
func (w work) turns(n *node, e Edit) error {
	switch {
	case e.Ask != nil:
		return e.Ask.turns(n, e.By, w.time())
	case e.Document && !n.Document:
		if err := n.refuse(n.Become(e.By), e.By, w.time()); err != nil {
			return err
		}
		n.Document, n.Owner, n.holds = true, e.By.Agent, true
	case e.State == "" || e.State == n.State:
	case n.State == "":
		if err := n.refuse(n.Become(e.By), e.By, w.time()); err != nil {
			return err
		}
		n.State, n.holds = e.State, true
	case e.State == rule.StateIdea:
		if err := n.refuse(n.Shelve(e.By), e.By, w.time()); err != nil {
			return err
		}
		n.State = e.State
	default:
		n.State = e.State
	}
	return nil
}

// fits says whether the new title and text can be the ones of an item.
func (e *Edit) fits(n *node) error {
	if e.Title != nil {
		if err := oneLine("title", *e.Title, rule.MaxTitle); err != nil {
			return err
		}
	}
	switch {
	case e.Text == nil:
		return nil
	case (n.answers != 0 && n.State == "" || n.Document) && strings.TrimSpace(*e.Text) == "":
		return invalid("text", errcode.FieldRequired)
	}
	return checkText(*e.Text, n.Document)
}

// change is the last one that was made to an item: the state it left and the one it was made
// from, by their tags, and who made it when.
type change struct {
	tag, from, attempt, by string
	at                     int64
}

func (w work) lastChange(ctx context.Context, id int64) (c change, err error) {
	_, err = scanned(ctx, w, []any{&c.tag, &c.from, &c.attempt, &c.by, &c.at}, lastChange, id)
	return c, err
}

// edit makes the change of what an item was. Each part of it says who hears of it.
func (w work) edit(ctx context.Context, n node, was rule.Item, e Edit) (p Posted, err error) {
	v := &wave{by: e.By}
	err = w.run(ctx, "update items set "+changedNow+" where id = ?1", n.id, w.now, e.By.Agent, orNull(e.From), orNull(e.Attempt))
	if err == nil {
		p, err = w.rewords(ctx, n, was, e)
	}
	if err == nil && e.plans() {
		err = w.replan(ctx, v, &n, was, e)
	}
	if err == nil && e.Ask != nil {
		err = w.reasks(ctx, v, &n, was, e.Ask)
	}
	if err == nil {
		err = w.moves(ctx, v, &n, e, &p)
	}
	if err == nil {
		err = w.concludes(ctx, v, &p)
	}
	if err == nil && e.plans() && !p.wakes(n.Owner) {
		err = w.spread(ctx, v, n.id, n.hears(e.By, rule.Changed))
		p.also(Posted{Woken: v.posted.Woken})
	}
	if err == nil {
		err = w.reckon(ctx, n.root)
	}
	if err != nil {
		return Posted{}, err
	}
	p.Item, err = w.as(ctx, n.id)
	return p, err
}

// moves puts the item where the change says, and for as long. Its owner hears of that where it hears of nothing
// else.
func (w work) moves(ctx context.Context, v *wave, n *node, e Edit, p *Posted) error {
	if e.To != (Spot{}) {
		owner := n.hears(e.By, rule.Moved)
		if e.plans() || p.wakes(n.Owner) {
			owner = nil
		}
		there, err := w.put(ctx, v, n, e.To, owner)
		p.also(there)
		if err != nil {
			return err
		}
	}
	if e.Keep == 0 {
		return nil
	}
	return w.run(ctx, "update items set keep = ? where id = ?", millis(e.Keep), n.id)
}

// wakes says whether an agent is woken by it.
func (p *Posted) wakes(agent int64) bool {
	return slices.ContainsFunc(p.Woken, func(t Told) bool { return t.Agent == agent })
}

// replan makes work of what was none, gives it another state, says what it needs and whether it comes
// first, and works out what follows. Whoever has begun it and lets it wait for something new has not begun
// it any more, and hears when it can start.
func (w work) replan(ctx context.Context, v *wave, n *node, was rule.Item, e Edit) (err error) {
	switch {
	case was.State == "":
		err = w.becomes(ctx, n.id, n.State)
	case n.State != was.State:
		err = w.run(ctx, "update items set state = ?2, ready_at = null, told_at = null where id = ?1", n.id, n.State)
	}
	if n.State == rule.StateIdea && n.State != was.State {
		v.halts = append(v.halts, n.id)
	}
	if err == nil && e.First != nil {
		err = w.run(ctx, "update items set first = ? where id = ?", *e.First, n.id)
	}
	if err == nil && e.Needs != nil {
		v.needs = append(v.needs, n.id)
		err = w.newNeeds(ctx, n, e)
	}
	if err == nil {
		err = w.refresh(ctx, v, n.id)
	}
	if err == nil && n.State != was.State { // all the work in it can be finished already
		err = w.settled(ctx, v, n.id)
	}
	if err == nil && was.State == "" {
		err = w.settle(ctx, v, n.id)
	}
	return err
}

func (w work) newNeeds(ctx context.Context, n *node, e Edit) error {
	err := w.need(ctx, e.By, n.id, n.readers, e.Needs, "needs", nil)
	if err == nil {
		err = w.circle(ctx, knot{item: n.id})
	}
	if err == nil && n.Owner == e.By.Agent {
		err = w.run(ctx, "update items set begun_at = null where id = ?1 and begun_at is not null and exists(select 1 from needs where item = ?1 and met_at is null)", n.id)
	}
	return err
}

// rewords changes the words of an item, and deletes those that it had before where that was asked for.
func (w work) rewords(ctx context.Context, n node, was rule.Item, e Edit) (p Posted, err error) {
	if e.words() || n.State != was.State {
		p, err = w.reword(ctx, n, was, e)
	}
	if err == nil && e.Forget {
		p.Versions, err = w.forgets(ctx, n.id, e.By)
	}
	return p, err
}

// wording is a title with its text.
type wording struct{ title, text string }

// write puts new words into an item. In a document or work, also when it becomes one with them, those of before are kept.
func (w work) write(ctx context.Context, n *node, by rule.Who, had, now wording) (err error) {
	if n.Document { // one that becomes a document can bring a text along that was a message
		err = checkText(now.text, true)
	}
	if err == nil && n.holds && now != had {
		err = w.setAside(ctx, n.id, had.text)
	}
	if now != had {
		err = w.runIf(ctx, err, wipes, w.now)
	}
	return w.runIf(ctx, err, `update items set title = ?2, text = ?3, document = ?4, owner = ?5, keep = iif(?4, null, keep),
		saved_at = iif(?6, ?7, saved_at), saved_by = iif(?6, ?8, saved_by), title_by = iif(title <> ?2, ?8, title_by), text_by = iif(text <> ?3, ?8, text_by) where id = ?1`, n.id, now.title, now.text, n.Document, orNull(n.Owner), now != had, w.now, by.Agent)
}

// reword gives an item its new title and text, and makes it a document where it becomes one.
func (w work) reword(ctx context.Context, n node, was rule.Item, e Edit) (Posted, error) {
	var hadTitle, hadText string
	var writer int64
	_, err := scanned(ctx, w, []any{&hadTitle, &hadText, &writer}, `select title, text, coalesce(title <> ?2, 0) and coalesce(title_by, author) = 1 or coalesce(text <> ?3, 0) and coalesce(text_by, author) = 1
		from items where id = ?1`, n.id, e.Title, e.Text)
	if err != nil {
		return Posted{}, err
	}
	title, text := *cmp.Or(e.Title, &hadTitle), *cmp.Or(e.Text, &hadText)
	switch {
	case n.holds && title == "":
		return Posted{}, invalid("title", errcode.FieldRequired)
	case title == hadTitle && text == hadText && n.Document == was.Document:
		return Posted{}, nil
	}
	err = w.write(ctx, &n, e.By, wording{hadTitle, hadText}, wording{title, text})
	if err == nil {
		err = w.word(ctx, n.root)
	}
	if err != nil {
		return Posted{}, err
	}
	names := append(rule.Names(title), rule.Names(text)...)
	if n.holds {
		before := append(rule.Names(hadTitle), rule.Names(hadText)...)
		names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(before, name) })
	}
	calls, err := w.called(ctx, names)
	if err != nil {
		return Posted{}, err
	}
	news, cannot := rule.Event{By: e.By, Named: calls.who, Readers: n.readers}.Heard()
	if n.holds {
		news, err = w.redraft(ctx, n, e.By, writer, news)
	} else {
		news, err = w.rewrite(ctx, n, news)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.told(ctx, n.id, news, cannot, calls)
}

// word notes that something was said in a root.
func (w work) word(ctx context.Context, root int64) error {
	return w.run(ctx, "update items set said_at = ? where id = ?", w.now, root)
}

// redraft says who hears that a document or work was saved: of those it calls now who was not called in the state before,
// its owner, and quietly the user when they were the writer of that.
func (w work) redraft(ctx context.Context, n node, by rule.Who, writer int64, called []rule.News) ([]rule.News, error) {
	before, err := each[int64](ctx, w, "select agent from news where item = ? and why = ?", n.id, rule.Named)
	if err != nil {
		return nil, err
	}
	news := slices.DeleteFunc(called, func(c rule.News) bool { return slices.Contains(before, c.Agent) })
	if writer != rule.User {
		writer = n.Owner
	}
	for _, who := range slices.Compact([]int64{n.Owner, writer}) {
		if who != 0 && who != by.Agent && !slices.ContainsFunc(news, func(c rule.News) bool { return c.Agent == who }) {
			news = append(news, rule.News{Agent: who, Why: rule.Changed, Wakes: who == n.Owner})
		}
	}
	return news, w.forget(ctx, n.id, news)
}

// forget takes an item out of the inboxes of those who hear of it anew.
func (w work) forget(ctx context.Context, id int64, news []rule.News) error {
	agents := make([]int64, len(news))
	for i := range news {
		agents[i] = news[i].Agent
	}
	return w.run(ctx, forgetNews, id, list(agents))
}

// rewrite says who hears that a message was changed, of those it calls now.
func (w work) rewrite(ctx context.Context, n node, called []rule.News) ([]rule.News, error) {
	before, err := w.takeNews(ctx, n.id)
	if err != nil {
		return nil, err
	}
	news, kept := reread(before, called)
	for _, k := range kept {
		if err := w.addNews(ctx, n.id, k); err != nil {
			return nil, err
		}
	}
	return news, nil
}

// had is one who had an item in its inbox.
type had struct {
	rule.News
	read bool
}

// reread says who hears of a changed message: who had read it, as it reached them,
// and who is called in it now without having been woken by it. kept is what becomes
// of the news of the others, who find only the new text.
func reread(before []had, called []rule.News) (news, kept []rule.News) {
	for _, b := range before {
		i := slices.IndexFunc(called, func(n rule.News) bool { return n.Agent == b.Agent })
		switch {
		case i >= 0 && !b.Wakes:
			continue
		case i >= 0:
			called = slices.Delete(called, i, i+1)
		}
		if b.read {
			news = append(news, rule.News{Agent: b.Agent, Why: rule.Changed, Wakes: b.Wakes})
		} else {
			kept = append(kept, b.News)
		}
	}
	return append(news, called...), kept
}

// Drop takes a message back: its title and text are gone, and the answers of others stay. Who had
// read it hears that, as it reached them. Who had not never hears of it. A question is taken back in the same way,
// and keeps its words. A document loses nothing:
// see [work.dropDocument]. Work is dropped with all that is unfinished in it.
func (s *Store) Drop(ctx context.Context, by rule.Who, id int64, reason string) (Posted, error) {
	if err := maybeLine("why", reason); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.reached(ctx, by, id)
		if err == nil {
			err = n.refuse(n.Drop(by, w.time()), by, w.time())
		}
		switch {
		case err != nil:
		case n.Document:
			return w.dropDocument(ctx, n, by, reason)
		case n.State != "":
			return w.dropWork(ctx, n, by, reason)
		}
		if err != nil {
			return Posted{}, err
		}
		return w.takeBack(ctx, n, by, reason)
	})
}

func (w work) takeBack(ctx context.Context, n node, by rule.Who, reason string) (Posted, error) {
	v := &wave{by: by}
	words := "title = '', text = '', "
	var err error
	if n.Asks {
		words = "" // what somebody has answered says nothing without them
	} else {
		err = w.run(ctx, wipes, w.now)
	}
	err = w.runIf(ctx, err, "update items set taken_back_at = ?2, "+words+changedNow+" where id = ?1", n.id, w.now, by.Agent, nil, nil)
	if err == nil && n.Asks {
		err = w.note(ctx, n.id, by, "dropped", reason)
		if err == nil {
			err = w.runIf(ctx, w.closes(ctx, v, n.id), "update items set result = ? where id = ?", orNull(reason), n.id)
		}
	}
	if to := cmp.Or(n.answers, n.parent); err == nil && to != 0 { // it can have been an answer
		err = w.said(ctx, v, to, n.Author.Agent)
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	if err != nil {
		return Posted{}, err
	}
	news, err := w.recall(ctx, n.id)
	if err != nil {
		return Posted{}, err
	}
	if n.Asks && !by.Is(n.Author) { // the user has done it
		news = slices.DeleteFunc(news, func(h rule.News) bool { return h.Agent == n.Author.Agent })
		news = append(news, rule.News{Agent: n.Author.Agent, Why: rule.Dropped, Wakes: true})
	}
	return w.tell(ctx, v, n.id, n.root, news, people{})
}

// dropDocument leaves a document to nobody. It is a message from now on, so it ends some time after
// the last word, and this is one. Until then everybody who can read it still can, and whoever takes
// it brings it back. Who had read it hears of it, and who had it.
func (w work) dropDocument(ctx context.Context, n node, by rule.Who, reason string) (Posted, error) {
	err := w.run(ctx, "update items set state = 'dropped', result = ?6, finished_at = ?2, owner = null, free_at = null, "+changedNow+" where id = ?1",
		n.id, w.now, by.Agent, nil, nil, orNull(reason))
	if err == nil {
		err = w.note(ctx, n.id, by, "dropped", reason)
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	owner := n.hears(by, rule.Dropped)
	if err == nil {
		err = w.forget(ctx, n.id, append(owner, rule.News{Agent: by.Agent}))
	}
	if err != nil {
		return Posted{}, err
	}
	news, err := w.rewrite(ctx, n, nil)
	if err != nil {
		return Posted{}, err
	}
	for i := range news {
		news[i].Why = rule.Dropped
	}
	return w.tell(ctx, &wave{by: by}, n.id, n.root, append(owner, news...), people{})
}

// note writes down what somebody did with an item, or nobody when it came by itself, and what the user said with it: that stays,
// whatever is said after it. What an agent said is the result of the item, and nothing else.
func (w work) note(ctx context.Context, item int64, by rule.Who, what, words string) error {
	if by.Agent != rule.User {
		words = ""
	}
	return w.run(ctx, "insert into moves(item, happened_at, who, what, words) values(?, ?, ?, ?, ?)", item, w.now, orNull(by.Agent), what, words)
}

// recall takes a message out of every inbox, and says who hears of that.
func (w work) recall(ctx context.Context, id int64) (news []rule.News, err error) {
	before, err := w.takeNews(ctx, id)
	for _, b := range before {
		if b.read {
			news = append(news, rule.News{Agent: b.Agent, Why: rule.TakenBack, Wakes: b.Wakes})
		}
	}
	if err != nil {
		return nil, err
	}
	return news, w.run(ctx, "delete from news where item = ?", id)
}

// reached is an item that one who acts can read. A question that it lies in is closed before anything else happens, when its
// time is over.
func (w work) reached(ctx context.Context, by rule.Who, id int64) (node, error) {
	if _, err := w.speaker(ctx, by); err != nil {
		return node{}, err
	}
	n, err := w.item(ctx, by.Agent, id)
	if err != nil {
		return n, err
	}
	over, err := each[int64](ctx, w, overAbove, id, w.now)
	for _, q := range over {
		if err == nil {
			err = w.questionEnds(ctx, q)
		}
	}
	if err != nil || len(over) == 0 {
		return n, err
	}
	return w.item(ctx, by.Agent, id)
}

// takeNews takes an item out of the inboxes of all who can still come back, and says
// how they had it.
func (w work) takeNews(ctx context.Context, id int64) ([]had, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (h had, err error) {
		err = r.Scan(&h.Agent, &h.Why, &h.Wakes, &h.read)
		return h, err
	}, takeNews, id, w.now)
}

const (
	// changedNow is what every change of an item leaves behind: a state that it never was in.
	changedNow = "revision = revision + 1, changed_at = ?2, changed_by = ?3, changed_from = ?4, attempt = ?5"
	lastChange = `select i.revision || '-' || (select mark from clock), coalesce(i.changed_from, ''), coalesce(i.attempt, ''), a.name, coalesce(i.changed_at, i.created_at)
		from items i join agents a on a.id = coalesce(i.changed_by, i.author) where i.id = ?`
	takeNews = `delete from news where item = ?1 and agent in (select id from agents where ended_at is null or ends_at > ?2)
		returning agent, why, wakes, printed_at is not null`
	forgetNews = "delete from news where item = ?1 and agent in (select value from json_each(?2))"
)
