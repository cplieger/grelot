//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

type (
	// itemOffers is what can be done with an item now.
	itemOffers struct {
		Save httpwire.Offer[saveOffer]     `offer:"items.save"`
		Drop httpwire.Offer[dropOffer]     `offer:"items.drop"`
		Take httpwire.Offer[httpwire.None] `offer:"items.take"`
		Give httpwire.Offer[httpwire.None] `offer:"items.give"`
		Done httpwire.Offer[httpwire.None] `offer:"items.done"`
	}
	// saveOffer says which fields a change can hold.
	saveOffer struct {
		WordsUntil   *time.Time   `json:"words_until,omitempty"`
		WordsBlocked errcode.Code `json:"words_blocked,omitempty"`
		Fields       []string     `json:"fields"`
	}
	dropOffer struct{ httpwire.OfferEnds }

	offeredItem struct {
		wire.Item
		Offers httpwire.Offers[itemOffers] `json:"offers,omitzero"`
	}
)

// changes says what a change of an item can hold.
func changes(can *store.Can) saveOffer {
	change := saveOffer{Fields: []string{"path", "in"}}
	if no, ok := errors.AsType[*store.Error](can.Words); ok {
		change.WordsBlocked = no.Code
	} else {
		change.Fields, change.WordsUntil = append(change.Fields, "title", "text"), moment(can.Until)
	}
	for _, f := range []struct {
		can    bool
		fields []string
	}{
		{can.Become, []string{kindDocument, fieldTask, fieldIdea}},
		{can.Ask, []string{"ask", "choices", "rows"}},
		{can.Ask || can.Closes, []string{"closes_ms", "closes_after"}},
		{can.Keep, []string{"keep_ms"}},
		{can.Plan, []string{fieldTask, fieldFirst, "needs"}},
		{can.Shelve, []string{fieldIdea}},
		{can.Forget, []string{"forget_older"}},
	} {
		if f.can {
			change.Fields = append(change.Fields, f.fields...)
		}
	}
	return change
}

// offers says what the caller can do with an item now.
func (s *Server) offers(ctx context.Context, me *caller, i *store.Item) (httpwire.Offers[itemOffers], error) {
	can, save := i.Can(me.who(), s.now()), row{Method: http.MethodPut}
	refused := func(err error) error {
		if err == nil {
			return nil
		}
		return refusal(err, &save)
	}
	change := changes(&can)
	drop := dropOffer{}
	if !can.Until.IsZero() && !can.Asks {
		drop.OfferEnds = httpwire.OfferEnds{At: can.Until, Code: store.HourOver}
	}
	take, give, done := httpwire.ErrNotOffered, httpwire.ErrNotOffered, httpwire.ErrNotOffered
	if can.Owned {
		give = refused(can.Give)
	}
	if can.Owned && !can.Taken {
		take = refused(can.Take)
	}
	if can.Work || can.Asks {
		done = refused(can.Done)
	}
	return httpwire.OffersOf(ctx, itemOffers{
		Save: httpwire.OfferOf(change, refused(can.Move)), Drop: httpwire.OfferOf(drop, refused(can.Drop)),
		Take: httpwire.OfferOf(httpwire.None{}, take), Give: httpwire.OfferOf(httpwire.None{}, give), Done: httpwire.OfferOf(httpwire.None{}, done),
	})
}
