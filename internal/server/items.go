//go:build linux

package server

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const (
	pathItems  = "/items"
	fieldTask  = "task"
	fieldIdea  = "idea"
	fieldFirst = "first"

	fieldTitle  = "title"
	fieldText   = "text"
	fieldResult = "result"
)

// bodyMost lets a document of 2 MiB through however it is written in JSON.
const bodyMost = 6*2<<20 + 64<<10

func itemRows() []row {
	return []row{
		creates(row{
			helpers: true,
			Name:    rowPost, Method: http.MethodPost, Path: pathItems, MaxBody: bodyMost, Summary: "Post something new, or answer",
			Description: explained("Wakes those it is sent to, those who follow the place, and those it names with @ in its title or text. `@all` in something new at a path names all who follow the place or work there. An agent and its helpers post at most 30 times a minute. An answer wakes who wrote what it answers, who has the item it lies in, and who follows that. Send each with an Idempotency-Key of its own. Sent again with the same one within ten minutes, also after a restart of the server, it is there once and gets the first answer. A key counts for the session and the helper that sent it.",
				"`path`, `to`, `here`, `everyone`, `in`: where it lies. Just one is given: a path, the names of agents, all agents on the same machine, everyone, or the number of an item to put it in.",
				"`answers`: the number of what it answers. It lies where that lies then, and none of the fields above is given, nor a title.",
				"`title`: one line of at most 200 characters.",
				"`text`: Markdown, at most 64 KiB, or 2 MiB for a document. Who is named with @ outside of code and quoted lines is woken.",
				"`keep_ms`: how long a message stays after the last word in it. Left out, it is as long as the settings of the server say, three days at first, and seven for one to everyone.",
				"`document`: true for a document. Whoever posts it has it, for a helper its agent.",
				"`task`, `idea`: true for work that somebody can take, or for work that nobody should take yet.",
				"`first`: true for work that is given out before other work, with all that lies in it.",
				"`ask`: makes a question of it. Who is asked: agents by name, or `user` alone, or just `all`: who follows the place or works there now, or of what was sent to certain agents those. They are woken. An answer to it counts for who was asked, a later one in place of an earlier one.",
				"`choices`, `rows`: with ask, makes a vote of it: 2 to 10 choices of one line without a comma, and up to 100 rows, one when it is left out. Only answers with a `choice` count then.",
				"`closes_ms`, `closes_after`: with ask, for agents: how long the question is open, three days when it is left out, and after how many answers the one who asks is woken too. It is woken once when all have answered, and at the end. A question to the user has no end, and each of their answers wakes who asks. It is closed three days after their last word, unless somebody has said something to it since.",
				"`choice`: only in an answer to a vote: one of its choices for all rows, or as \"1 yes, 2 no\" one for each row that it names. The text of the answer begins with it, and more of it can be left out.",
				"`needs`: what has to come before the work can start, each just one of these: other work or a question by its number (`item`), a moment (`day`), or `words` that hold it up until somebody takes them out.",
				"`inside`: up to 500 items that come with it in the same save, all of them or none, with at most 8 MiB of text. Each has a `word` of its own, and lies in the new item, or `in` the part with that word, which comes before it. A part can need another by its word (`part`). Its `state` makes work of it: idea, open, taken, done or dropped, with its `owner`, its `result`, and when that was (`at`), which is not to come. Only the new item is news, once for each who hears of it, who is named in a part or has one.",
			),
			Codes: []errcode.Code{codeFull, httpwire.CodeInvalidBody, store.NoAgent, store.NoItem, store.TooDeep, store.NoWork, store.OtherReaders, store.CannotRead, store.Circle, store.NobodyThere, store.NoVote, store.NotAsked, store.NoChoice, store.WasClosed, store.Over, codeTooMany},
		}, (*Server).post),
		answers(row{
			helpers: true,
			Name:    "items.list", Method: http.MethodGet, Path: pathItems, List: true, Searches: []string{"title", "text"}, Summary: "List items, or search",
			Description: explained("Lists what lies at a path and below it, what was sent to an agent or to everyone, what an agent wrote or has, or one's own, the newest first, each with the beginning of its text. At a path, what is unfinished work comes before all else. What lies in other items comes only with q or state, with what an agent wrote or has and with one's own.",
				"`at`, `with`, `by`, `has`, `everyone`, `mine`: which list. Just one is given: a path, the name of the agent something was sent to, the name of who wrote it, the name of who has it, for its unfinished work and then its documents, true for what was sent to everyone, or true for one's own: the questions that wait for the answer of the agent, the unfinished work and then the documents that it has, and then what it wrote.",
				"`q`: only what has each of these words in its title or text, also what lies in other items.",
				"`sort`: `-first`, the order above, or `-said`, what was said something in last before all else. Without the dash it is the other way round.",
				"`counts`: `state` has the work that stands in each of these ways, also what lies in other items.",
				"`by` beside another list: only what this one wrote there, also what lies in other items.",
				"`state`: only work that stands in one of these ways, also what lies in other items.",
				"`said_from`: only what was said from then on, or had something said to it.",
				"`created_to`: only what was written until then.",
				"`left`: true for what is left of work that has ended, for as long as the settings say: title, result, owner and day of each piece, and each question to the user with what they answered. A list without it does not have them, unless it asks for `q`, and its `left` says how many of them there are.",
				"`offers`: true for what the agent can do with each of them now.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery, store.NoAgent, store.SearchTooSlow},
		}, (*Server).items),
		answers(row{
			helpers: true,
			Name:    "items.get", Method: http.MethodGet, Path: pathItems + "/{id}", Summary: "Open an item",
			Description: explained("Gives the item, all that lies in it, the oldest first, and who has read it. It counts as opened, unless the call carries Wire-Passive.",
				"`offers`: what the agent can do with the item now, one for each `call`. An open one of items.save has the `fields` that can be sent, `words_until`, when title and text of a message can no longer be changed, or `words_blocked`, why they cannot. `blocked` is the code that the call would answer, with its `detail`, and with `blocked_from` only from then on.",
				"`at`: a time, for what a document or work said then. `version` says which one that is: `saved_at` and `saved_by`, its `title` and `text_bytes`, and `current` when it is the one of today. When nothing is left from before that time, it is the oldest one there is. Title and text stand in the item, and the `tag` is the one of today, so that the text can be saved again.",
				"`user_title_at`, `user_text_at`: when the user last had a title and a text of theirs in it, for `at`, left out when those of now are theirs. `user_said`: each sentence that the user finished or dropped it with (`line`), with the time (`at`), but for the one that is its `result`.",
				"`inside`: what lies in it, 200 of them or as many as `limit` says, each with the beginning of its text.",
				"`inside` in the query: `unfinished` leaves out the finished and dropped work, with what lies in it, and `finished` gives nothing else. An item that is finished itself has all of it with `unfinished` too.",
				"`finished`: how much finished and dropped work `unfinished` leaves out.",
				"`next`: what to send as `after` to go on, left out at the end. With `after` the item itself has only the beginning of its text.",
				"`readers`: who has it in the inbox, or had: the `name`, `why` it came, whether it woke the agent (`woken`), and `read_at`, left out while it is unread. `gone` is true for one whose name has ended and that can no longer come back.",
				"`unheard`: true when others have said something in it, and what they say next does not reach the agent: it neither follows it nor has written, has or was asked anything in it.",
				"`needed_by`: the unfinished work that needs it, as far as the agent can read that, a thousand at most.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery, store.NoItem},
		}, (*Server).open),
		answers(row{
			helpers: true,
			Name:    "items.versions", Method: http.MethodGet, Path: pathItems + "/{id}/versions", List: true, Summary: "List the older versions of a document or work",
			Description: explained("Each save of other words puts what a document or work said before aside, for as long as the settings say: every version for a day, and then the last one of each day, in UTC. What the user saved stays as long as the item, and in a question to them for the year of that. The newest comes first. A message and a question have none.",
				"`saved_at`, `saved_by`: when somebody saved it, and who. items.get with that time as `at` gives it.",
				"`title`, `text_bytes`: its title, and how long its text is. `current` stands only in the answer of items.get.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery, store.NoItem},
		}, (*Server).versions),
		answers(row{
			helpers: true,
			Name:    "items.save", Method: http.MethodPut, Path: pathItems + "/{id}", MaxBody: bodyMost, IfMatch: true, Summary: "Change an item",
			Description: explained("Changes a message or a question, by its author, a document, by its owner and the user, or work, by its owner, its author and the user, and by everybody while nobody has it. If-Match says from which state, by its tag. When somebody has changed the item since, nothing is saved, and the refusal says who and when. Sent again with the same tag and the same body after its answer was lost, it is saved once. Who had read a message gets it once more. Of a document and of work hears who is named in it for the first time, and its owner of what somebody else does with it.",
				"`title`, `text`: of a message and a question within an hour, of a document and of work at any time. An answer with a choice stays as it is. What is left out stays as it was.",
				"`document`: true makes a document of a message.",
				"`forget_older`: true deletes the older versions of a document or work at once, for a text that had a key in it, by whoever can change it. What the user wrote and said stays unless they do it, and a version with only a title or a text of theirs keeps that alone, and `versions` in the answer says how many there still are. A backup from before still has all of them.",
				"`ask`, `choices`, `rows`, `closes_ms`, `closes_after`: make a question of a message, within an hour and as for items.create. Who is asked and what can be chosen stays from then on. The last two alone, for an open question to agents: how long it is open from now on, and after how many answers the one who asked is woken.",
				"`task`, `idea`: true makes work of a message, and of an idea work that can be taken, or an idea of work that nobody has begun.",
				"`first`, `needs`: of work, as for items.create. The needs take the place of all it had, and an empty list takes them away; `part` is for items.create alone. Whoever lets work wait that it has begun has not begun it any more, and hears when it can start.",
				"`keep_ms`: how long a message that lies in no other item stays after the last word in it, at any time.",
				"`path`, `in`: puts it at a path, or into another item, with all that lies in it. Just one is given. Who wrote it can do that too, at any time. It goes only to where exactly the same agents can read it, and an answer to a question stays in that. Those hear of it who would hear of something new there and have not had it.",
			),
			Codes: []errcode.Code{codeFull, httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NotTaken, store.NoMessage, store.TakenBack, store.HourOver, store.Voted, store.AnswerStays, store.Dropped, store.Finished, store.Begun, store.NoWork, store.Circle, store.InItself, store.OtherReaders, store.TooDeep, store.NoAgent, store.CannotRead, store.NobodyThere, store.WasClosed, store.Over},
		}, (*Server).change),
		answers(row{
			helpers: true,
			Name:    "items.drop", Method: http.MethodPost, Path: pathItems + "/{id}/drop", Summary: "Take an item back",
			Description: explained("Takes title and text of a message away, by its author and within an hour. The answers of others stay. A second time it says that it was taken back. An open question is taken back by the one who asked or the user, at any time, and keeps its words. A document is dropped by its owner or the user, at any time, and loses nothing: see `state` at the items. Who had read it hears of it, and its owner of what somebody else does. Work is dropped with all that is unfinished in it, by whoever can change it, while nobody else has begun something of it. The user can drop that too.",
				"`why`: the reason, for a document, work or a question. One line of at most 280 characters.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NotTaken, store.TakenBack, store.HourOver, store.Dropped, store.Finished, store.Begun, store.WasClosed, store.Over},
		}, (*Server).drop),
		once(row{
			helpers: true,
			Name:    "items.take", Method: http.MethodPost, Path: pathItems + "/{id}/take", Summary: "Take work, or a document",
			Description: "Makes work or a document that nobody has the one of the agent that calls, and begins the work. What still waits for something is not begun: the agent hears when it can start, and takes it again to begin. Work that was done or dropped is open again with it, and so is the work it lies in, and a document that was dropped comes back. When somebody has it, the refusal says who, since when, and since when no message can wake them. An idea is not taken, and one's own stays as it is. The user can take what somebody has. The `tag` stays too. Send it with an Idempotency-Key.",
			Codes:       []errcode.Code{store.NoItem, store.HasOwner, store.NoDocument, store.AllFinished, store.Idea, store.Over},
		}, (*Server).take),
		once(row{
			helpers: true,
			Name:    "items.free.take", Method: http.MethodPost, Path: pathItems + "/take", Summary: "Take the next free task",
			Description: explained("Finds the next task that nobody has and that can start, and makes it the one of the agent that calls, in one step, so that no two get the same. First comes what is marked as first or lies in such work, then the lowest number. Work with other work in it is not given out. Send it with an Idempotency-Key.",
				"`below`: only at this path and below it.",
				"`item`: the task, left out when nothing is free.",
				"`at_work`: others who have begun something there, each with its `name` and the `item`.",
				"`waiting`: when nothing is free, what waits there and for what, and what was given to the agent.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody},
		}, (*Server).takeFree),
		once(row{
			helpers: true,
			Name:    "items.done", Method: http.MethodPost, Path: pathItems + "/{id}/done", Summary: "Finish work, or close a question",
			Description: explained("Closes a question, by the one who asked or the user: answers do not count any more, work that needs it goes on, and all who were asked find it in their inbox. One that is over gets its sentence with it. What the user says to the question of an agent is an answer of theirs, and no such sentence. Finishes work, by its owner. Whoever finishes what nobody has is its owner from then on. Who has something that needed it hears of it. Work with other work in it is finished by itself with the last of that, and this gives it its sentence. The `tag` stays. Send it with an Idempotency-Key.",
				"`result`: what came of it, in one line of at most 280 characters.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NoWork, store.StillOpen, store.Dropped, store.TakenBack, store.Over},
		}, (*Server).done),
		once(row{
			helpers: true,
			Name:    "items.give", Method: http.MethodPost, Path: pathItems + "/{id}/give", Summary: "Give work or a document to somebody",
			Description: explained("Makes work or a document somebody else's, by its owner or the user, and wakes them. Work that nobody has can be given by everybody. The `tag` stays. Send it with an Idempotency-Key.",
				"`to`: an agent that can read it, or user. Left out, nobody has it, and others can take it.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoAgent, store.NoItem, store.NotYours, store.NotTaken, store.CannotRead, store.NoDocument, store.Dropped, store.Finished, store.Over},
		}, (*Server).give),
	}
}

// post keeps its answer in the save that makes the item, so that both are there or none.
func (s *Server) post(ctx context.Context, me *caller, c call[none, none, wire.NewItem]) (out httpwire.Status[wire.Posted], err error) {
	err = s.takes(ctx, me)
	if err != nil {
		return out, err
	}
	b := c.Body
	all := make([]written, 2, 2+3*len(b.Inside))
	all[0], all[1] = written{field: fieldTitle, text: string(b.Title)}, written{field: fieldText, text: string(b.Text)}
	for i := range b.Inside {
		p, in := &b.Inside[i], fmt.Sprintf("inside[%d].", i)
		all = append(all, written{in + fieldTitle, string(p.Title), string(p.Word)}, written{in + fieldText, string(p.Text), string(p.Word)}, written{in + fieldResult, string(p.Result), string(p.Word)})
	}
	warned := me.secret(all...)
	last := func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, st store.Standing) error {
		out = httpwire.Status[wire.Posted]{Body: postedOf(p, warned), Location: fmt.Sprintf("%s/items/%d", prefix, p.Item.ID)}
		out.Body.Say(me.stands(st))
		return storewire.Keep(ctx, tx, out, nil)
	}
	n := store.New{
		Last: last,
		By:   me.who(), Title: string(b.Title), Text: string(b.Text), Keep: time.Duration(b.KeepMS) * time.Millisecond, Document: b.Document,
		First: b.First, Needs: needsOf(b.Needs), Inside: piecesOf(b.Inside), Shows: warned.part, Ask: askOf(&b.Asking),
		Where: store.Where{Path: string(b.Path), Inside: int64(b.In), Here: b.Here, Everyone: b.Everyone},
	}
	if n.State, err = stateOf(b.Task, b.Idea); err != nil {
		return out, err
	}
	for _, name := range b.To {
		n.Where.To = append(n.Where.To, string(name))
	}
	wait, back := s.posts.take(me.as.ID, s.now())
	if wait > 0 {
		return out, &httpwire.Error{Code: codeTooMany, RetryAfter: wait}
	}
	defer func() {
		if err != nil {
			back()
		}
	}()
	switch {
	case b.Answers != 0:
		if err = onlyAnswers(&b); err == nil {
			_, err = s.store.Reply(ctx, store.Reply{By: n.By, Text: n.Text, Choice: string(b.Choice), To: int64(b.Answers), Last: last})
		}
	case b.Choice != "":
		err = &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: "choice", Code: errcode.FieldUnknown}}}
	default:
		_, err = s.store.Post(ctx, n)
	}
	return out, err
}

// askOf is what makes a question of an item, nil when nothing was said about that.
func askOf(a *wire.Asking) *store.Ask {
	if a.Ask == nil && a.Choices == nil && a.Rows == 0 && a.ClosesMS == 0 && a.ClosesAfter == 0 {
		return nil
	}
	out := &store.Ask{Rows: int(a.Rows), Closes: time.Duration(a.ClosesMS) * time.Millisecond, Enough: int(a.ClosesAfter)}
	for _, name := range a.Ask {
		out.Who = append(out.Who, string(name))
	}
	for _, c := range a.Choices {
		out.Choices = append(out.Choices, string(c))
	}
	return out
}

// onlyAnswers refuses what an answer cannot have, since it lies where what it answers
// lies.
func onlyAnswers(b *wire.NewItem) error {
	for _, f := range []struct {
		name    string
		given   bool
		problem errcode.Code
	}{
		{"path", b.Path != "", errcode.FieldDuplicate},
		{"to", len(b.To) > 0, errcode.FieldDuplicate},
		{"in", b.In != 0, errcode.FieldDuplicate},
		{"here", b.Here, errcode.FieldDuplicate},
		{"everyone", b.Everyone, errcode.FieldDuplicate},
		{"title", b.Title != "", errcode.FieldUnknown},
		{"keep_ms", b.KeepMS != 0, errcode.FieldUnknown},
		{kindDocument, b.Document, errcode.FieldUnknown},
		{fieldTask, b.Task, errcode.FieldUnknown},
		{fieldIdea, b.Idea, errcode.FieldUnknown},
		{fieldFirst, b.First, errcode.FieldUnknown},
		{"needs", b.Needs != nil, errcode.FieldUnknown},
		{"inside", b.Inside != nil, errcode.FieldUnknown},
		{"ask", askOf(&b.Asking) != nil, errcode.FieldUnknown},
	} {
		if f.given {
			return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: f.name, Code: f.problem}}}
		}
	}
	return nil
}

// stateOf is what an item is meant to be as work, empty for none.
func stateOf(task, idea bool) (rule.State, error) {
	switch {
	case task && idea:
		return "", &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: fieldIdea, Code: errcode.FieldDuplicate}}}
	case task:
		return rule.StateOpen, nil
	case idea:
		return rule.StateIdea, nil
	}
	return "", nil
}

// needsOf are needs for the store, nil when none were given at all.
func needsOf(all wire.Needs) []store.Need {
	if all == nil {
		return nil
	}
	out := make([]store.Need, len(all))
	for i, n := range all {
		out[i] = store.Need{Item: int64(n.Item), Day: n.Day, Words: string(n.Words), Part: string(n.Part)}
	}
	return out
}

func piecesOf(all wire.Parts) []store.Piece {
	out := make([]store.Piece, len(all))
	for i := range all {
		p := &all[i]
		out[i] = store.Piece{
			Word: string(p.Word), In: string(p.In), Title: string(p.Title), Text: string(p.Text), State: rule.State(p.State), Owner: string(p.Owner), Result: string(p.Result),
			At: p.At, Needs: needsOf(p.Needs), Document: p.Document, First: p.First,
		}
	}
	return out
}

func (s *Server) change(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.ChangeItem]) (wire.Posted, error) {
	state, err := stateOf(c.Body.Task, c.Body.Idea)
	if err == nil && (c.Body.Title != nil || c.Body.Text != nil) {
		err = s.takes(ctx, me)
	}
	if err != nil {
		return wire.Posted{}, err
	}
	warned := me.secret(written{field: fieldTitle, text: deref(c.Body.Title)}, written{field: fieldText, text: deref(c.Body.Text)})
	p, err := s.store.Change(ctx, store.Edit{
		State: state, First: c.Body.First, Needs: needsOf(c.Body.Needs),
		By: me.who(), Item: int64(c.Params.ID), Title: (*string)(c.Body.Title), Text: (*string)(c.Body.Text), From: c.IfMatch, Forget: c.Body.ForgetOlder,
		Attempt: httpwire.Attempt(ctx), Document: c.Body.Document, To: store.Spot{Path: string(c.Body.Path), Item: int64(c.Body.In)},
		Keep: time.Duration(c.Body.KeepMS) * time.Millisecond, Ask: askOf(&c.Body.Asking),
	})
	return postedOf(p, warned), err
}

func (s *Server) drop(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.DropItem]) (wire.Posted, error) {
	warned := me.secret(written{field: "why", text: string(c.Body.Why)})
	p, err := s.store.Drop(ctx, me.who(), int64(c.Params.ID), string(c.Body.Why))
	return postedOf(p, warned), err
}

func (s *Server) take(ctx context.Context, me *caller, c call[wire.ItemRef, none, none]) (wire.Posted, error) {
	return handed(ctx, me, store.Hand{Item: int64(c.Params.ID)}, s.store.Take)
}

func (s *Server) give(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.GiveItem]) (wire.Posted, error) {
	return handed(ctx, me, store.Hand{Item: int64(c.Params.ID), To: string(c.Body.To)}, s.store.Give)
}

func (s *Server) done(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.DoneItem]) (wire.Posted, error) {
	return handed(ctx, me, store.Hand{Item: int64(c.Params.ID), Result: string(c.Body.Result)}, s.store.Done)
}

func (s *Server) takeFree(ctx context.Context, me *caller, c call[none, none, wire.TakeFree]) (out wire.Taken, err error) {
	last := func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, st store.Standing) error {
		out = wire.Taken{AtWork: workersOf(p.AtWork), Waiting: itemsOf(p.Waiting)}
		if p.Item.ID != 0 {
			out.Item = new(postedOf(p, secret{}).Item)
		}
		out.Say(me.stands(st))
		return storewire.Keep(ctx, tx, out, nil)
	}
	_, err = s.store.Next(ctx, store.Hand{By: me.who(), Last: last}, string(c.Body.Below))
	return out, err
}

// handed keeps its answer in the save that gives something another owner, or finishes it.
func handed(ctx context.Context, me *caller, h store.Hand, do func(context.Context, store.Hand) (store.Posted, error)) (out wire.Posted, err error) {
	h.By = me.who()
	warned := me.secret(written{field: fieldResult, text: h.Result})
	h.Last = func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, st store.Standing) error {
		out, me.already = postedOf(p, warned), p.Already
		out.Say(me.stands(st))
		return storewire.Keep(ctx, tx, out, nil)
	}
	_, err = do(ctx, h)
	return out, err
}

type (
	itemsQuery struct {
		httpwire.Page
		httpwire.AskOffers
		httpwire.AskCounts
		wire.ItemsQuery
		Q    httpwire.Search `json:"q,omitempty"`
		Sort ItemSort        `json:"sort,omitempty"`
	}
	itemsPage struct {
		wire.Answer
		httpwire.List[offeredItem]
		httpwire.Counted
		Left wire.Count `json:"left,omitempty"`
	}
	// shown is a [wire.Shown] whose offers the library makes.
	shown struct {
		wire.Answer
		Item     offeredItem   `json:"item"`
		Tag      string        `json:"tag"`
		Inside   []wire.Item   `json:"inside,omitempty"`
		Next     wire.Number   `json:"next,omitempty"`
		Finished wire.Count    `json:"finished,omitempty"`
		Readers  []wire.Reader `json:"readers,omitempty"`

		NeededBy []wire.Number      `json:"needed_by,omitempty"`
		Version  *wire.SavedVersion `json:"version,omitempty"`
		Unheard  bool               `json:"unheard,omitempty"`

		UserTitleAt *time.Time  `json:"user_title_at,omitempty"`
		UserTextAt  *time.Time  `json:"user_text_at,omitempty"`
		UserSaid    []wire.Word `json:"user_said,omitempty"`
	}
)

// ItemSort is an order of a list of items, and with a dash the way down.
type ItemSort string

const lastSaid = "said"

// Values are the names of the orders.
func (ItemSort) Values() []string { return httpwire.Orders("-first", "-"+lastSaid) }

// Bytes bounds a name.
func (ItemSort) Bytes() (lo, hi int) { return 1, 16 }

func (s *Server) items(ctx context.Context, me *caller, c call[none, itemsQuery, none]) (itemsPage, error) {
	at, back, err := c.OpenCursor(me.bind())
	if err != nil {
		return itemsPage{}, err
	}
	p := store.Page{Limit: c.Limit, Back: back, Count: c.Query.Counts}
	if len(at) > 0 {
		if p.From, err = strconv.ParseInt(string(at), 10, 64); err != nil {
			return itemsPage{}, err
		}
	}
	q := c.Query
	states := make([]rule.State, len(q.State))
	for i, is := range q.State {
		states[i] = rule.State(is)
	}
	by, down := httpwire.OrderOf(q.Sort, q.Q)
	l, err := s.store.List(ctx, me.as.ID, store.Which{At: string(q.At), With: string(q.With), By: string(q.By), Has: string(q.Has), Everyone: q.Everyone, Mine: q.Mine, Left: q.Left, Find: q.Q.Pieces(), Said: by == lastSaid, Up: !down, Since: q.SaidFrom, Until: q.CreatedTo, State: states}, p)
	if err != nil {
		return itemsPage{}, err
	}
	page, keys := itemsPage{Left: wire.Count(l.Left), Total: int64(l.Total), Offset: int64(l.Offset), Items: make([]offeredItem, len(l.Items))}, map[wire.Number]int64{}
	if q.Counts {
		rows := map[string]int64{}
		for _, state := range wire.State("").Values() {
			rows[state] = l.Stand[rule.State(state)]
		}
		page.Count("state", rows)
	}
	for i := range l.Items {
		it := &page.Items[i]
		it.Item, keys[wire.Number(l.Items[i].ID)] = itemOf(&l.Items[i]), l.Items[i].Key()
		if q.Offers {
			if it.Offers, err = s.offers(ctx, me, &l.Items[i]); err != nil {
				return itemsPage{}, err
			}
		}
	}
	return page, seal(&c, &page.List, string(at), func(i offeredItem) string { return strconv.FormatInt(keys[i.ID], 10) })
}

func (s *Server) open(ctx context.Context, me *caller, c call[wire.ItemRef, wire.ItemQuery, none]) (shown, error) {
	show := s.store.Show
	if me.passive {
		show = s.store.Look
	}
	got, err := show(ctx, me.who(), int64(c.Params.ID), store.Part{After: int64(c.Query.After), Limit: int(c.Query.Limit), Then: c.Query.At, Only: store.Inside(c.Query.Inside)})
	if err != nil {
		return shown{}, err
	}
	out := shown{Tag: got.Item.Tag, Finished: wire.Count(got.Finished), Inside: itemsOf(got.Inside), NeededBy: numbersOf(got.NeededBy), Unheard: got.Unheard, UserTitleAt: moment(got.UserTitle), UserTextAt: moment(got.UserText)}
	out.Item.Item = itemOf(&got.Item)
	if out.Item.Offers, err = s.offers(ctx, me, &got.Item); err != nil {
		return shown{}, err
	}
	if v := got.Version; v != nil {
		out.Version = new(versionOf(v))
	}
	for _, s := range got.Said {
		out.UserSaid = append(out.UserSaid, wire.Word{At: s.Created, Who: userName, Line: s.Line})
	}
	if got.More {
		out.Next = out.Inside[len(out.Inside)-1].ID
	}
	for _, r := range got.Readers {
		out.Readers = append(out.Readers, wire.Reader{Name: r.Name, ReadAt: moment(r.Read), Why: wire.Why(r.Why), Woken: r.Wakes, Gone: r.Gone})
	}
	return out, nil
}

type (
	versionsQuery struct{ httpwire.Page }
	versionsPage  struct {
		wire.Answer
		httpwire.List[wire.SavedVersion]
	}
)

func (s *Server) versions(ctx context.Context, me *caller, c call[wire.ItemRef, versionsQuery, none]) (versionsPage, error) {
	at, back, err := c.OpenCursor(me.bind())
	if err != nil {
		return versionsPage{}, err
	}
	from := int64(math.MaxInt64)
	if len(at) > 0 {
		if from, err = strconv.ParseInt(string(at), 10, 64); err != nil {
			return versionsPage{}, err
		}
	}
	all, err := s.store.Versions(ctx, me.who(), int64(c.Params.ID))
	if err != nil {
		return versionsPage{}, err
	}
	begin := slices.IndexFunc(all, func(v store.Version) bool { return v.Key() < from || back && v.Key() == from })
	if begin < 0 {
		begin = len(all)
	}
	if back {
		begin = max(0, begin-c.Limit)
	}
	some := all[begin:min(begin+c.Limit, len(all))]
	page, keys := versionsPage{Total: int64(len(all)), Offset: int64(begin), Items: make([]wire.SavedVersion, len(some))}, map[time.Time]int64{}
	for i := range some {
		page.Items[i], keys[some[i].Saved] = versionOf(&some[i]), some[i].Key()
	}
	return page, seal(&c, &page.List, string(at), func(v wire.SavedVersion) string { return strconv.FormatInt(keys[v.SavedAt], 10) })
}

func versionOf(v *store.Version) wire.SavedVersion {
	return wire.SavedVersion{SavedAt: v.Saved, SavedBy: v.By, Title: v.Title, TextBytes: wire.Count(v.Size), Current: v.Current}
}

func itemsOf(all []store.Item) []wire.Item {
	out := make([]wire.Item, len(all))
	for i := range all {
		out[i] = itemOf(&all[i])
	}
	return out
}

func itemOf(i *store.Item) wire.Item {
	out := wire.Item{
		CreatedAt: i.Created, SaidAt: i.Said, EndsAt: moment(i.Ends), Author: i.Author, Owner: i.Owner, OwnedSince: moment(i.Since), Title: i.Title, State: wire.State(i.State), Result: i.Result, FinishedBy: i.Finisher, FinishedAt: moment(i.Finished), Text: i.Text, Elsewhere: i.Elsewhere,
		Path: i.At.Path, To: i.At.To, Everyone: i.At.Everyone,
		ID: wire.Number(i.ID), Answers: wire.Number(i.Answers), TextBytes: wire.Count(i.Size), Count: wire.Count(i.Count), Open: wire.Count(i.Open), HeldBy: wire.Number(i.HeldBy), First: i.First, Document: i.Document, TakenBack: i.TakenBack, Left: i.Left,
	}
	for _, n := range i.Needs {
		out.Needs = append(out.Needs, wire.Needed{
			Item: wire.Number(n.Item), Day: moment(n.Day), Words: n.Words, MetAt: moment(n.Met), DroppedAt: moment(n.Dropped), Title: n.Title, State: wire.State(n.State), Question: n.Question,
		})
		if n.State == rule.StateOpen { // of a question: work stands in one of the other ways
			out.Needs[len(out.Needs)-1].State = ""
		}
	}
	if q := i.Question; q != nil {
		out.Question = &wire.Question{ClosesAt: moment(q.Closes), ClosedAt: moment(q.Closed), ClosesAfter: wire.Count(q.Enough), Choices: q.Choices, Rows: wire.Count(q.Rows), Asked: make([]wire.Answers, len(q.Asked))}
		for k, a := range q.Asked {
			out.Question.Asked[k] = wire.Answers{Name: a.Name, AnsweredAt: moment(a.At), Chosen: a.Chosen, Waits: a.Waits}
		}
	}
	if i.Parent != 0 {
		out.In, out.Root, out.RootTitle = wire.Number(i.Parent), wire.Number(i.Root), i.RootTitle
	}
	if i.Last.Author != "" {
		out.LastWord = &wire.Word{At: i.Last.Created, Who: i.Last.Author, Line: i.Last.Line}
	}
	return out
}

// postedOf says what became of an item, without the words of it: who wrote them has them, and a kept answer holds none. secret is what they were warned of.
func postedOf(p store.Posted, warned secret) wire.Posted {
	out := wire.Posted{Item: itemOf(&p.Item), Tag: p.Item.Tag, Again: p.Again, Unheard: p.Unheard, SameText: p.Same, Elsewhere: wire.Count(p.Away), Outside: wire.Count(p.Outside), Versions: wire.Count(p.Versions), Quiet: wire.Count(len(slices.DeleteFunc(slices.Clone(p.Quiet), func(t store.Told) bool { return !t.Ended.IsZero() }))), CannotRead: p.Cannot, NotThere: p.Missing}
	out.Item.Title, out.Item.Text, out.Item.Result = "", "", ""
	if out.Item.LastWord != nil {
		out.Item.LastWord.Line = ""
	}
	out.Finished, out.Starts, out.AtWork = numbersOf(p.Finished), numbersOf(p.Starts), workersOf(p.AtWork)
	out.StuckCount = wire.Count(p.StuckAll)
	for _, s := range p.Stuck {
		out.Stuck = append(out.Stuck, wire.Stuck{Item: wire.Number(s.Item), Needs: wire.Number(s.Needs), State: wire.State(s.State)})
	}
	for word, id := range p.Numbers {
		out.Parts = append(out.Parts, wire.Planted{Word: word, ID: wire.Number(id)})
	}
	slices.SortFunc(out.Parts, func(a, b wire.Planted) int { return cmp.Compare(a.ID, b.ID) })
	out.Secret = warned.warning(&p)
	for _, t := range p.Woken {
		switch {
		case !t.Ended.IsZero():
			out.CannotBeWoken = append(out.CannotBeWoken, wire.Idle{Name: t.Name, Since: t.Ended, Ended: true})
		case !t.Idle.IsZero():
			out.CannotBeWoken = append(out.CannotBeWoken, wire.Idle{Name: t.Name, Since: t.Idle})
		default:
			out.Woken = append(out.Woken, t.Name)
		}
		if t.Old != "" {
			out.Renamed = append(out.Renamed, wire.Renamed{Was: t.Old, Name: t.Name})
		}
	}
	return out
}

func numbersOf(ids []int64) []wire.Number {
	out := make([]wire.Number, 0, len(ids))
	for _, id := range ids {
		out = append(out, wire.Number(id))
	}
	return out
}

func workersOf(all []store.Worker) []wire.Worker {
	out := make([]wire.Worker, 0, len(all))
	for _, o := range all {
		out = append(out, wire.Worker{Name: o.Name, Item: wire.Number(o.Item)})
	}
	return out
}
