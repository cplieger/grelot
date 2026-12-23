package store

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
)

// The codes the store's refusals answer.
const (
	CodeLeasesPending   errcode.Code = "leases_pending"
	CodeNameHeld        errcode.Code = "name_held"
	CodeRetractClosed   errcode.Code = "retract_window_closed"
	CodeNotSender       errcode.Code = "post_not_sender"
	CodeHoldsWork       errcode.Code = "identity_holds_work"
	codeReservationHeld errcode.Code = "reservation_held"
	CodeCursorMismatch  errcode.Code = "cursor_reader_mismatch"
	CodeHasDelegates    errcode.Code = "identity_has_delegates"

	CodeRootUnknown       errcode.Code = "root_unknown"
	CodeRootKindMismatch  errcode.Code = "root_kind_mismatch"
	CodeRootElsewhere     errcode.Code = "root_elsewhere"
	CodePollClosed        errcode.Code = "poll_closed"
	codePollUnreached     errcode.Code = "poll_unreached"
	CodePollChoiceUnknown errcode.Code = "poll_choice_unknown"
	CodePollVoted         errcode.Code = "poll_voted"
	CodeReplaceRemoved    errcode.Code = "replace_removed"
	CodeReplacePoll       errcode.Code = "replace_poll"

	codeNotFound    errcode.Code = "not_found"
	codeUnavailable errcode.Code = "store_unavailable"
)

// RootDetail names the root a root_kind_mismatch's id resolves to.
type RootDetail struct {
	Root RootRef `json:"root"`
}

// ClosedDetail is a poll_closed poll's close.
type ClosedDetail struct {
	ClosesAt time.Time `json:"closes_at"`
}

// OptionsDetail is a poll_choice_unknown poll's option keys, in order.
type OptionsDetail struct {
	Options []string `json:"options"`
}

// BallotDetail is a poll_voted voter's live ballot.
type BallotDetail struct {
	Ballot ids.MessageRef `json:"ballot"`
}

// NotAgent is the line for a name that matches no identity, which the
// server answers and the CLI prints for a post's unmatched names.
func NotAgent(name ids.Name) string {
	return "@" + string(name) + " is not an agent: grelot who lists every agent"
}

// CodeSpecs answers each store code's status, remediation and detail.
// Every one refuses before any write.
func CodeSpecs() map[errcode.Code]httpwire.Spec {
	return map[errcode.Code]httpwire.Spec{
		CodeLeasesPending:   {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "This build serves no delegate links; register without a link."},
		CodeNameHeld:        {Status: http.StatusConflict, NoEffect: true, Remediation: "Pick another name; grelot who lists the names in use."},
		CodeRetractClosed:   {Status: http.StatusConflict, NoEffect: true, Remediation: "A message is retracted within 1 hour of posting; ask the owner to delete it."},
		CodeNotSender:       {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only the message's sender, or its delegate's parent, retracts it; ask the owner to delete it."},
		CodeHoldsWork:       {Status: http.StatusConflict, NoEffect: true, Remediation: "Give or release your open tasks and release your reservations, or wait for them to be freed; then retire again."},
		codeReservationHeld: {Status: http.StatusConflict, NoEffect: true, Remediation: "Ask the holder with grelot post '@<name>' --about=none, or reserve again once grelot reservations <path> shows it free."},
		CodeCursorMismatch:  {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Read the list again from its first page, without a cursor."},
		CodeHasDelegates:    {Status: http.StatusConflict, NoEffect: true, Remediation: "Prefix grelot as <handle> to act as a delegate, or add --self to act as this session's own identity."},

		CodeRootUnknown: {Status: http.StatusNotFound, NoEffect: true, Remediation: "Nothing live has that id: grelot history lists posts and polls, grelot work lists tasks."},
		CodeRootKindMismatch: {
			Status: http.StatusBadRequest, NoEffect: true, Detail: reflect.TypeFor[RootDetail](),
			Remediation: "That id belongs to another kind of root: comment on or follow a task with task:T<n> and grelot work follow, vote with --about=poll:<id> --choice=<key>.",
		},
		CodeRootElsewhere: {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Only posts in path threads and polls take comments; reply to a direct post or an announcement with grelot post '@<name>' --about=none."},
		CodePollClosed: {
			Status: http.StatusConflict, NoEffect: true, Detail: reflect.TypeFor[ClosedDetail](),
			Remediation: "The poll has closed; read its result with grelot history --about=poll:<id>.",
		},
		codePollUnreached: {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only an agent the poll reached votes in it; ask its author to name you in a new poll."},
		CodePollChoiceUnknown: {
			Status: http.StatusBadRequest, NoEffect: true, Detail: reflect.TypeFor[OptionsDetail](),
			Remediation: "That is not one of the poll's options; its options are in the detail and in grelot history --about=poll:<id>.",
		},
		CodePollVoted: {
			Status: http.StatusConflict, NoEffect: true, Detail: reflect.TypeFor[BallotDetail](),
			Remediation: "You already voted in this poll: replace your ballot with grelot replace post:<ballot> <subject> --choice=<key> while its hour lasts.",
		},
		CodeReplaceRemoved: {Status: http.StatusConflict, NoEffect: true, Remediation: "That post was removed: post the text again."},
		CodeReplacePoll:    {Status: http.StatusConflict, NoEffect: true, Remediation: "A poll is not replaced: retract it within its hour and open a new one."},
	}
}

// RowOwner answers the row sentinels every store returns as httpwire's
// codes.
var RowOwner = &httpwire.Owner{
	Name: "store",
	Sentinels: map[string]error{
		"ErrNotFound":    ErrNotFound,
		"ErrStale":       ErrStale,
		"ErrUnavailable": ErrUnavailable,
	},
	Codes: []httpwire.OwnerCode{
		{Err: ErrNotFound, Code: codeNotFound},
		{Err: ErrStale, Code: "stale_version"},
		{Err: ErrUnavailable, Code: codeUnavailable},
	},
}

// CursorOwner answers a list position the store refuses for its reader.
// httpwire's own cursor_invalid is the binder's alone, so a refusal found
// in the page's read transaction answers its own code.
var CursorOwner = &httpwire.Owner{
	Name:      "lists",
	Sentinels: map[string]error{"ErrCursorMismatch": ErrCursorMismatch},
	Codes:     []httpwire.OwnerCode{{Err: ErrCursorMismatch, Code: CodeCursorMismatch}},
}

// FeedOwner puts store_unavailable in the change feed row's union.
var FeedOwner = &httpwire.Owner{
	Name:      "feed",
	Sentinels: map[string]error{"ErrFeedUnserved": ErrFeedUnserved},
	Codes:     []httpwire.OwnerCode{{Err: ErrFeedUnserved, Code: codeUnavailable}},
}

// RemovalOwner answers the message store's retract refusals, which a
// replace shares. Each owner here is one row group's codes, since a row's
// error union takes every code of every owner it lists.
var RemovalOwner = &httpwire.Owner{
	Name: "removal",
	Sentinels: map[string]error{
		"ErrRetractClosed": ErrRetractClosed,
		"ErrNotSender":     ErrNotSender,
	},
	Codes: []httpwire.OwnerCode{
		{Err: ErrRetractClosed, Code: CodeRetractClosed},
		{Err: ErrNotSender, Code: CodeNotSender},
	},
}

// ReplaceOwner answers a replace of a removed message. A replace of a
// poll, and a ballot's refusals on it, the posts replace row answers
// itself, so the announcements row lists none of them.
var ReplaceOwner = &httpwire.Owner{
	Name:      "replace",
	Sentinels: map[string]error{"ErrReplaceRemoved": ErrReplaceRemoved},
	Codes:     []httpwire.OwnerCode{{Err: ErrReplaceRemoved, Code: CodeReplaceRemoved}},
}

// RootOwner answers the refusals of resolving a comment's, a follow's or a
// poll's root.
var RootOwner = &httpwire.Owner{
	Name: "root",
	Sentinels: map[string]error{
		"ErrRootUnknown":      ErrRootUnknown,
		"ErrRootKindMismatch": ErrRootKindMismatch,
		"ErrRootElsewhere":    ErrRootElsewhere,
	},
	Types:   map[string]reflect.Type{"RootError": reflect.TypeFor[*RootError]()},
	Through: map[string]string{"RootError": "answered through the Err sentinel it wraps; the handler adds the detail and the field"},
	Codes: []httpwire.OwnerCode{
		{Err: ErrRootUnknown, Code: CodeRootUnknown},
		{Err: ErrRootKindMismatch, Code: CodeRootKindMismatch},
		{Err: ErrRootElsewhere, Code: CodeRootElsewhere},
	},
}

// PollOwner answers a ballot's refusals by its poll.
var PollOwner = &httpwire.Owner{
	Name: "poll",
	Sentinels: map[string]error{
		"ErrPollClosed":        ErrPollClosed,
		"ErrPollUnreached":     ErrPollUnreached,
		"ErrPollChoiceUnknown": ErrPollChoiceUnknown,
		"ErrPollVoted":         ErrPollVoted,
	},
	Codes: []httpwire.OwnerCode{
		{Err: ErrPollClosed, Code: CodePollClosed},
		{Err: ErrPollUnreached, Code: codePollUnreached},
		{Err: ErrPollChoiceUnknown, Code: CodePollChoiceUnknown},
		{Err: ErrPollVoted, Code: CodePollVoted},
	},
}

// NameOwner answers a held name and a name that matches no identity, on
// every row whose union lists name_held or not_found.
var NameOwner = &httpwire.Owner{
	Name: "names",
	Types: map[string]reflect.Type{
		"NameHeldError":    reflect.TypeFor[*NameHeldError](),
		"UnknownNameError": reflect.TypeFor[*UnknownNameError](),
	},
	Codes: []httpwire.OwnerCode{
		{Type: reflect.TypeFor[*NameHeldError](), Code: CodeNameHeld, Answer: func(err error, _ time.Time) *httpwire.Error {
			e, _ := errors.AsType[*NameHeldError](err)
			return &httpwire.Error{Code: CodeNameHeld, Reason: e.Reason, Message: "@" + string(e.Name) + " is held by another identity: pick another name"}
		}},
		{Type: reflect.TypeFor[*UnknownNameError](), Code: codeNotFound, Answer: func(err error, _ time.Time) *httpwire.Error {
			e, _ := errors.AsType[*UnknownNameError](err)
			return &httpwire.Error{Code: codeNotFound, Message: NotAgent(e.Name)}
		}},
	},
}

// ReservationOwner answers a reservation refused on a held path, naming its
// holder.
var ReservationOwner = &httpwire.Owner{
	Name:  "reservation",
	Types: map[string]reflect.Type{"ReservationHeldError": reflect.TypeFor[*ReservationHeldError]()},
	Codes: []httpwire.OwnerCode{{Type: reflect.TypeFor[*ReservationHeldError](), Code: codeReservationHeld, Answer: func(err error, _ time.Time) *httpwire.Error {
		e, _ := errors.AsType[*ReservationHeldError](err)
		task := ""
		if e.Task != 0 {
			task = fmt.Sprintf("T%d ", e.Task)
		}
		return &httpwire.Error{Code: codeReservationHeld, Message: fmt.Sprintf("%s is reserved by @%s until %s for %s%q (reservation %d)", e.Path, e.Holder, e.Expires.UTC().Format(time.RFC3339), task, e.Reason, e.ID)}
	}}},
}

// IdentityOwner answers the identity store's retirement refusal.
var IdentityOwner = &httpwire.Owner{
	Name:      "identity",
	Sentinels: map[string]error{"ErrHoldsWork": ErrHoldsWork},
	Codes:     []httpwire.OwnerCode{{Err: ErrHoldsWork, Code: CodeHoldsWork}},
}

// DelegatesOwner answers the delegate gate, on every row whose union
// lists identity_has_delegates.
var DelegatesOwner = &httpwire.Owner{
	Name:  "delegates",
	Types: map[string]reflect.Type{"DelegatesError": reflect.TypeFor[*DelegatesError]()},
	Codes: []httpwire.OwnerCode{{Type: reflect.TypeFor[*DelegatesError](), Code: CodeHasDelegates, Answer: func(err error, _ time.Time) *httpwire.Error {
		e, _ := errors.AsType[*DelegatesError](err)
		handles := make([]string, len(e.Handles))
		for i, h := range e.Handles {
			handles[i] = "@" + string(h)
		}
		return &httpwire.Error{Code: CodeHasDelegates, Message: "this session has delegates (" + strings.Join(handles, ", ") +
			"): a subagent or workflow step runs grelot as <its handle> …; the identity that granted them adds --self"}
	}}},
}

// AgentsOwner answers the identity store's delegate-link refusal.
var AgentsOwner = &httpwire.Owner{
	Name:      "agents",
	Sentinels: map[string]error{"ErrDelegateLinksUnserved": ErrDelegateLinksUnserved},
	Codes:     []httpwire.OwnerCode{{Err: ErrDelegateLinksUnserved, Code: CodeLeasesPending}},
}
