package wire

import (
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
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
	CodeFloorsRequired     errcode.Code = "floors_required"
	CodeReplayPending      errcode.Code = "replay_pending"
)

// Codes holds each grelot code's status and remediation. Every one refuses
// before any write, so none is kept as a keyed row's answer.
var Codes = map[errcode.Code]errcode.Spec{
	CodeDraft:              {Status: http.StatusConflict, NoEffect: true, Remediation: "Promote the draft with open first; a draft has no owner."},
	CodeAlreadyOpen:        {Status: http.StatusConflict, NoEffect: true, Remediation: "The task is already open; use take to own it."},
	CodeNotWholeMinutes:    {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Send the duration as a whole number of minutes."},
	CodePersonReserved:     {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only a signed-in person can send the fields named; leave them out."},
	CodeAgentOnly:          {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Only an agent identity can send the fields named; leave them out."},
	CodeIncarnationChanged: {Status: http.StatusConflict, NoEffect: true, Remediation: "Read GET /v1/incarnation again, then send the write once under a new Idempotency-Key."},
	CodeResetStale:         {Status: http.StatusConflict, NoEffect: true, Remediation: "Read the messages again: the reset was applied or they changed since."},
	CodeLeasesPending:      {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "This build cannot end delegate links yet; register without a link."},
	CodeBindingUnconfirmed: {Status: http.StatusForbidden, NoEffect: true, Remediation: "Ask the owner to confirm or transfer this restored identity."},
	CodeFileSetMismatch:    {Status: http.StatusConflict, NoEffect: true, Remediation: "Restore an archive taken from the same file set, with all three parts."},
	CodeFloorsRequired:     {Status: http.StatusConflict, NoEffect: true, Remediation: "Pass the trusted floors with --floors, then import again."},
	CodeReplayPending:      {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Pick a task with GET /v1/tasks and take it by id."},
}

// AddCodes adds every grelot code to c, refusing one c already holds.
func AddCodes(c *httpwire.Catalog) error {
	errs := make([]error, 0, len(Codes))
	for _, code := range slices.Sorted(maps.Keys(Codes)) {
		s := Codes[code]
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
