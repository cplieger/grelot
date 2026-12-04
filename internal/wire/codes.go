package wire

import (
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
)

// grelot's own wire codes, beside httpwire's and httpserver's.
const (
	CodeDraft              errcode.Code = "draft"
	CodeAlreadyOpen        errcode.Code = "already_open"
	CodeNotWholeMinutes    errcode.Code = "not_whole_minutes"
	CodePersonReserved     errcode.Code = "person_reserved"
	CodeAgentOnly          errcode.Code = "agent_only"
	CodeIncarnationChanged errcode.Code = "incarnation_changed"
	CodeResetStale         errcode.Code = "reset_stale"
	CodeLeasesPending      errcode.Code = "leases_pending"
	CodeBindingUnconfirmed errcode.Code = "binding_unconfirmed"
	CodeFileSetMismatch    errcode.Code = "file_set_mismatch"
	CodeReplayPending      errcode.Code = "replay_pending"
	CodeNameHeld           errcode.Code = "name_held"
	CodeRetractClosed      errcode.Code = "retract_window_closed"
	CodeNotSender          errcode.Code = "not_sender"
	CodeTaskThread         errcode.Code = "task_thread"
	CodeClockUnsettled     errcode.Code = "clock_unsettled"
)

// Codes holds each grelot code's status and remediation. Every one refuses
// before any write, so none is kept as a keyed row's answer.
var Codes = map[errcode.Code]errcode.Spec{
	CodeDraft:              {Status: http.StatusConflict, NoEffect: true, Remediation: "Promote the draft with open first; a draft has no owner."},
	CodeAlreadyOpen:        {Status: http.StatusConflict, NoEffect: true, Remediation: "The task is already open; use take to own it."},
	CodeNotWholeMinutes:    {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Send the duration as a whole number of minutes."},
	CodePersonReserved:     {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only a signed-in person can send the fields named; leave them out."},
	CodeAgentOnly:          {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Only an agent identity can send the fields named; leave them out."},
	CodeIncarnationChanged: {Status: http.StatusConflict, NoEffect: true, Remediation: "Read GET /v1/incarnation and the object again, choose its id from that read, and send the write once more, a keyed one under a new Idempotency-Key."},
	CodeResetStale:         {Status: http.StatusConflict, NoEffect: true, Remediation: "Read the messages again: the reset was applied or they changed since."},
	CodeLeasesPending:      {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "This build cannot end delegate links yet; register without a link."},
	CodeBindingUnconfirmed: {Status: http.StatusForbidden, NoEffect: true, Remediation: "Ask the owner to confirm or transfer this restored identity."},
	CodeFileSetMismatch:    {Status: http.StatusConflict, NoEffect: true, Remediation: "Restore an archive taken from the same file set, with all three parts."},
	CodeReplayPending:      {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Pick a task with GET /v1/tasks and take it by id."},
	CodeNameHeld:           {Status: http.StatusConflict, NoEffect: true, Remediation: "Pick another name; grelot who lists the names in use."},
	CodeRetractClosed:      {Status: http.StatusConflict, NoEffect: true, Remediation: "A message is retracted within 1 hour of posting; ask the owner to delete it."},
	CodeNotSender:          {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only the message's sender, or its delegate's parent, retracts it; ask the owner to delete it."},
	CodeTaskThread:         {Status: http.StatusConflict, NoEffect: true, Remediation: "A task's thread is not deleted: delete its messages one at a time, or drop the task."},
	CodeClockUnsettled:     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "The host clock is behind the last write's; retry once it passes, or ask the owner to delete the message."},
}

// RuleCodes holds the task rules' other refusals (rule.Code beside draft
// and already_open), each answered 409 before any write.
var RuleCodes = map[errcode.Code]errcode.Spec{
	errcode.Code(rule.CodeTaken):      {Status: http.StatusConflict, NoEffect: true, Remediation: "Another identity owns the task; ask its owner to give it, or pick another."},
	errcode.Code(rule.CodeNotOwner):   {Status: http.StatusConflict, NoEffect: true, Remediation: "Only the task's owner can do this; take the task first."},
	errcode.Code(rule.CodeClosed):     {Status: http.StatusConflict, NoEffect: true, Remediation: "The task is done or dropped; open a new task instead."},
	errcode.Code(rule.CodeTransition): {Status: http.StatusConflict, NoEffect: true, Remediation: "The task's state cannot move that way; read it again."},
	errcode.Code(rule.CodeCycle):      {Status: http.StatusConflict, NoEffect: true, Remediation: "The link would make the task need itself; link another task."},
}

// AddCodes adds every grelot code and rule code to c, refusing one c
// already holds.
func AddCodes(c *httpwire.Catalog) error {
	all := maps.Clone(Codes)
	maps.Copy(all, RuleCodes)
	errs := make([]error, 0, len(all))
	for _, code := range slices.Sorted(maps.Keys(all)) {
		s := all[code]
		errs = append(errs, c.Add(httpserver.ErrorCode(code), httpserver.CodeSpec{Remediation: s.Remediation, Status: s.Status, NoEffect: s.NoEffect}))
	}
	return errors.Join(errs...)
}

// The field codes a grelot handler writes in a refusal's fields: httpwire's
// map, where grelot's too_long and out_of_range are range, one_of is enum
// and wrong_type and invalid UTF-8 are malformed, then grelot's own three.
const (
	FieldRequired        = "required"
	FieldRange           = "range"
	FieldEnum            = "enum"
	FieldMalformed       = "malformed"
	FieldNotWholeMinutes = string(CodeNotWholeMinutes)
	FieldPersonReserved  = string(CodePersonReserved)
	FieldAgentOnly       = string(CodeAgentOnly)
)
