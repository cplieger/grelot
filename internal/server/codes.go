package server

import (
	"net/http"

	"github.com/cplieger/go/errcode"
)

// The codes a grelot handler writes itself.
const (
	CodeNotWholeMinutes   errcode.Code = "duration_not_whole_minutes"
	codePersonReserved    errcode.Code = "name_person_reserved"
	codeAgentOnly         errcode.Code = "identity_agent_only"
	CodeReplayPending     errcode.Code = "replay_pending"
	CodeInboxToken        errcode.Code = "inbox_token_invalid"
	CodeAnnounceAddressed errcode.Code = "announce_addressed"
	codeBodyFields        errcode.Code = "body_fields_conflict"
)

// codeSpecs holds each handler code's status and remediation. Every one
// refuses before any write.
var codeSpecs = map[errcode.Code]errcode.Spec{
	CodeNotWholeMinutes:   {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Send the duration as a whole number of minutes."},
	codePersonReserved:    {Status: http.StatusForbidden, NoEffect: true, Remediation: "Only a signed-in person can send the fields named; leave them out."},
	codeAgentOnly:         {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Only an agent identity can send the fields named; leave them out."},
	CodeReplayPending:     {Status: http.StatusServiceUnavailable, NoEffect: true, Remediation: "Pick a task with GET /api/v1/tasks and take it by id."},
	CodeInboxToken:        {Status: http.StatusConflict, NoEffect: true, Remediation: "Run grelot inbox to read the page again with this credential, then ack the new page."},
	codeBodyFields:        {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Fix the body's fields as the refusal names them, then resend it."},
	CodeAnnounceAddressed: {Status: http.StatusBadRequest, NoEffect: true, Remediation: "Send a reply to an announcement to its sender with grelot post '@<name>' --about=none; post to announce only what everyone must act on, naming nobody or '@all'."},
}
