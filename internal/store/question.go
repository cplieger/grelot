//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Ask makes a question of an item. Without Who it says anew when one ends that is there already.
type Ask struct {
	Who     []string      // agents by name, or the user alone, or just [rule.All]
	Choices []string      // of a vote
	Rows    int           // of a vote, 1 when it is 0
	Closes  time.Duration // how long agents have time from now on, [rule.QuestionLasts] when it is 0
	Enough  int           // whoever asks hears when so many have answered
}

// Question is what one sees of a question.
type Question struct {
	Closes  time.Time // zero while nothing says so
	Closed  time.Time
	Choices []string
	Asked   []Asked
	Rows    int
	Enough  int
}

// Asked is one of those who were asked.
type Asked struct {
	At     time.Time // of the newest answer that counts, zero without any
	Name   string
	Chosen []string // for each row, empty where nothing was chosen
	Waits  bool     // the question waits for them. For the user it does again when somebody has said something to them since
}

// check looks at what somebody asks, when they do. other says that the item is meant to be something else too.
func (a *Ask) check(other bool) error {
	switch {
	case a == nil:
		return nil
	case other:
		return invalid("ask", errcode.FieldDuplicate)
	case a.Closes < 0:
		return invalid("closes_ms", errcode.FieldMalformed)
	case a.Enough < 0:
		return invalid("closes_after", errcode.FieldMalformed)
	case a.Rows < 0 || a.Rows > rule.MaxRows:
		return tooLong("rows", rule.MaxRows, errcode.RangeItems)
	case a.Rows > 0 && a.Choices == nil:
		return invalid("rows", errcode.FieldUnknown)
	case len(a.Who) == 0 && a.Choices != nil:
		return invalid("choices", errcode.FieldUnknown)
	}
	return a.checkChoices()
}

func (a *Ask) checkChoices() error {
	switch n := len(a.Choices); {
	case n > rule.MaxChoices:
		return tooLong("choices", rule.MaxChoices, errcode.RangeItems)
	case a.Choices != nil && n < rule.MinChoices:
		return invalid("choices", errcode.FieldRequired)
	}
	for i, c := range a.Choices {
		field := fmt.Sprintf("choices[%d]", i)
		if err := oneLine(field, c, rule.MaxChoice); err != nil {
			return err
		}
		switch {
		case strings.TrimSpace(c) != c, strings.Contains(c, ","): // a comma parts one row from the next
			return invalid(field, errcode.FieldMalformed)
		case slices.Contains(a.Choices[:i], c):
			return invalid(field, errcode.FieldDuplicate)
		}
	}
	return nil
}

// turns says whether by can make a question of a message now, or say of an open one when it closes.
func (a *Ask) turns(n *node, by rule.Who, now time.Time) error {
	switch {
	case n.Ended:
		return refuse(WasClosed, Facts{})
	case n.Asks && len(a.Who) > 0: // whoever is asked stays the same
		return refuse(NoMessage, Facts{})
	case n.Asks:
		return nil
	case len(a.Who) == 0:
		return invalid("ask", errcode.FieldRequired)
	}
	err := n.refuse(cmp.Or(n.Become(by), n.Change(by, now)), by)
	n.Asks = true
	return err
}

// asks makes a question of an item, and gives those who are asked. They stay the same from then on.
func (w work) asks(ctx context.Context, by rule.Who, id, root int64, readers rule.Readers, a *Ask, calls *people) ([]int64, error) {
	who, err := w.toAsk(ctx, by, root, readers, a, calls)
	depth, _, depthErr := one[int](ctx, w, "select depth from items where id = ?", id)
	user := slices.Contains(who, rule.User)
	switch {
	case cmp.Or(err, depthErr) != nil:
		return nil, cmp.Or(err, depthErr)
	case depth == rule.MaxDepth: // its answers lie in it
		return nil, refuse(TooDeep, Facts{Field: "ask", Most: rule.MaxDepth})
	case len(who) == 0:
		return nil, refuse(NobodyThere, Facts{Field: "ask"})
	case user && len(who) > 1:
		return nil, invalid("ask", errcode.FieldMalformed)
	case user && (a.Closes != 0 || a.Enough != 0):
		return nil, invalid("closes_ms", errcode.FieldUnknown)
	}
	var choices, closes any
	rows := a.Rows
	if a.Choices != nil {
		choices, rows = list(a.Choices), max(rows, 1)
	}
	if !user {
		closes = w.now + millis(cmp.Or(a.Closes, rule.QuestionLasts))
	}
	err = w.run(ctx, "update items set asks = 1, choices = ?2, rows = ?3, closes_at = ?4, closes_after = ?5 where id = ?1", id, choices, orNull(rows), closes, orNull(a.Enough))
	if err == nil {
		err = w.run(ctx, "insert into asked(item, who) select ?, value from json_each(?)", id, list(who))
	}
	return who, err
}

// toAsk are certain agents who can read the question, or all who follow its place or work there.
func (w work) toAsk(ctx context.Context, by rule.Who, root int64, readers rule.Readers, a *Ask, calls *people) (who []int64, err error) {
	if slices.Equal(a.Who, []string{rule.All}) {
		e, err := w.atPlace(ctx, root)
		if err != nil {
			return nil, err
		}
		return each[int64](ctx, w, "select id from agents where id in (select value from json_each(?)) and id > 1 and id <> ? and ended_at is null order by name",
			list(slices.Concat(e.Sent, e.Follow, e.Paths)), by.Agent)
	}
	for i, name := range a.Who {
		c, err := w.called(ctx, []string{name})
		switch field := fmt.Sprintf("ask[%d]", i); {
		case err != nil:
			return nil, err
		case len(c.who) == 0:
			return nil, refuse(NoAgent, Facts{Field: field})
		case !readers.Can(c.who[0].Agent):
			return nil, refuse(CannotRead, Facts{Field: field})
		}
		calls.join(c)
		if agent := c.who[0].Agent; !slices.Contains(who, agent) && !by.Is(rule.Who{Agent: agent}) {
			who = append(who, agent)
		}
	}
	return who, nil
}

// answer is what somebody says to an item, where that is a question: for each row what they choose in a vote, and
// whether the one who asked waits for several like it. What nobody was asked for, or comes too late, is a word like
// any other. A choice is refused then.
func (w work) answer(ctx context.Context, to *node, by rule.Who, choice string) (chosen []string, counts bool, err error) {
	var q struct {
		choices string
		rows    int
		asked   bool
	}
	_, err = scanned(ctx, w, []any{&q.choices, &q.rows, &q.asked}, `select coalesce(choices, '[]'), coalesce(rows, 0),
		exists(select 1 from asked where item = ?1 and who = ?2) from items where id = ?1 and asks = 1`, to.id, by.Agent)
	if err != nil {
		return nil, false, err
	}
	var choices []string
	if q.choices != "" {
		err = json.Unmarshal([]byte(q.choices), &choices)
	}
	switch {
	case err != nil:
	case choice == "":
		return nil, q.asked && !to.Ended && len(choices) == 0 && by.Agent != rule.User, nil
	case len(choices) == 0:
		err = refuse(NoVote, Facts{})
	case to.Ended:
		err = refuse(WasClosed, Facts{})
	case !q.asked:
		err = refuse(NotAsked, Facts{})
	default:
		var ok bool
		if chosen, ok = rule.Choose(choice, choices, q.rows); !ok {
			err = &Error{Code: NoChoice, Choices: choices, Rows: q.rows}
		}
	}
	return chosen, by.Agent != rule.User, err
}

// said works out anew who has answered, after somebody said something to an item or took it back: an agent answers the
// question that it says something to, and the user each that this lies in.
func (w work) said(ctx context.Context, v *wave, to, who int64) error {
	_, ids, err := w.above(ctx, to)
	if err != nil {
		return err
	}
	type asked struct{ question, who int64 }
	all, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (a asked, err error) {
		err = r.Scan(&a.question, &a.who)
		return a, err
	}, openAbove, list(ids), to, who)
	for _, a := range all {
		if err == nil {
			err = w.recount(ctx, v, a.question, a.who)
		}
	}
	return err
}

// recount reads all that one who was asked has said to a question, in its order: a later answer takes the place of the
// rows that it names. The question waits for the user until the last word in it is theirs, and closes some time after that.
// What they have answered stays all the same. Whoever asked agents hears when all have answered, or as many as they wanted.
func (w work) recount(ctx context.Context, v *wave, question, who int64) error {
	before, _, err := w.askedIn(ctx, question)
	if err != nil {
		return err
	}
	at, chosen, err := w.answersOf(ctx, question, who, before.vote)
	waits := at == nil
	if err == nil && who == rule.User {
		var last bool
		var word any
		_, err = scanned(ctx, w, []any{&last, &word}, lastIn, question)
		if !before.vote {
			at = word
		}
		waits = at == nil || !last
		if err == nil {
			err = w.run(ctx, "update items set closes_at = iif(?2, null, ?3) where id = ?1", question, waits, w.now+millis(rule.QuestionLasts))
		}
	}
	var choice any
	if chosen != nil {
		choice = list(chosen)
	}
	if err == nil {
		err = w.run(ctx, "update asked set answered_at = ?3, choice = ?4, waits = ?5 where item = ?1 and who = ?2", question, who, at, choice, waits)
	}
	if err != nil || who == rule.User { // the user's word has woken who asked
		return err
	}
	now, author, err := w.askedIn(ctx, question)
	why := now.News(before.Answers)
	if err != nil || why == "" {
		return err
	}
	err = w.run(ctx, "update items set all_at = iif(?2, ?3, all_at), enough_at = iif(?2, enough_at, ?3) where id = ?1", question, why == rule.AllAnswered, w.now)
	if err == nil {
		_, err = w.hears(ctx, v, question, author, why)
	}
	return err
}

// answersOf is what the answers of one who was asked come to, and when the newest was given, nil without any.
func (w work) answersOf(ctx context.Context, question, who int64, vote bool) (at any, chosen []string, err error) {
	err = sqlitestore.Each(ctx, w, func(r *sql.Rows) error {
		var when int64
		var choices sql.Null[string]
		scanned := r.Scan(&when, &choices)
		if scanned != nil || vote && !choices.Valid {
			return scanned
		}
		at = when
		var rows []string
		if choices.Valid {
			scanned = json.Unmarshal([]byte(choices.V), &rows)
		}
		if chosen == nil {
			chosen = rows
		}
		for i, c := range rows {
			chosen[i] = cmp.Or(c, chosen[i])
		}
		return scanned
	}, answersOf, question, who)
	return at, chosen, err
}

type asking struct {
	rule.Asked
	vote bool
	user bool // it is the one who was asked
}

// askedIn is how a question stands, and who asked.
func (w work) askedIn(ctx context.Context, question int64) (a asking, author int64, err error) {
	var closes, all, enough maybe
	_, err = scanned(ctx, w, []any{&author, &a.vote, &closes, &all, &enough, &a.Enough, &a.All, &a.Answers, &a.user}, askedIn, question)
	a.Closes, a.ToldAll, a.ToldEnough = closes.Time, all.Time, enough.Time
	return a, author, err
}

// questionEnds closes a question when its time is over. The clock looks once a minute, and whoever does something with one
// in between comes here first: see [work.reached].
func (w work) questionEnds(ctx context.Context, id int64) error {
	over, _, err := one[bool](ctx, w, "select coalesce(closed_at is null and closes_at <= ?, 0) from items where id = ?", w.now, id)
	if err != nil || !over {
		return err
	}
	a, author, err := w.askedIn(ctx, id)
	v := &wave{}
	if err == nil {
		err = w.closes(ctx, v, id)
	}
	if err == nil && !a.user && !a.JustTold() {
		_, err = w.hears(ctx, v, id, author, rule.Ended)
	}
	if err == nil {
		err = w.starts(ctx, v)
	}
	if err != nil {
		return err
	}
	w.happened("items.question.ended", "item_id", id)
	return w.reckonAll(ctx, "select root from items where id = ?", id)
}

// closes ends an open question. That is a word in its root, and work that needs it goes on.
func (w work) closes(ctx context.Context, v *wave, id int64) error {
	err := w.run(ctx, "update items set closed_at = ?2 where id = ?1", id, w.now)
	if err == nil {
		err = w.run(ctx, "update items set said_at = ? where id = (select root from items where id = ?)", w.now, id)
	}
	if err != nil {
		return err
	}
	return w.turned(ctx, v, id)
}

// closed ends a question for the one who asked, or says what came of one that is over. All who were asked find that in
// their inbox. What the user says to somebody else's question with it is an answer of theirs.
func (w work) closed(ctx context.Context, n *node, h Hand) (Posted, error) {
	v := &wave{by: h.By}
	result := h.Result
	if !h.By.Is(n.Author) {
		p, err := w.reply(ctx, Reply{By: h.By, To: n.id, Text: h.Result})
		if err != nil {
			return Posted{}, err
		}
		v.posted.also(p)
		result = ""
	}
	err := w.runIf(ctx, w.note(ctx, n.id, h.By, "done", result), "update items set result = coalesce(?, result) where id = ?", orNull(result), n.id)
	if err == nil && !n.Ended {
		err = w.closes(ctx, v, n.id)
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	asked, askedErr := each[int64](ctx, w, "select who from asked where item = ? and who <> ?", n.id, h.By.Agent)
	var news []rule.News
	for _, who := range asked {
		news = append(news, rule.News{Agent: who, Why: rule.Closed})
	}
	if err = cmp.Or(err, askedErr); err == nil { // who closes it has not to hear any more that its time is over
		err = w.forget(ctx, n.id, append(news, rule.News{Agent: h.By.Agent}))
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tell(ctx, v, n.id, n.root, news, people{})
}

// reasks makes a question of a message, or says anew when one ends.
func (w work) reasks(ctx context.Context, v *wave, n *node, was rule.Item, a *Ask) error {
	if was.Asks {
		q, _, err := w.askedIn(ctx, n.id)
		if err != nil {
			return err
		}
		if q.user {
			return invalid("closes_ms", errcode.FieldUnknown)
		}
		return w.run(ctx, "update items set closes_at = iif(?2 = 0, closes_at, ?3 + ?2), closes_after = coalesce(?4, closes_after), enough_at = iif(?4 is null, enough_at, null) where id = ?1", n.id, millis(a.Closes), w.now, orNull(a.Enough))
	}
	who, err := w.asks(ctx, v.by, n.id, n.root, n.readers, a, &people{old: map[int64]string{}})
	if err == nil {
		err = w.word(ctx, n.root)
	}
	if err != nil {
		return err
	}
	news := make([]rule.News, len(who))
	for i, agent := range who {
		news[i] = rule.News{Agent: agent, Why: rule.Asks, Wakes: true}
	}
	return w.spread(ctx, v, n.id, news)
}

const (
	overQuestions = "select id from items indexed by items_closes where closes_at <= ? and closes_at is not null and closed_at is null limit 1000"
	// overAbove are the questions that ?1 lies in, itself too, whose time is over at ?2.
	overAbove = `with recursive up(id, parent) as (select id, parent from items where id = ?1 union all select p.id, p.parent from up cross join items p on p.id = up.parent)
		select q.id from up cross join items q on q.id = up.id where q.asks = 1 and q.closed_at is null and q.closes_at <= ?2`
	openAbove = `select q.id, a.who from items q cross join asked a on a.item = q.id
		where q.id in (select value from json_each(?1)) and q.asks = 1 and q.closed_at is null and (a.who = 1 or q.id = ?2 and a.who = ?3)`
	answersOf = "select created_at, choices from items indexed by items_answers where answers = ?1 and author = ?2 and taken_back_at is null order by id"
	// lastIn says whether the last word in a question is one of the user, and when their newest was said.
	lastIn = `with recursive lies(id) as (select id from items where parent = ?1 union select id from items where answers = ?1
			union select c.id from lies cross join items c on c.parent = lies.id)
		select coalesce(max(i.id) = max(i.id) filter (where i.author = 1), 0), max(i.created_at) filter (where i.author = 1) from lies cross join items i on i.id = lies.id where i.taken_back_at is null`
	askedIn = `select q.author, q.choices is not null, q.closes_at, q.all_at, q.enough_at, coalesce(q.closes_after, 0), count(*), count(a.answered_at), max(a.who = 1)
		from items q cross join asked a on a.item = q.id where q.id = ?`
	// waitsForMe says of an item i that ?1 is asked in it, and the question waits for the answer.
	waitsForMe = "i.asks = 1 and i.closed_at is null and exists(select 1 from asked q where q.item = i.id and q.who = ?1 and q.waits = 1)"
	// questionOf is a question i as [Item.asked] reads it.
	questionOf = `iif(i.asks = 0 and i.rows is null, '', json_object('Choices', json(i.choices), 'Rows', coalesce(i.rows, 0), 'Closes', i.closes_at, 'Enough', coalesce(i.closes_after, 0), 'Closed', i.closed_at,
			'Asked', json((select json_group_array(json_object('Name', g.name, 'At', q.answered_at, 'Waits', q.waits, 'Chosen', json(q.choice)) order by g.name) from asked q cross join agents g on g.id = q.who where q.item = i.id))))`
)

// asked takes a question as the query gives it. One whose time is over is closed, also before the clock has come by.
func (i *Item) asked(question string, now int64) error {
	if question == "" {
		return nil
	}
	var q struct {
		Closes, Closed *int64
		Choices        []string
		Asked          []struct {
			At     *int64
			Name   string
			Chosen []string
			Waits  int
		}
		Rows, Enough int
	}
	err := json.Unmarshal([]byte(question), &q)
	if q.Closed == nil && q.Closes != nil && *q.Closes <= now {
		q.Closed, i.facts.Ended = q.Closes, true
	}
	i.Question = &Question{Closes: when(q.Closes), Closed: when(q.Closed), Choices: q.Choices, Rows: q.Rows, Enough: q.Enough}
	for _, a := range q.Asked {
		i.Question.Asked = append(i.Question.Asked, Asked{At: when(a.At), Name: a.Name, Chosen: a.Chosen, Waits: a.Waits == 1 && q.Closed == nil})
	}
	return err
}

// when is a time of an answer in JSON, zero for none.
func when(ms *int64) time.Time {
	if ms == nil {
		return time.Time{}
	}
	return at(*ms)
}

// Asking is a question that waits for the user.
type Asking struct {
	At, Said time.Time // when it was asked, and when the last word was said to it
	Title    string
	ID       int64
	Last     int64 // the number of the newest answer, that of the question without any
	Revision int64 // of the words of the question
}

// Asked are the questions that wait for the user, for a call that only reads.
func (s *Store) Asked(ctx context.Context) ([]Asking, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]Asking, error) { return AskedOfUser(ctx, w) })
}

// AskedOfUser are the questions that wait for the user, the oldest first.
func AskedOfUser(ctx context.Context, q sqlitestore.Queryer) ([]Asking, error) {
	return sqlitestore.All(ctx, q, func(r *sql.Rows) (a Asking, err error) {
		var asked, said maybe
		err = r.Scan(&a.ID, &a.Title, &asked, &a.Revision, &a.Last, &said)
		a.At, a.Said = asked.Time, said.Time
		return a, err
	}, askedOfUser, rule.User)
}

const askedOfUser = `select i.id, iif(i.title <> '', i.title, substr(i.text, 1, 200)), i.created_at, i.revision, l.id, l.created_at
	from asked q cross join items i on i.id = q.item join items l on l.id = coalesce((select max(id) from items where parent = i.id), i.id)
	where q.who = ? and q.waits = 1 and i.closed_at is null order by i.id`
