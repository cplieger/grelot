//go:build linux

package server

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// The codes of the server's own, beside those of the store.
const (
	codeCaller   errcode.Code = "caller_unclear"
	codeNoHelper errcode.Code = "not_for_helpers"
	codeReplaced errcode.Code = "replaced"
	codeEnded    errcode.Code = "ended"
	codePushed   errcode.Code = "pushed"
	codeTooMany  errcode.Code = "too_many_posts"
	codeStops    errcode.Code = "stopping"
	codeNotOpen  errcode.Code = condNotOpen
	codeKeyAway  errcode.Code = "key_file_away"
)

var facts = reflect.TypeFor[wire.Facts]()

// specs are the codes with what each one means. Nothing has happened when one of them
// comes.
var specs = map[errcode.Code]httpwire.Spec{
	codeCaller:          {Status: http.StatusBadRequest, Remediation: "Say who calls in the header that the reason names: Grelot-Session as <tool>:<session> with a tool of small letters, digits and dashes, or Grelot-As with a name of 2 to 48 small letters, digits and dashes."},
	codeNotOpen:         {Status: http.StatusServiceUnavailable, RetryAfter: time.Minute, Remediation: "The store of the server is gone or cannot be read, and nothing was put in its place. Whoever runs the server finds in its log and in its health what helps."},
	codeNoHelper:        {Status: http.StatusForbidden, Remediation: "Leave Grelot-As out: a helper posts and reads, and what is for it goes to its agent."},
	store.NotRegistered: {Status: http.StatusForbidden, Detail: facts, Remediation: "Register first. The detail says which name this session had, when it ended and until when it comes back, or which names on this machine a new session can take back."},
	store.TakenOver:     {Status: http.StatusForbidden, Detail: facts, Remediation: "Another session on this machine took the name that the detail gives, at taken_at. Register under another one."},

	store.HasName:          {Status: http.StatusConflict, Detail: facts, Remediation: "This session is an agent already, under the name that the detail gives. Change that name instead."},
	store.NameTaken:        {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names has this name, or had it a short while ago. Choose another one, or wait until free_at if it is given."},
	store.NameWaits:        {Status: http.StatusConflict, Detail: facts, Remediation: "The name waits for its agent until the time in the detail. Choose another one."},
	store.RepositoryTaken:  {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names works in another repository that has the same path as the one the field names. Without a name another path of this call does. Give one of the two another name on your machine."},
	store.NoAgent:          {Status: http.StatusNotFound, Remediation: "Nobody that the field names is there. List the agents."},
	store.NoConnection:     {Status: http.StatusNotFound, Remediation: "There is no such connection. List them."},
	webhook.CodeNotAllowed: {Status: http.StatusBadRequest, Remediation: "The server does not call this address. A public one needs https. An address of its own machine is never called, and none that only the next device reaches."},
	codeKeyAway:            {Status: http.StatusConflict, Remediation: "The server does not have its own key file, and that seals what a connection keeps. Whoever runs it finds at /api/status what helps."},
	store.NoItem:           {Status: http.StatusNotFound, Remediation: "There is no such item, or none that you can read."},
	store.NotFollowed:      {Status: http.StatusNotFound, Remediation: "You do not follow this. Read what you follow at /api/me."},
	store.NotYours:         {Status: http.StatusForbidden, Detail: facts, Remediation: "The agent that the detail names wrote it, or has it. Answer it instead."},
	store.NotTaken:         {Status: http.StatusConflict, Remediation: "Nobody has this document now. Take it first."},
	store.HasOwner:         {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names has it, since that time. No message can wake it since idle_since, if that is given. Ask for it in an answer: only the agent and the user give it on."},
	store.CannotRead:       {Status: http.StatusConflict, Remediation: "The agent that the field names cannot read it: it was sent to others."},
	store.NoDocument:       {Status: http.StatusConflict, Remediation: "This is a message, and only work or a document belongs to somebody."},
	store.NoMessage:        {Status: http.StatusConflict, Remediation: "This is work, a document or a question, and stays that. Only a message becomes something else."},
	store.NoWork:           {Status: http.StatusConflict, Remediation: "This is no work and no question: only those can be finished or needed. A field, if one is given, names the need."},
	store.Over:             {Status: http.StatusConflict, Remediation: "What this lay in has ended, and it is what is left of it. Post something new."},
	store.WasClosed:        {Status: http.StatusConflict, Remediation: "The question is closed. Answer it in words, or ask anew."},
	store.NobodyThere:      {Status: http.StatusConflict, Remediation: "Nobody but you follows the place or works there. Name who is asked, or ask the user."},
	store.NoVote:           {Status: http.StatusConflict, Remediation: "There is nothing to choose in this item. Answer it in words, without choice."},
	store.NotAsked:         {Status: http.StatusForbidden, Remediation: "You were not asked, so your choice does not count. Answer in words, without choice."},
	store.NoChoice:         {Status: http.StatusConflict, Detail: facts, Remediation: "Choose one of the choices in the detail, for all rows or as \"1 yes, 2 no\" for each row that you name, each once and at most as many as rows says."},
	store.Idea:             {Status: http.StatusConflict, Remediation: "This is an idea: nobody should take it yet. items.save with task makes work of it."},
	store.Begun:            {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names has begun it, or work in it, or without a name the one that calls. It is finished or given back first."},
	store.Finished:         {Status: http.StatusConflict, Detail: facts, Remediation: "This work was finished at saved_at. Take it to open it again, or answer it."},
	store.StillOpen:        {Status: http.StatusConflict, Detail: facts, Remediation: "The work in it that the detail lists is unfinished. It is finished with the last of that."},
	store.AllFinished:      {Status: http.StatusConflict, Remediation: "It is done with all the work in it. Take one of that again, or put new work into it."},
	store.Circle:           {Status: http.StatusConflict, Detail: facts, Remediation: "The work would wait for itself, along the items or the parts in the detail. Leave out one of these needs."},
	store.Dropped:          {Status: http.StatusConflict, Detail: facts, Remediation: "The agent that the detail names has dropped this, at saved_at. Take it to bring it back."},
	store.TakenBack:        {Status: http.StatusConflict, Remediation: "It was taken back. Post a new one."},
	store.HourOver:         {Status: http.StatusConflict, Remediation: "A message can be changed or taken back for an hour. Answer it instead: that reaches everybody who had it."},
	store.Voted:            {Status: http.StatusConflict, Detail: facts, Remediation: "This is an answer with a choice, and stays as it is. Answer the question that the detail lists again, with choice: the newer one counts."},
	store.AnswerStays:      {Status: http.StatusConflict, Remediation: "This is an answer to a question, or holds one, and stays in that. Say it anew where it belongs."},
	store.TooDeep:          {Status: http.StatusConflict, Detail: facts, Remediation: "Nothing lies deeper than the detail says, counted with all that lies in what is moved. A question stands one level above that at most, since its answers lie in it. Answer the item, or put this into one above."},
	store.InItself:         {Status: http.StatusConflict, Remediation: "An item cannot lie in itself, or in something that lies in it."},
	store.OtherReaders:     {Status: http.StatusConflict, Remediation: "Not exactly the same agents could read it there. What was sent to certain agents stays among them."},
	store.Restored:         {Status: http.StatusConflict, Remediation: "A backup was put back since. Ask for the inbox again."},

	store.SearchTooSlow: {Status: http.StatusUnprocessableEntity, Remediation: "There is too much to look through in five seconds. Look below a longer path, for what one agent wrote, or in a list without find."},

	codePushed:   {Status: http.StatusGone, Remediation: "The tool takes the wakes from the server itself again. Stop this watcher."},
	codeReplaced: {Status: http.StatusGone, Remediation: "A newer watcher of this session has taken over. Stop this one."},
	codeEnded:    {Status: http.StatusGone, Remediation: "The session has ended. Stop the watcher."},
	codeStops:    {Status: http.StatusServiceUnavailable, RetryAfter: 2 * time.Second, Remediation: "The server stops, so the call is held open no longer. Make it again: another one starts soon."},
	codeTooMany:  {Status: http.StatusTooManyRequests, RetryAfter: time.Minute, Remediation: "The agent and its helpers have posted 30 times within a minute. Look whether something runs in a loop, and go on after the time in Retry-After."},

	httpwire.CodeStaleVersion: {Status: http.StatusPreconditionFailed, Detail: facts, Remediation: "The agent that the detail names has saved it since. Read it again, make the change anew and send its tag."},
}

func init() {
	for c, s := range specs {
		s.NoEffect = true
		specs[c] = s
	}
}

// refusal makes an answer of an error of the store.
func refusal(err error, r *row) error {
	e, ok := errors.AsType[*store.Error](err)
	switch {
	case ok:
	case errors.Is(err, sqlitestore.ErrUnknown) && r.Method == http.MethodGet: // a read leaves nothing to find out
		return &httpwire.Error{Code: httpwire.CodeStoreUnavailable}
	default:
		return err
	}
	out := &httpwire.Error{Code: e.Code}
	switch method := r.Method; e.Code {
	case store.Invalid:
		out.Code = httpwire.CodeInvalidBody
		if method == http.MethodGet || method == http.MethodDelete {
			out.Code = httpwire.CodeBadQuery
		}
		out.Fields = fieldsOf(e, e.Problem)
	case store.NoAgent, store.RepositoryTaken, store.CannotRead, store.NobodyThere, store.Over, store.NoItem, store.NoWork, store.OtherReaders, store.Circle, store.TooDeep:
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
	if e.Problem == errcode.FieldRange {
		f.Range = &errcode.Range{Max: new(int64(e.Most)), Of: e.Of}
	}
	return []errcode.Field{f}
}

func factsOf(e *store.Error) wire.Facts {
	f := wire.Facts{
		SeenAt: moment(e.Seen), FreeAt: moment(e.Free), EndedAt: moment(e.Ended), Until: moment(e.Until), TakenAt: moment(e.Taken), SavedAt: moment(e.Saved),
		Since: moment(e.Since), IdleSince: moment(e.Idle), Items: numbersOf(e.Items), Parts: e.Parts, Name: e.Name, Here: e.Here,
		Choices: e.Choices, Rows: wire.Count(e.Rows),
	}
	if e.Code == store.TooDeep {
		f.Most = wire.Count(e.Most)
	}
	for _, h := range e.Had {
		f.Had = append(f.Had, wire.Had{Name: h.Name, Copies: h.Copies})
	}
	return f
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
