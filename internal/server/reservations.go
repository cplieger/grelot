package server

import (
	"context"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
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

// ReservationRow is a reservation, its holder and queue under their
// current names.
type ReservationRow struct {
	Expires time.Time          `json:"expires"`
	Task    *wire.TaskID       `json:"task,omitempty"`
	Holder  IdentityRef        `json:"holder"`
	Path    wire.WorkPath      `json:"path"`
	Reason  string             `json:"reason"`
	Queue   []IdentityRef      `json:"queue"`
	ID      wire.ReservationID `json:"id"`
}

// HoldersQuery is the paths whose holders a call asks for.
type HoldersQuery struct {
	Path wire.WorkPaths `json:"path"`
}

// HoldersAnswer is the reservations on each path asked or above it.
type HoldersAnswer struct {
	Holders []ReservationRow `json:"holders"`
}

func reservationRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{storeOwner}
	keyedCodes := []httpserver.ErrorCode{grelotCode(wire.CodeIncarnationChanged)}
	return []httpwire.Endpoint{
		{
			Name: "reservations.create", Method: http.MethodPost, Path: "/reservations", Summary: "Reserve a path",
			Description: "Tells other agents the caller works on a path, for a time to live in whole minutes.",
			Request:     reflect.TypeFor[ReserveBody](), Response: reflect.TypeFor[ReservationRow](),
			Status: http.StatusCreated, Access: accessAgent, Keyed: true, Owners: owners,
			Codes: append([]httpserver.ErrorCode{grelotCode(wire.CodeNotWholeMinutes)}, keyedCodes...),
		},
		{
			Name: "reservations.list", Method: http.MethodGet, Path: "/reservations", Summary: "List reservations",
			Description: "Lists the caller's reservations.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[ReservationRow]](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "reservations.renew", Method: http.MethodPatch, Path: "/reservations/{id}", Summary: "Renew a reservation",
			Description: "Moves the caller's reservation's expiry to a time to live from now.",
			Params:      reflect.TypeFor[ReservationParams](), Request: reflect.TypeFor[RenewBody](),
			Response: reflect.TypeFor[ReservationRow](), Access: accessAgent, Keyed: true, Owners: owners,
			Codes: append([]httpserver.ErrorCode{grelotCode(wire.CodeNotWholeMinutes)}, keyedCodes...),
		},
		{
			Name: "reservations.release", Method: http.MethodDelete, Path: "/reservations/{id}", Summary: "Release a reservation",
			Description: "Ends the caller's reservation, handing the path to the first in its queue.",
			Params:      reflect.TypeFor[ReservationParams](),
			Access:      accessAgent, Keyed: true, Owners: owners, Codes: keyedCodes,
		},
		{
			Name: "holders.list", Method: http.MethodGet, Path: "/holders", Summary: "Who holds these paths",
			Description: "Answers the reservations on each path named or on a path above it.",
			Query:       reflect.TypeFor[HoldersQuery](), Response: reflect.TypeFor[HoldersAnswer](),
			Access: accessAgentOrOwner, Owners: owners,
		},
	}
}

func (s *Server) reservationBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("reservations.create", s.reserve),
		httpwire.Bind("reservations.list", s.reservations),
		httpwire.Bind("reservations.renew", s.renew),
		httpwire.Bind("reservations.release", s.release),
		httpwire.Bind("holders.list", s.holders),
	}
}

// ttl refuses a time to live that is not whole minutes.
func ttl(ms wire.TTLMS) (time.Duration, error) {
	if ms%60_000 != 0 {
		return 0, refuse(grelotCode(wire.CodeNotWholeMinutes), "ttl_ms", wire.FieldNotWholeMinutes, "a time to live is a whole number of minutes")
	}
	return time.Duration(ms) * time.Millisecond, nil
}

func (s *Server) reserve(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ReserveBody, httpwire.None]) (ReservationRow, error) {
	d, err := ttl(c.Body.TTLMS)
	if err != nil {
		return ReservationRow{}, err
	}
	r := &store.Reservation{Expires: s.now().Add(d), Path: c.Body.Path, Reason: string(c.Body.Reason), Holder: callerOf(ctx).ID}
	if c.Body.Task != nil {
		r.Task = *c.Body.Task
	}
	got, err := s.stores.Reservations.Reserve(ctx, r)
	if err != nil {
		return ReservationRow{}, err
	}
	rows, err := s.reservationRows(ctx, []store.Reservation{got})
	if err != nil {
		return ReservationRow{}, err
	}
	return rows[0], nil
}

func (s *Server) reservations(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[ReservationRow], error) {
	p, err := s.stores.Reservations.Reservations(ctx, callerOf(ctx).ID, window(c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[ReservationRow]{}, err
	}
	rows, err := s.reservationRows(ctx, p.Rows)
	if err != nil {
		return httpwire.List[ReservationRow]{}, err
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) renew(ctx context.Context, c httpwire.Call[ReservationParams, httpwire.None, RenewBody, httpwire.None]) (ReservationRow, error) {
	d, err := ttl(c.Body.TTLMS)
	if err != nil {
		return ReservationRow{}, err
	}
	got, err := s.stores.Reservations.Renew(ctx, c.Params.ID, callerOf(ctx).ID, s.now().Add(d))
	if err != nil {
		return ReservationRow{}, err
	}
	rows, err := s.reservationRows(ctx, []store.Reservation{got})
	if err != nil {
		return ReservationRow{}, err
	}
	return rows[0], nil
}

func (s *Server) release(ctx context.Context, c httpwire.Call[ReservationParams, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	return httpwire.None{}, s.stores.Reservations.Release(ctx, c.Params.ID, callerOf(ctx).ID)
}

func (s *Server) holders(ctx context.Context, c httpwire.Call[httpwire.None, HoldersQuery, httpwire.None, httpwire.None]) (HoldersAnswer, error) {
	rs, err := s.stores.Reservations.Holders(ctx, c.Query.Path)
	if err != nil {
		return HoldersAnswer{}, err
	}
	rows, err := s.reservationRows(ctx, rs)
	return HoldersAnswer{Holders: rows}, err
}

// reservationRows renders rs with every identity under its current name.
func (s *Server) reservationRows(ctx context.Context, rs []store.Reservation) ([]ReservationRow, error) {
	var ids []wire.IdentityID
	for i := range rs {
		ids = append(append(ids, rs[i].Holder), rs[i].Queue...)
	}
	names, err := s.stores.Identities.Names(ctx, ids)
	if err != nil {
		return nil, err
	}
	ref := func(id wire.IdentityID) IdentityRef { return IdentityRef{ID: id, Name: names[id]} }
	rows := make([]ReservationRow, len(rs))
	for i := range rs {
		r := &rs[i]
		rows[i] = ReservationRow{Expires: r.Expires, Holder: ref(r.Holder), Path: r.Path, Reason: r.Reason, ID: r.ID, Queue: make([]IdentityRef, len(r.Queue))}
		for j, q := range r.Queue {
			rows[i].Queue[j] = ref(q)
		}
		if r.Task != 0 {
			t := r.Task
			rows[i].Task = &t
		}
	}
	return rows, nil
}
