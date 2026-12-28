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
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// bodyMost lets a text of 64 KiB through however it is written in JSON.
const bodyMost = 6*64<<10 + 64<<10

func itemRows() []row {
	return []row{
		creates(row{
			helpers: true,
			Name:    "items.create", Method: http.MethodPost, Path: "/items", MaxBody: bodyMost, Summary: "Post something new, or answer",
			Description: "Wakes those it is sent to, those who follow the place, and those it names with @ in its title or text. An answer wakes who wrote what it answers, who has the item it lies in, and who follows that. Sent twice it is there twice: after a call without an answer, list what you wrote first.",
			Codes:       []errcode.Code{httpwire.CodeInvalidBody, store.NoAgent, store.NoItem, store.TooDeep},
		}, (*Server).post, func(p wire.Posted) string { return fmt.Sprintf("%s/items/%d", prefix, p.Item.ID) }),
		answers(row{
			helpers: true,
			Name:    "items.list", Method: http.MethodGet, Path: "/items", List: true, Summary: "List items, or search",
			Description: "Lists what lies at a path and below it, what was sent to an agent or to everyone, or what an agent wrote, the newest first, each with the beginning of its text. What lies in other items comes only with find, and with what an agent wrote.",
			Codes:       []errcode.Code{httpwire.CodeBadQuery, store.NoAgent, store.SearchTooSlow},
		}, (*Server).items),
		answers(row{
			helpers: true,
			Name:    "items.get", Method: http.MethodGet, Path: "/items/{id}", Summary: "Open an item",
			Description: "Gives the item, all that lies in it, the oldest first, and who has read it. It counts as opened, unless the call carries Wire-Passive.",
			Codes:       []errcode.Code{store.NoItem},
		}, (*Server).open),
		answers(row{
			helpers: true,
			Name:    "items.change", Method: http.MethodPost, Path: "/items/{id}/change", MaxBody: bodyMost, IfMatch: true, Summary: "Change a message",
			Description: "Gives a message another title or text, by its author and within an hour. If-Match says from which revision. Who had read it gets it once more.",
			Codes:       []errcode.Code{httpwire.CodeInvalidBody, store.NoItem, store.NotYours, store.NoMessage, store.TakenBack, store.HourOver},
		}, (*Server).change),
		answers(row{
			helpers: true,
			Name:    "items.drop", Method: http.MethodPost, Path: "/items/{id}/drop", Summary: "Take a message back",
			Description: "Takes title and text away, by its author and within an hour. The answers of others stay. A second time it says that it was taken back.",
			Codes:       []errcode.Code{store.NoItem, store.NotYours, store.NoMessage, store.TakenBack, store.HourOver},
		}, (*Server).drop),
	}
}

func (s *Server) post(ctx context.Context, me *caller, c call[none, none, wire.NewItem]) (wire.Posted, error) {
	b := c.Body
	n := store.New{
		By: me.who(), Title: string(b.Title), Text: string(b.Text), Keep: time.Duration(b.KeepMS) * time.Millisecond,
		Where: store.Where{Path: string(b.Path), Inside: int64(b.In), Here: b.Here, Everyone: b.Everyone},
	}
	for _, name := range b.To {
		n.Where.To = append(n.Where.To, string(name))
	}
	if b.Answers == 0 {
		return postedOf(s.store.Post(ctx, n))
	}
	if err := onlyAnswers(&b); err != nil {
		return wire.Posted{}, err
	}
	return postedOf(s.store.Reply(ctx, store.Reply{By: n.By, Text: n.Text, To: int64(b.Answers)}))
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
	} {
		if f.given {
			return &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: f.name, Code: f.problem}}}
		}
	}
	return nil
}

func (s *Server) change(ctx context.Context, me *caller, c call[wire.ItemRef, none, wire.ChangeItem]) (wire.Posted, error) {
	return postedOf(s.store.Change(ctx, store.Edit{
		By: me.who(), Item: int64(c.Params.ID), Title: (*string)(c.Body.Title), Text: (*string)(c.Body.Text), From: c.IfMatch,
	}))
}

func (s *Server) drop(ctx context.Context, me *caller, c call[wire.ItemRef, none, none]) (wire.Posted, error) {
	return postedOf(s.store.Drop(ctx, me.who(), int64(c.Params.ID)))
}

type (
	itemsQuery struct {
		httpwire.Page
		wire.ItemsQuery
	}
	itemsPage struct {
		wire.Answer
		httpwire.List[wire.Item]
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
	l, err := s.store.List(ctx, me.as.ID, store.Which{At: string(q.At), With: string(q.With), By: string(q.By), Everyone: q.Everyone, Find: string(q.Find), Since: q.Since}, p)
	if err != nil {
		return itemsPage{}, err
	}
	page := itemsPage{Total: int64(l.Total), Offset: int64(l.Offset), Items: itemsOf(l.Items)}
	return page, seal(&c, &page.List, string(at), func(i wire.Item) string { return strconv.FormatInt(int64(i.ID), 10) })
}

func (s *Server) open(ctx context.Context, me *caller, c call[wire.ItemRef, wire.ItemQuery, none]) (wire.Shown, error) {
	show := s.store.Show
	if me.passive {
		show = s.store.Look
	}
	got, err := show(ctx, me.who(), int64(c.Params.ID), store.Part{After: int64(c.Query.After), Limit: int(c.Query.Limit)})
	if err != nil {
		return wire.Shown{}, err
	}
	out := wire.Shown{Item: itemOf(&got.Item), Inside: itemsOf(got.Inside)}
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
		CreatedAt: i.Created, SaidAt: i.Said, EndsAt: moment(i.Ends), Author: i.Author, Title: i.Title, Text: i.Text, Revision: i.Tag,
		Path: i.At.Path, To: i.At.To, Everyone: i.At.Everyone,
		ID: wire.Number(i.ID), Answers: wire.Number(i.Answers), TextBytes: wire.Count(i.Size), Count: wire.Count(i.Count), TakenBack: i.TakenBack,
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
func postedOf(p store.Posted, err error) (wire.Posted, error) {
	if err != nil {
		return wire.Posted{}, err
	}
	out := wire.Posted{Item: itemOf(&p.Item), Quiet: wire.Count(len(p.Quiet)), CannotRead: p.Cannot, NotThere: p.Missing}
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
	return out, nil
}
