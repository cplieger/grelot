package server

import (
	"context"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ReserveBody is a new reservation of Path, held TTLMS.
type ReserveBody struct {
	Task   *wire.TaskID  `json:"task,omitempty"`
	Path   wire.WorkPath `json:"path"`
	Reason wire.Reason   `json:"reason"`
	TTLMS  wire.TTLMS    `json:"ttl_ms"`
}

// RenewBody moves a reservation's expiry to TTLMS from now.
type RenewBody struct {
	TTLMS wire.TTLMS `json:"ttl_ms"`
}

// ReservationParams names a reservation.
type ReservationParams struct {
	ID wire.ReservationID `json:"id"`
}

// ReservationRow is a reservation with its holder under its current name.
type ReservationRow struct {
	Expires time.Time          `json:"expires"`
	Task    *wire.TaskID       `json:"task,omitempty"`
	Path    wire.WorkPath      `json:"path"`
	Reason  string             `json:"reason"`
	Holder  IdentityRef        `json:"holder"`
	ID      wire.ReservationID `json:"id"`
}

// ReservationsQuery is a reservations page: the caller's own, or with
// Path every identity's on the path, above it or under it.
type ReservationsQuery struct {
	Path *wire.WorkPath `json:"path,omitempty"`
	httpwire.Page
}

// ReleasedRow is a freed reservation: who last held Path, and since when
// and why it is free.
type ReleasedRow struct {
	FreedSince time.Time          `json:"freed_since"`
	Task       *wire.TaskID       `json:"task,omitempty"`
	Path       wire.WorkPath      `json:"path"`
	Reason     store.FreedReason  `json:"freed_reason"`
	LastHolder PreviousHolder     `json:"last_holder"`
	ID         wire.ReservationID `json:"id"`
}

// ReservationsAnswer is a page of held reservations and, for a path, the
// released rows overlapping it, apart from the held ones.
type ReservationsAnswer struct {
	Released []ReleasedRow `json:"released"`
	httpwire.List[ReservationRow]
}

// HoldersQuery is the paths whose holders a call asks for.
type HoldersQuery struct {
	Path wire.WorkPaths `json:"path"`
}

// HoldersAnswer is the reservations other identities hold on each path
// asked or above it.
type HoldersAnswer struct {
	Holders []ReservationRow `json:"holders"`
}

func reservationRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	return []httpwire.Endpoint{
		{
			Name: "reservations.create", Method: http.MethodPost, Path: "/reservations", Summary: "Reserve a path",
			Description: "Tells other agents the caller works on a path, for a time to live in whole minutes; a path another agent holds, at, above or under it, is refused naming the holder.",
			Request:     reflect.TypeFor[ReserveBody](), Response: reflect.TypeFor[ReservationRow](),
			Status: http.StatusCreated, Access: accessAgent, Owners: []*httpwire.Owner{store.RowOwner, store.ReservationOwner},
			Codes: []errcode.Code{CodeNotWholeMinutes},
		},
		{
			Name: "reservations.list", Method: http.MethodGet, Path: "/reservations", Summary: "List reservations",
			Description: "Lists the caller's reservations, or with path every reservation on the path, above it or under it, and the released rows there apart from the held ones.",
			Query:       reflect.TypeFor[ReservationsQuery](), Response: reflect.TypeFor[ReservationsAnswer](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: listOwners,
		},
		{
			Name: "reservations.renew", Method: http.MethodPost, Path: "/reservations/{id}/renew", Summary: "Renew a reservation",
			Description: "Moves the caller's reservation's expiry to a time to live from now.",
			Params:      reflect.TypeFor[ReservationParams](), Request: reflect.TypeFor[RenewBody](),
			Response: reflect.TypeFor[ReservationRow](), Access: accessAgent, Owners: owners,
			Codes: []errcode.Code{CodeNotWholeMinutes},
		},
		{
			Name: "reservations.release", Method: http.MethodPost, Path: "/reservations/{id}/release", Summary: "Release a reservation",
			Description: "Ends the caller's reservation, freeing the path.",
			Params:      reflect.TypeFor[ReservationParams](),
			Access:      accessAgent, Owners: owners,
		},
		{
			Name: "holders.list", Method: http.MethodGet, Path: "/holders", Summary: "Who holds these paths",
			Description: "Answers the reservations other identities than the caller and its parent hold on each path named or on a path above it.",
			Query:       reflect.TypeFor[HoldersQuery](), Response: reflect.TypeFor[HoldersAnswer](),
			Personal: true, Access: accessAgentOrOwner, Owners: owners,
		},
	}
}

func (s *Server) reservationBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("reservations.create", s.reserve),
		bind("reservations.list", s.reservations),
		bind("reservations.renew", s.renew),
		bind("reservations.release", s.release),
		bind("holders.list", s.holders),
	}
}

// ttl refuses a time to live that is not whole minutes.
func ttl(ms wire.TTLMS) (time.Duration, error) {
	if ms%60_000 != 0 {
		return 0, refuse(CodeNotWholeMinutes, "a time to live is a whole number of minutes", errcode.FieldErrors{{Path: "ttl_ms", Code: CodeNotWholeMinutes}})
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func (s *Server) reserve(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ReserveBody, httpwire.None]) (ReservationRow, error) {
	d, err := ttl(c.Body.TTLMS)
	if err != nil {
		return ReservationRow{}, err
	}
	r := &store.Reservation{Expires: s.now().Add(d), Path: ids.WorkPath(c.Body.Path), Reason: string(c.Body.Reason), Holder: callerOf(ctx).ID}
	if c.Body.Task != nil {
		r.Task = ids.Task(*c.Body.Task)
	}
	got, err := s.stores.Reservations.Reserve(ctx, r)
	if err != nil {
		return ReservationRow{}, err
	}
	return reservationRowsOf(got.Names, []store.Reservation{got.Reservation})[0], nil
}

func (s *Server) reservations(ctx context.Context, c httpwire.Call[httpwire.None, ReservationsQuery, httpwire.None, httpwire.None]) (ReservationsAnswer, error) {
	w := window(ctx, c.Position, c.Backward, c.Limit)
	var on store.PathReservations
	var err error
	if c.Query.Path != nil {
		on, err = s.stores.Reservations.OnPath(ctx, ids.WorkPath(*c.Query.Path), w)
	} else {
		on.Held, err = s.stores.Reservations.Reservations(ctx, callerOf(ctx).ID, w)
	}
	if err != nil {
		return ReservationsAnswer{}, err
	}
	who := make([]ids.Identity, 0, len(on.Held.Rows)+len(on.Released))
	for i := range on.Held.Rows {
		who = append(who, on.Held.Rows[i].Holder)
	}
	for i := range on.Released {
		who = append(who, on.Released[i].LastHolder)
	}
	names, err := s.stores.Identities.Names(ctx, who)
	if err != nil {
		return ReservationsAnswer{}, err
	}
	list, err := listOf(c.SealNext, c.SealPrev, reservationRowsOf(names, on.Held.Rows), &on.Held)
	if err != nil {
		return ReservationsAnswer{}, err
	}
	out := ReservationsAnswer{List: list, Released: make([]ReleasedRow, len(on.Released))}
	for i := range on.Released {
		r := &on.Released[i]
		out.Released[i] = ReleasedRow{FreedSince: r.FreedSince, LastHolder: previousOf(names, r.LastHolder), Path: wire.WorkPath(r.Path), Reason: r.Reason, ID: wire.ReservationID(r.ID)}
		if r.Task != 0 {
			out.Released[i].Task = new(wire.TaskID(r.Task))
		}
	}
	return out, nil
}

func (s *Server) renew(ctx context.Context, c httpwire.Call[ReservationParams, httpwire.None, RenewBody, httpwire.None]) (ReservationRow, error) {
	d, err := ttl(c.Body.TTLMS)
	if err != nil {
		return ReservationRow{}, err
	}
	got, err := s.stores.Reservations.Renew(ctx, ids.Reservation(c.Params.ID), callerOf(ctx).ID, s.now().Add(d))
	if err != nil {
		return ReservationRow{}, err
	}
	return reservationRowsOf(got.Names, []store.Reservation{got.Reservation})[0], nil
}

func (s *Server) release(ctx context.Context, c httpwire.Call[ReservationParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	return httpwire.None{}, s.stores.Reservations.Release(ctx, ids.Reservation(c.Params.ID), callerOf(ctx).ID)
}

func (s *Server) holders(ctx context.Context, c httpwire.Call[httpwire.None, HoldersQuery, httpwire.None, httpwire.None]) (HoldersAnswer, error) {
	rs, err := s.stores.Reservations.Holders(ctx, textsAs[ids.WorkPath](c.Query.Path), callerOf(ctx).ID)
	if err != nil {
		return HoldersAnswer{}, err
	}
	rows, err := s.reservationRows(ctx, rs)
	return HoldersAnswer{Holders: rows}, err
}

// reservationRows renders rs with each holder under its current name.
func (s *Server) reservationRows(ctx context.Context, rs []store.Reservation) ([]ReservationRow, error) {
	who := make([]ids.Identity, len(rs))
	for i := range rs {
		who[i] = rs[i].Holder
	}
	names, err := s.stores.Identities.Names(ctx, who)
	if err != nil {
		return nil, err
	}
	return reservationRowsOf(names, rs), nil
}

// reservationRowsOf renders rs under the names names holds.
func reservationRowsOf(names map[ids.Identity]store.Named, rs []store.Reservation) []ReservationRow {
	rows := make([]ReservationRow, len(rs))
	for i := range rs {
		r := &rs[i]
		rows[i] = ReservationRow{Expires: r.Expires, Holder: refOf(names, r.Holder), Path: wire.WorkPath(r.Path), Reason: r.Reason, ID: wire.ReservationID(r.ID)}
		if r.Task != 0 {
			rows[i].Task = new(wire.TaskID(r.Task))
		}
	}
	return rows
}
