//go:build linux

package server

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// The codes of the server's own, beside those of the store.
const (
	codeKey      errcode.Code = "key_refused"
	codeCaller   errcode.Code = "caller_unclear"
	codeNoHelper errcode.Code = "not_for_helpers"
	codeReplaced errcode.Code = "replaced"
	codeEnded    errcode.Code = "ended"

	codeNotRegistered = errcode.Code(store.NotRegistered)
	codeTaken         = errcode.Code(store.TakenOver)
)

var facts = reflect.TypeFor[wire.Facts]()

// specs are the codes with what each one means. Nothing has happened when one of them
// comes.
var specs = map[errcode.Code]httpwire.Spec{
	codeKey:           {Status: http.StatusUnauthorized, PreLookup: true, Remediation: "Send the key of this server as Authorization: Bearer."},
	codeCaller:        {Status: http.StatusBadRequest, PreLookup: true, Remediation: "Say who calls in the header that the reason names: Grelot-Machine, Grelot-Session as <tool>:<session>, or Grelot-As with a name of 2 to 48 small letters, digits and dashes."},
	codeNoHelper:      {Status: http.StatusForbidden, PreLookup: true, Remediation: "Leave Grelot-As out: a helper posts and reads, and what is for it goes to its agent."},
	codeNotRegistered: {Status: http.StatusForbidden, PreLookup: true, Detail: facts, Remediation: "Register first. The detail says which name this session had, when it ended and until when it comes back, or which names on this machine a new session can take back."},
	codeTaken:         {Status: http.StatusForbidden, PreLookup: true, Detail: facts, Remediation: "Another session on this machine took the name that the detail gives, at taken_at. Register under another one."},

	code(store.HasName):         {Status: http.StatusConflict, Detail: facts, Remediation: "This session is an agent already, under the name that the detail gives. Change that name instead."},
	code(store.NameTaken):       {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names has this name, or had it a short while ago. Choose another one, or wait until free_at if it is given."},
	code(store.NameWaits):       {Status: http.StatusConflict, Detail: facts, Remediation: "The name waits for its agent until the time in the detail. Choose another one."},
	code(store.RepositoryTaken): {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names works at that path in another repository of the same name. Give one of the two another name on your machine."},
	code(store.NoAgent):         {Status: http.StatusNotFound, Remediation: "Nobody that the field names is there. List the agents."},
	code(store.NoItem):          {Status: http.StatusNotFound, Remediation: "There is no such item, or none that you can read."},
	code(store.NotFollowed):     {Status: http.StatusNotFound, Remediation: "You do not follow this. Read what you follow at /api/me."},
	code(store.NotYours):        {Status: http.StatusForbidden, Remediation: "Somebody else wrote it. Answer it instead."},
	code(store.NoMessage):       {Status: http.StatusConflict, Remediation: "This is work or a document, and not a message."},
	code(store.TakenBack):       {Status: http.StatusConflict, Remediation: "It was taken back. Post a new one."},
	code(store.HourOver):        {Status: http.StatusConflict, Remediation: "A message can be changed or taken back for an hour. Answer it instead: that reaches everybody who had it."},
	code(store.TooDeep):         {Status: http.StatusConflict, Detail: facts, Remediation: "It lies as many levels down as there are. Answer it, or put this into an item above."},
	code(store.Restored):        {Status: http.StatusConflict, Remediation: "A backup was put back since. Ask for the inbox again."},

	codeReplaced: {Status: http.StatusGone, Remediation: "A newer watcher of this session has taken over. Stop this one."},
	codeEnded:    {Status: http.StatusGone, Remediation: "The session has ended. Stop the watcher."},

	httpwire.CodeStaleVersion: {Status: http.StatusPreconditionFailed, Detail: facts, Remediation: "The agent that the detail names has saved it since. Read it again, make the change anew and send its revision."},
}

func code(c store.Code) errcode.Code { return errcode.Code(c) }

func init() {
	for c, s := range specs {
		s.NoEffect = true
		specs[c] = s
	}
}

// refusal makes an answer of an error of the store.
func refusal(err error, method string) error {
	e, ok := errors.AsType[*store.Error](err)
	if !ok {
		return failure(err, method)
	}
	out := &httpwire.Error{Code: code(e.Code)}
	switch e.Code {
	case store.Invalid:
		out.Code = httpwire.CodeInvalidBody
		if method == http.MethodGet || method == http.MethodDelete {
			out.Code = httpwire.CodeBadQuery
		}
		out.Fields = fieldsOf(e, errcode.Code(e.Problem))
	case store.NoAgent:
		out.Fields = fieldsOf(e, out.Code)
	case store.Newer:
		out.Code = httpwire.CodeStaleVersion
	}
	if specs[out.Code].Detail != nil {
		out.Detail = factsOf(e)
	}
	return out
}

func fieldsOf(e *store.Error, c errcode.Code) []errcode.Field {
	if e.Field == "" {
		return nil
	}
	f := errcode.Field{Path: e.Field, Code: c}
	if e.Problem == store.Range {
		f.Range = &errcode.Range{Max: new(int64(e.Most)), Of: errcode.RangeUnit(e.Of)}
	}
	return []errcode.Field{f}
}

func factsOf(e *store.Error) wire.Facts {
	f := wire.Facts{
		SeenAt: moment(e.Seen), FreeAt: moment(e.Free), EndedAt: moment(e.Ended), Until: moment(e.Until), TakenAt: moment(e.Taken),
		Name: e.Name, Path: e.Path, Here: e.Here,
	}
	if e.Code == store.TooDeep {
		f.Most = wire.Count(e.Most)
	}
	for _, h := range e.Had {
		f.Had = append(f.Had, wire.Had{Name: h.Name, Copies: h.Copies})
	}
	return f
}

// failure is what is said when the store itself fails.
func failure(err error, method string) error {
	switch {
	case errors.Is(err, sqlitestore.ErrUnknown) && method != http.MethodGet:
		return &httpwire.Error{Code: httpwire.CodeOutcomeUnknown}
	case errors.Is(err, sqlitestore.ErrUnknown), errors.Is(err, sqlitestore.ErrClosed), errors.Is(err, sqlitestore.ErrBusy), errors.Is(err, sqlitestore.ErrFull):
		return &httpwire.Error{Code: httpwire.CodeStoreUnavailable}
	}
	return err
}

// errorType names an error in the log. Its text could hold what somebody wrote.
func errorType(err error) string { return fmt.Sprintf("%T", err) }

// moment is a time that an answer leaves out when there is none.
func moment(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
