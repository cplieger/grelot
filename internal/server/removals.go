package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/secretwarn"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ThreadParams names a thread.
type ThreadParams struct {
	ID wire.ThreadID `json:"id"`
}

// ReplaceBody is a replace's new text: an absent body is an empty one,
// and Choice, on a ballot alone, moves its vote, absent keeping it. Every
// field that routed the post is left out, so the decoder refuses it.
type ReplaceBody struct {
	Body    *wire.PostText  `json:"body,omitempty"`
	Choice  *wire.OptionKey `json:"choice,omitempty"`
	Subject wire.Subject    `json:"subject"`
}

// ReplaceAnswer is the replaced row as its sender reads it, with Rearmed,
// how many read deliveries it made unread again. SecretWarning, set when
// the replacement matched a secret pattern, names the rule to the sender
// in place of the row's generic flag.
type ReplaceAnswer struct {
	SecretWarning *SecretWarning `json:"secret_warning,omitempty"`
	MessageRow
	Rearmed wire.Count `json:"rearmed"`
}

func removalRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner, store.RemovalOwner}
	replaceOwners := []*httpwire.Owner{store.RowOwner, store.RemovalOwner, store.ReplaceOwner}
	personOnly := httpwire.Access{Class: httpwire.Session, PersonOnly: true, Schemes: []string{schemeSession}}
	row := reflect.TypeFor[MessageRow]()
	del := func(name, path, summary, desc string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodDelete, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Response: row, Access: personOnly, Owners: []*httpwire.Owner{store.RowOwner},
		}
	}
	retract := func(name, path, summary, desc string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodPost, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Response: row, Access: accessAgent, Owners: owners,
			Codes: []errcode.Code{store.CodeRetractClosed, store.CodeNotSender},
		}
	}
	replace := func(name, path, summary, desc string, codes ...errcode.Code) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodPost, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Request: reflect.TypeFor[ReplaceBody](), Response: reflect.TypeFor[ReplaceAnswer](),
			Access: accessAgent, Owners: replaceOwners, MaxBody: maxPostRequest, Codes: append([]errcode.Code{codeInvalidBody}, codes...),
		}
	}
	return []httpwire.Endpoint{
		del("posts.delete", "/posts/{id}", "Delete a message",
			"The owner deletes a message, leaving its tombstone; a repeat answers the tombstone."),
		del("announcements.delete", "/announcements/{id}", "Delete an announcement",
			"The owner deletes an announcement, leaving its tombstone; a repeat answers the tombstone."),
		{
			Name: "threads.delete", Method: http.MethodDelete, Path: "/threads/{id}", Summary: "Delete a thread",
			Description: "The owner deletes a thread with its messages, task comments and opening posts included; every task stays in work. A repeat answers not_found.",
			Params:      reflect.TypeFor[ThreadParams](), Access: personOnly, Owners: []*httpwire.Owner{store.RowOwner},
		},
		retract("posts.retract", "/posts/{id}/retract", "Retract a message",
			"The sender, or its delegate's parent, retracts a message within 1 hour of posting; a repeat answers the tombstone."),
		retract("announcements.retract", "/announcements/{id}/retract", "Retract an announcement",
			"The sender, or its delegate's parent, retracts an announcement within 1 hour of posting; a repeat answers the tombstone."),
		replace("posts.replace", "/posts/{id}/replace", "Replace a message",
			"The sender, or its delegate's parent, replaces a message's subject and body, and a ballot's choice while its poll is open, within 1 hour of posting. Every reader that had read it gets it again, woken as it first was; a reader that had not reads only the replacement. A poll is not replaced. A repeat changes nothing.",
			store.CodeReplacePoll, store.CodePollClosed, store.CodePollChoiceUnknown),
		replace("announcements.replace", "/announcements/{id}/replace", "Replace an announcement",
			"The sender, or its delegate's parent, replaces an announcement's subject and body within 1 hour of posting. Every reader that had read it gets it again, woken as it first was; a reader that had not reads only the replacement. A repeat changes nothing."),
	}
}

func (s *Server) removalBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("posts.delete", s.remove(store.RemovalDeleted, wire.MessagePost)),
		bind("announcements.delete", s.remove(store.RemovalDeleted, wire.MessageAnnouncement)),
		bind("threads.delete", s.deleteThread),
		bind("posts.retract", s.remove(store.RemovalRetracted, wire.MessagePost)),
		bind("announcements.retract", s.remove(store.RemovalRetracted, wire.MessageAnnouncement)),
		bind("posts.replace", s.replace(wire.MessagePost)),
		bind("announcements.replace", s.replace(wire.MessageAnnouncement)),
	}
}

// replace answers the handler that replaces a message of msgKind; a poll
// or a ballot is a post here, and only the store knows which it is.
func (s *Server) replace(msgKind wire.MessageKind) func(context.Context, httpwire.Call[MessageParams, httpwire.None, ReplaceBody, httpwire.None]) (ReplaceAnswer, error) {
	return func(ctx context.Context, c httpwire.Call[MessageParams, httpwire.None, ReplaceBody, httpwire.None]) (ReplaceAnswer, error) {
		b := &c.Body
		if b.Choice != nil && msgKind == wire.MessageAnnouncement {
			return ReplaceAnswer{}, choiceNotBallot()
		}
		by := callerOf(ctx).ID
		ref := wire.MessageRef{Kind: msgKind, ID: c.Params.ID}
		r := replaceOf(b, ref, by)
		secret, warned := secretwarn.Match(r.Subject, r.Body)
		r.SecretWarned = warned
		got, err := s.stores.Messages.Replace(ctx, r)
		if err != nil {
			return ReplaceAnswer{}, replaceError(err, msgKind)
		}
		if got.Changed {
			slog.InfoContext(ctx, "message replaced", "actor", by, "ref", ref.String(), "rearmed", got.Rearmed)
		}
		rows, err := s.messageRows(ctx, []store.Message{got.Message})
		if err != nil {
			return ReplaceAnswer{}, err
		}
		a := ReplaceAnswer{MessageRow: rows[0], Rearmed: wire.Count(got.Rearmed)}
		if warned {
			a.SecretWarning = &SecretWarning{Rule: secret, Ref: a.Ref, RetractBy: instant(got.RetractBy)}
			if got.Changed {
				slog.WarnContext(ctx, "post matched a secret pattern", "ref", a.Ref.String())
			}
		}
		return a, nil
	}
}

func replaceOf(b *ReplaceBody, ref wire.MessageRef, by wire.IdentityID) store.Replace {
	r := store.Replace{Ref: ref, By: by, Subject: string(b.Subject)}
	if b.Body != nil {
		r.Body = string(*b.Body)
	}
	if b.Choice != nil {
		r.Choice = new(string(*b.Choice))
	}
	return r
}

// replaceError answers the store's refusal of a replace of a message of
// msgKind as its code.
func replaceError(err error, msgKind wire.MessageKind) error {
	switch {
	case errors.Is(err, store.ErrChoiceNotBallot):
		return choiceNotBallot()
	case errors.Is(err, store.ErrReplacePoll) && msgKind == wire.MessagePost:
		return &httpwire.Error{Code: store.CodeReplacePoll, Message: "a poll is not replaced: nothing changed"}
	}
	return rootRefusal(err, "")
}

// choiceNotBallot refuses a replace's choice on anything but a ballot.
func choiceNotBallot() error {
	return refuse(codeInvalidBody, "only a ballot takes a choice", errcode.FieldErrors{{Path: "choice", Code: errcode.FieldUnknown}})
}

// remove answers the handler that removes a message of msgKind as kind.
func (s *Server) remove(kind store.RemovalKind, msgKind wire.MessageKind) func(context.Context, httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (MessageRow, error) {
	return func(ctx context.Context, c httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (MessageRow, error) {
		cl := callerOf(ctx)
		by := cl.ID
		ref := wire.MessageRef{Kind: msgKind, ID: c.Params.ID}
		m, first, err := s.stores.Messages.Remove(ctx, store.Remove{Kind: kind, Ref: ref, By: by})
		if err != nil {
			return MessageRow{}, err
		}
		if first {
			slog.InfoContext(ctx, "message removed", "kind", kind, "actor", by, "ref", ref.String())
		}
		rows, err := s.messageRows(ctx, []store.Message{m})
		if err != nil {
			return MessageRow{}, err
		}
		return rows[0], nil
	}
}

func (s *Server) deleteThread(ctx context.Context, c httpwire.Call[ThreadParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	cl := callerOf(ctx)
	by := cl.ID
	if err := s.stores.Messages.DeleteThread(ctx, store.ThreadDelete{ID: c.Params.ID, By: by}); err != nil {
		return httpwire.None{}, err
	}
	slog.InfoContext(ctx, "thread removed", "kind", store.RemovalDeleted, "actor", by, "thread", c.Params.ID)
	return httpwire.None{}, nil
}
