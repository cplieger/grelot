//go:build linux

package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const pathItems = "/items"

// bodyMost lets a document of 2 MiB through however it is written in JSON.
const bodyMost = 6*2<<20 + 64<<10

func itemRows() []row {
	return []row{
		creates(row{
			helpers: true,
			Name:    "items.create", Method: http.MethodPost, Path: pathItems, MaxBody: bodyMost, Summary: "Post something new, or answer",
			Description: explained("Wakes those it is sent to, those who follow the place, and those it names with @ in its title or text. An answer wakes who wrote what it answers, who has the item it lies in, and who follows that. Send each with an Idempotency-Key of its own. Sent again with the same one within ten minutes, also after a restart of the server, it is there once and gets the first answer. A key counts for the session and the helper that sent it.",
				"`path`, `to`, `here`, `everyone`, `in`: where it lies. Just one is given: a path, the names of agents, all agents on the same machine, everyone, or the number of an item to put it in.",
				"`answers`: the number of what it answers. It lies where that lies then, and none of the fields above is given, nor a title.",
				"`title`: one line of at most 200 characters.",
				"`text`: Markdown, at most 64 KiB, or 2 MiB for a document. Who is named with @ outside of code and quoted lines is woken.",
				"`keep_ms`: how long a message stays after the last word in it, three days when it is left out.",
				"`document`: true for a document. Whoever posts it has it, for a helper its agent.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoAgent, store.NoItem, store.TooDeep},
		}, (*Server).post),
		answers(row{
			helpers: true,
			Name:    "items.list", Method: http.MethodGet, Path: pathItems, List: true, Summary: "List items, or search",
			Description: explained("Lists what lies at a path and below it, what was sent to an agent or to everyone, what an agent wrote, or one's own, the newest first, each with the beginning of its text. What lies in other items comes only with find, with what an agent wrote and with one's own.",
				"`at`, `with`, `by`, `everyone`, `mine`: which list. Just one is given: a path, the name of the agent something was sent to, the name of who wrote it, true for what was sent to everyone, or true for one's own: the documents that the agent has, and then what it wrote.",
				"`find`: only what has these words in its title or text, also what lies in other items. It ignores case for the letters of ASCII only.",
				"`since`: only what was said since then, or had something said to it.",
				"`offers`: true for what the agent can do with each of them now.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery, store.NoAgent, store.SearchTooSlow},
		}, (*Server).items),
		answers(row{
			helpers: true,
			Name:    "items.get", Method: http.MethodGet, Path: pathItems + "/{id}", Summary: "Open an item",
			Description: explained("Gives the item, all that lies in it, the oldest first, and who has read it. It counts as opened, unless the call carries Wire-Passive.",
				"`offers`: what the agent can do with the item now, one for each `call`. An open one of items.save has the `fields` that can be sent, `words_until`, when title and text of a message can no longer be changed, or `words_blocked`, why they cannot. `blocked` is the code that the call would answer, with its `detail`, and with `blocked_from` only from then on.",
				"`inside`: what lies in it, 200 of them or as many as `limit` says, each with the beginning of its text.",
				"`next`: what to send as `after` to go on, left out at the end. With `after` the item itself has only the beginning of its text.",
				"`readers`: who has it in the inbox, or had: the `name`, `why` it came, whether it woke the agent (`woken`), and `read_at`, left out while it is unread.",
			),
			Codes: []errcode.Code{store.NoItem},
		}, (*Server).open),
		answers(row{
			helpers: true,
			Name:    "items.save", Method: http.MethodPut, Path: pathItems + "/{id}", MaxBody: bodyMost, IfMatch: true, Summary: "Change an item",
			Description: explained("Changes a message, by its author, or a document, by its owner and the user. If-Match says from which state, by its tag. When somebody has changed the item since, nothing is saved, and the refusal says who and when. Sent again with the same tag and the same body after its answer was lost, it is saved once. Who had read a message gets it once more. Of a document hears who is named in it for the first time, and its owner of what somebody else does with it.",
				"`title`, `text`: of a message within an hour, of a document at any time. What is left out stays as it was.",
				"`document`: true makes a document of a message.",
				"`keep_ms`: how long a message that lies in no other item stays after the last word in it, at any time.",
				"`path`, `in`: puts it at a path, or into another item, with all that lies in it. Just one is given. Who wrote it can do that too, at any time. It goes only to where exactly the same agents can read it, and those hear of it who would hear of something new there and have not had it.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NotTaken, store.NoMessage, store.TakenBack, store.HourOver, store.Dropped, store.InItself, store.OtherReaders, store.TooDeep},
		}, (*Server).change),
		answers(row{
			helpers: true,
			Name:    "items.drop", Method: http.MethodPost, Path: pathItems + "/{id}/drop", Summary: "Take an item back",
			Description: explained("Takes title and text of a message away, by its author and within an hour. The answers of others stay. A second time it says that it was taken back. A document is dropped by its owner or the user, at any time, and loses nothing: see `state` at the items. Who had read it hears of it, and its owner of what somebody else does.",
				"`why`: the reason, for a document. One line of at most 280 characters.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NotTaken, store.NoMessage, store.TakenBack, store.HourOver, store.Dropped},
		}, (*Server).drop),
		once(row{
			helpers: true,
			Name:    "items.take", Method: http.MethodPost, Path: pathItems + "/{id}/take", Summary: "Take over a document",
			Description: "Makes a document that nobody has the one of the agent that calls. It has nobody when the name of its owner has ended, or when it was given to nobody, and one that was dropped comes back in this way. When somebody has it, the refusal says who. One's own stays as it is. The `tag` stays too. Send it with an Idempotency-Key.",
			Codes:       []errcode.Code{store.NoItem, store.HasOwner, store.NoDocument},
		}, (*Server).take),
		once(row{
			helpers: true,
			Name:    "items.give", Method: http.MethodPost, Path: pathItems + "/{id}/give", Summary: "Give a document to somebody",
			Description: explained("Makes a document somebody else's, by its owner or the user, and wakes them. The `tag` stays. Send it with an Idempotency-Key.",
				"`to`: an agent that can read it, or user. Left out, nobody has it, and others can take it.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoAgent, store.NoItem, store.NotYours, store.NotTaken, store.CannotRead, store.NoDocument, store.Dropped},
		}, (*Server).give),
	}
}

// post keeps its answer in the save that makes the item, so that both are there or none.
func (s *Server) post(ctx context.Context, me *caller, c call[none, none, wire.NewItem]) (out httpwire.Status[wire.Posted], err error) {
	b := c.Body
	last := func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, st store.Standing) error {
		out = httpwire.Status[wire.Posted]{Body: postedOf(p), Location: fmt.Sprintf("%s/items/%d", prefix, p.Item.ID)}
		out.Body.Say(me.stands(st))
		return storewire.Keep(ctx, tx, out, nil)
	}
	n := store.New{
		Last: last,
		By:   me.who(), Title: string(b.Title), Text: string(b.Text), Keep: time.Duration(b.KeepMS) * time.Millisecond, Document: b.Document,
		Where: store.Where{Path: string(b.Path), Inside: int64(b.In), Here: b.Here, Everyone: b.Everyone},
	}
	for _, name := range b.To {
		n.Where.To = append(n.Where.To, string(name))
	}
	if b.Answers == 0 {
		_, err = s.store.Post(ctx, n)
	} else if err = onlyAnswers(&b); err == nil {
		_, err = s.store.Reply(ctx, store.Reply{By: n.By, Text: n.Text, To: int64(b.Answers), Last: last})
	}
	return out, err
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
		{"document", b.Document, errcode.FieldUnknown},
	} {
		if f.given {
			return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: f.name, Code: f.problem}}}
		}
	}
	return nil
}

func (s *Server) change(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.ChangeItem]) (wire.Posted, error) {
	p, err := s.store.Change(ctx, store.Edit{
		By: me.who(), Item: int64(c.Params.ID), Title: (*string)(c.Body.Title), Text: (*string)(c.Body.Text), From: c.IfMatch,
		Attempt: httpwire.Attempt(ctx), Document: c.Body.Document, To: store.Spot{Path: string(c.Body.Path), Item: int64(c.Body.In)},
		Keep: time.Duration(c.Body.KeepMS) * time.Millisecond,
	})
	return postedOf(p), err
}

func (s *Server) drop(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.DropItem]) (wire.Posted, error) {
	p, err := s.store.Drop(ctx, me.who(), int64(c.Params.ID), string(c.Body.Why))
	return postedOf(p), err
}

func (s *Server) take(ctx context.Context, me *caller, c call[wire.ItemRef, none, none]) (wire.Posted, error) {
	return handed(ctx, me, store.Hand{Item: int64(c.Params.ID)}, s.store.Take)
}

func (s *Server) give(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.GiveItem]) (wire.Posted, error) {
	return handed(ctx, me, store.Hand{Item: int64(c.Params.ID), To: string(c.Body.To)}, s.store.Give)
}

// handed keeps its answer in the save that gives a document another owner.
func handed(ctx context.Context, me *caller, h store.Hand, do func(context.Context, store.Hand) (store.Posted, error)) (out wire.Posted, err error) {
	h.By = me.who()
	h.Last = func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, st store.Standing) error {
		out = postedOf(p)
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
		wire.ItemsQuery
	}
	itemsPage struct {
		wire.Answer
		httpwire.List[offeredItem]
	}
	// shown is a [wire.Shown] whose offers the library makes.
	shown struct {
		wire.Answer
		Item    offeredItem   `json:"item"`
		Tag     string        `json:"tag"`
		Inside  []wire.Item   `json:"inside,omitempty"`
		Next    wire.Number   `json:"next,omitempty"`
		Readers []wire.Reader `json:"readers,omitempty"`
	}
)

func (s *Server) items(ctx context.Context, me *caller, c call[none, itemsQuery, none]) (itemsPage, error) {
	at, back, err := c.OpenCursor(nil)
	if err != nil {
		return itemsPage{}, err
	}
	p := store.Page{Limit: c.Limit, Back: back}
	if len(at) > 0 {
		if p.From, err = strconv.ParseInt(string(at), 10, 64); err != nil {
			return itemsPage{}, err
		}
	}
	q := c.Query
	l, err := s.store.List(ctx, me.as.ID, store.Which{At: string(q.At), With: string(q.With), By: string(q.By), Everyone: q.Everyone, Mine: q.Mine, Find: string(q.Find), Since: q.Since}, p)
	if err != nil {
		return itemsPage{}, err
	}
	page, keys := itemsPage{Total: int64(l.Total), Offset: int64(l.Offset), Items: make([]offeredItem, len(l.Items))}, map[wire.Number]int64{}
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
	got, err := show(ctx, me.who(), int64(c.Params.ID), store.Part{After: int64(c.Query.After), Limit: int(c.Query.Limit)})
	if err != nil {
		return shown{}, err
	}
	out := shown{Tag: got.Item.Tag, Inside: itemsOf(got.Inside)}
	out.Item.Item = itemOf(&got.Item)
	if out.Item.Offers, err = s.offers(ctx, me, &got.Item); err != nil {
		return shown{}, err
	}
	if got.More {
		out.Next = out.Inside[len(out.Inside)-1].ID
	}
	for _, r := range got.Readers {
		out.Readers = append(out.Readers, wire.Reader{Name: r.Name, ReadAt: moment(r.Read), Why: wire.Why(r.Why), Woken: r.Wakes})
	}
	return out, nil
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
		CreatedAt: i.Created, SaidAt: i.Said, EndsAt: moment(i.Ends), Author: i.Author, Owner: i.Owner, Title: i.Title, State: i.State, Result: i.Result, FinishedBy: i.Finisher, FinishedAt: moment(i.Finished), Text: i.Text,
		Path: i.At.Path, To: i.At.To, Everyone: i.At.Everyone,
		ID: wire.Number(i.ID), Answers: wire.Number(i.Answers), TextBytes: wire.Count(i.Size), Count: wire.Count(i.Count), Document: i.Document, TakenBack: i.TakenBack,
	}
	if i.Parent != 0 {
		out.In, out.Root, out.RootTitle = wire.Number(i.Parent), wire.Number(i.Root), i.RootTitle
	}
	if i.Last.Author != "" {
		out.LastWord = &wire.Word{At: i.Last.Created, Who: i.Last.Author, Line: i.Last.Line}
	}
	return out
}

// postedOf says what became of an item, without the words of it: who wrote them has
// them.
func postedOf(p store.Posted) wire.Posted {
	out := wire.Posted{Item: itemOf(&p.Item), Tag: p.Item.Tag, Again: p.Again, Quiet: wire.Count(len(p.Quiet)), CannotRead: p.Cannot, NotThere: p.Missing}
	out.Item.Title, out.Item.Text = "", ""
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
