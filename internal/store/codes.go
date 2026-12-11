package store

import (
	"net/http"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// The codes the store's refusals answer.
const (
	CodeLeasesPending errcode.Code = "leases_pending"
	CodeNameHeld      errcode.Code = "name_held"
	CodeRetractClosed errcode.Code = "retract_window_closed"
	CodeNotSender     errcode.Code = "post_not_sender"
	CodeTaskThread    errcode.Code = "task_thread"
	CodeHoldsWork     errcode.Code = "identity_holds_work"
)

// CodeSpecs answers each store code's status and remediation. Every one
// refuses before any write.
func CodeSpecs() map[errcode.Code]errcode.Spec {
	return map[errcode.Code]errcode.Spec{
		CodeLeasesPending: {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "This build cannot end delegate links yet; register without a link."},
		CodeNameHeld:      {Status: http.StatusConflict, NoEffect: true, Remediation: "Pick another name; grelot who lists the names in use."},
		CodeRetractClosed: {Status: http.StatusConflict, NoEffect: true, Remediation: "A message is retracted within 1 hour of posting; ask the owner to delete it."},
		CodeNotSender:     {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only the message's sender, or its delegate's parent, retracts it; ask the owner to delete it."},
		CodeTaskThread:    {Status: http.StatusConflict, NoEffect: true, Remediation: "A task's thread is not deleted: delete its messages one at a time, or drop the task."},
		CodeHoldsWork:     {Status: http.StatusConflict, NoEffect: true, Remediation: "Give or release your open tasks and release your reservations, or wait for them to be freed; then retire again."},
	}
}

// RowOwner answers the row sentinels every store returns as httpwire's
// codes.
var RowOwner = &httpwire.Owner{
	Name: "store",
	Sentinels: map[string]error{
		"ErrNotFound": ErrNotFound,
		"ErrStale":    ErrStale,
	},
	Codes: []httpwire.OwnerCode{
		{Err: ErrNotFound, Code: "not_found"},
		{Err: ErrStale, Code: "stale_version"},
	},
}

// FeedOwner puts store_unavailable in the change feed row's union.
var FeedOwner = &httpwire.Owner{
	Name:      "feed",
	Sentinels: map[string]error{"ErrFeedUnserved": ErrFeedUnserved},
	Codes:     []httpwire.OwnerCode{{Err: ErrFeedUnserved, Code: "store_unavailable"}},
}

// RemovalOwner answers the message store's removal refusals. It is apart
// from RowOwner because a row's error union takes every code of every
// owner it lists.
var RemovalOwner = &httpwire.Owner{
	Name: "removal",
	Sentinels: map[string]error{
		"ErrRetractClosed": ErrRetractClosed,
		"ErrNotSender":     ErrNotSender,
		"ErrTaskThread":    ErrTaskThread,
	},
	Codes: []httpwire.OwnerCode{
		{Err: ErrRetractClosed, Code: CodeRetractClosed},
		{Err: ErrNotSender, Code: CodeNotSender},
		{Err: ErrTaskThread, Code: CodeTaskThread},
	},
}

// IdentityOwner answers the identity store's retirement refusal.
var IdentityOwner = &httpwire.Owner{
	Name:      "identity",
	Sentinels: map[string]error{"ErrHoldsWork": ErrHoldsWork},
	Codes:     []httpwire.OwnerCode{{Err: ErrHoldsWork, Code: CodeHoldsWork}},
}

// AgentsOwner answers the identity store's delegate-link refusal.
var AgentsOwner = &httpwire.Owner{
	Name:      "agents",
	Sentinels: map[string]error{"ErrLeasesPending": ErrLeasesPending},
	Codes:     []httpwire.OwnerCode{{Err: ErrLeasesPending, Code: CodeLeasesPending}},
}
