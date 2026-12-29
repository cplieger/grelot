//go:build linux

package server

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/errcode"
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

// offers says what the caller can do with an item now.
func (s *Server) offers(ctx context.Context, me *caller, i *store.Item) (httpwire.Offers[itemOffers], error) {
	can, save := i.Can(me.who(), s.now()), s.guard.rows["items.save"]
	refused := func(err error) error {
		if err == nil {
			return nil
		}
		return refusal(err, &save)
	}
	change := saveOffer{Fields: []string{"path", "in"}}
	if no, ok := errors.AsType[*store.Error](can.Words); ok {
		change.WordsBlocked = no.Code
	} else {
		change.Fields, change.WordsUntil = append(change.Fields, "title", "text"), moment(can.Until)
	}
	if can.Become {
		change.Fields = append(change.Fields, "document", "task", "idea")
	}
	if can.Ask {
		change.Fields = append(change.Fields, "ask", "choices", "rows")
	}
	if can.Ask || can.Closes {
		change.Fields = append(change.Fields, "closes_ms", "closes_after")
	}
	if can.Keep {
		change.Fields = append(change.Fields, "keep_ms")
	}
	if can.Plan {
		change.Fields = append(change.Fields, "task", "first", "needs")
	}
	if can.Shelve {
		change.Fields = append(change.Fields, "idea")
	}
	drop := dropOffer{}
	if !can.Until.IsZero() {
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
