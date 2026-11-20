// Package wire is grelot's wire contract: the JSON the server sends and
// reads, and the route rows it binds. It imports the standard library only,
// so the server, the clients and the generator share it. Instants are
// RFC 3339, an absent one omitted; durations are milliseconds, each named
// with _ms.
package wire

import (
	"cmp"
	"math"
	"strings"
	"time"
)

// Error is every error response.
type Error struct {
	// Error is the server's sentence for a person reading a raw answer;
	// a client words Code instead.
	Error string `json:"error"`
	// Code names the refusal, such as not_found.
	Code string `json:"code"`
	// Reason refines Code, such as label_too_long or the resource a
	// not_found names.
	Reason    string `json:"reason,omitempty"`
	RequestID string `json:"request_id"`
	// Fields are the refused request fields, on the codes that name them
	// (invalid, too_large, person_reserved).
	Fields []FieldError `json:"fields,omitempty"`
	// RetryAfterMS is set, with Retry-After, when a wait fixes the refusal.
	RetryAfterMS int64 `json:"retry_after_ms,omitempty"`
}

// FieldError is one refused request field: Field is its JSON or query
// name, dotted when nested, and Code what is wrong with it.
type FieldError struct {
	Field   string    `json:"field"`
	Code    FieldCode `json:"code"`
	Min     *int64    `json:"min,omitempty"`
	Max     *int64    `json:"max,omitempty"`
	Allowed []string  `json:"allowed,omitempty"`
}

// FieldCode is what is wrong with a refused field.
type FieldCode string

// ValueError is a type's refusal of its own decoded value, which the
// server answers as one FieldError per part.
type ValueError struct {
	Parts []ValuePart
}

// ValuePart is one refused part of a value: At is its path under the
// member, empty for the member itself and "0" for its first element, and
// Reason ends the sentence naming it.
type ValuePart struct {
	At     string
	Reason string
	Code   FieldCode
}

func (e *ValueError) Error() string {
	parts := make([]string, len(e.Parts))
	for i, p := range e.Parts {
		parts[i] = cmp.Or(p.At, "the value") + " " + p.Reason
	}
	return strings.Join(parts, "; ")
}

// The field codes.
const (
	FieldRequired FieldCode = "required"
	// FieldOneOf carries Allowed.
	FieldOneOf FieldCode = "one_of"
	// FieldOutOfRange carries Min, and Max unless it is past an int64's.
	FieldOutOfRange FieldCode = "out_of_range"
	// FieldTooLong carries Max.
	FieldTooLong FieldCode = "too_long"
	// FieldNotText is not UTF-8, or more than one line where one is
	// required.
	FieldNotText         FieldCode = "not_text"
	FieldNotWholeMinutes FieldCode = "not_whole_minutes"
	FieldPersonReserved  FieldCode = "person_reserved"
	// FieldAgentOnly is a member only an agent identity may send, sent by
	// a session or an owner key.
	FieldAgentOnly FieldCode = "agent_only"
	// FieldWrongType is a value not of the type or format the document
	// declares, or null for a required member.
	FieldWrongType FieldCode = "wrong_type"
)

// List is one page of a list read, which every list answer embeds: Items
// in the row's order, NextCursor absent on the last page, and Total the
// items matching the query over every page.
type List[T any] struct {
	NextCursor string `json:"next_cursor,omitempty"`
	Items      []T    `json:"items"`
	Total      int    `json:"total"`
}

// The limit a list read takes: 1 to PageLimitMax, PageLimitDefault when
// absent.
const (
	PageLimitDefault = 50
	PageLimitMax     = 200
)

// PageLimit is a list read's limit.
type PageLimit int

// Range is the limits the server takes, which the document states.
func (PageLimit) Range() (lo, hi int64) { return 1, PageLimitMax }

// Page is a list read's paging, which every Paged row's query embeds:
// Cursor is the next_cursor of the page before, absent for the first.
type Page struct {
	Cursor string    `json:"cursor,omitempty"`
	Limit  PageLimit `json:"limit,omitempty"`
}

// The query parameters a list read pages with.
const (
	QueryCursor = "cursor"
	QueryLimit  = "limit"
)

// Show filters the conversation list.
type Show string

// The conversation filters.
const (
	ShowAll     Show = "all"
	ShowThreads Show = "threads"
	ShowDirect  Show = "direct"
)

// Flag is a 0-or-1 query parameter; absent reads as FlagOff.
type Flag string

// The flag values.
const (
	FlagOff Flag = "0"
	FlagOn  Flag = "1"
)

// Turn is GET /v1/me's turn parameter; absent opens no turn.
type Turn string

// TurnStart opens the turn.
const TurnStart Turn = "start"

// ThreadKind is a conversation's kind.
type ThreadKind string

// The conversation kinds.
const (
	ThreadAnnounce ThreadKind = "announce"
	ThreadPath     ThreadKind = "path"
	ThreadDirect   ThreadKind = "direct"
)

// SenderKind tells an agent's post from the user's.
type SenderKind string

// The sender kinds.
const (
	SenderAgent SenderKind = "agent"
	SenderUser  SenderKind = "user"
)

// ConversationThread names one conversation.
type ConversationThread struct {
	Kind ThreadKind `json:"kind"`
	Path string     `json:"path,omitempty"`
	// Agents are a direct thread's two names.
	Agents []string `json:"agents,omitempty"`
	ID     uint64   `json:"id"`
}

// LastPost is a conversation's newest post. Preview is the body's first
// line, at most 200 characters; Truncated marks a line cut there.
type LastPost struct {
	At        time.Time `json:"at"`
	From      string    `json:"from"`
	Subject   string    `json:"subject"`
	Preview   string    `json:"preview"`
	ID        uint64    `json:"id"`
	Truncated bool      `json:"truncated,omitempty"`
}

// ConversationSummary is one conversation of the list.
type ConversationSummary struct {
	Last LastPost `json:"last"`
	ConversationThread
	Participants int `json:"participants"`
	// Unread counts the user's unread posts in it.
	Unread int `json:"unread"`
}

// ConversationsQuery is GET /v1/conversations' query.
type ConversationsQuery struct {
	Kind Show `json:"kind,omitempty"`
	Page
}

// Conversations is GET /v1/conversations: newest activity first.
type Conversations struct {
	List[ConversationSummary]
	// Counts covers every page and every kind, whatever the query.
	Counts ConversationCounts `json:"counts"`
}

// ConversationCounts counts the conversations each filter lists; all
// lists their sum.
type ConversationCounts struct {
	Threads int `json:"threads"`
	Direct  int `json:"direct"`
}

// ReadCount is how many of a post's recipients have read it.
type ReadCount struct {
	Read  int `json:"read"`
	Total int `json:"total"`
}

// Post is one message of a conversation.
type Post struct {
	At       time.Time  `json:"at"`
	From     string     `json:"from"`
	FromKind SenderKind `json:"from_kind"`
	Subject  string     `json:"subject"`
	Body     string     `json:"body"`
	// Origin is the subpath a post shown in its parent path's
	// conversation was posted to.
	Origin string    `json:"origin,omitempty"`
	Read   ReadCount `json:"read"`
	ID     uint64    `json:"id"`
	Thread uint64    `json:"thread"`
	// Unread marks a post delivered to the user that the user has not read.
	Unread bool `json:"unread,omitempty"`
}

// PostsQuery pages GET /v1/conversations/{id}/posts.
type PostsQuery struct {
	Page
}

// Posts is GET /v1/conversations/{id}/posts: pages go back in time, each
// oldest first.
type Posts struct {
	List[Post]
}

// ReservationState is a reservation's state.
type ReservationState string

// The reservation states.
const (
	ReservationHeld   ReservationState = "held"
	ReservationQueued ReservationState = "queued"
)

// AgentState is an agent's state.
type AgentState string

// The agent states.
const (
	AgentLive    AgentState = "live"
	AgentDormant AgentState = "dormant"
)

// Conversation is GET /v1/conversations/{id}: the thread, without its
// posts. Followers are the agents a path thread's posts reach; Remaining
// are a direct thread's sides whose identity, the one that opened it,
// still exists, live or dormant.
type Conversation struct {
	Followers []string `json:"followers"`
	Remaining []string `json:"remaining"`
	ConversationThread
}

// ConversationParams names a conversation by its thread.
type ConversationParams struct {
	ID ThreadID `json:"id"`
}

// MessageParams names a message.
type MessageParams struct {
	ID MessageID `json:"id"`
}

// MessageID names a message; ids start at 1.
type MessageID uint64

// Range is the limits the server takes, which the document states.
func (MessageID) Range() (lo, hi int64) { return 1, math.MaxInt64 }

// MarkReadRequest bounds a mark-read to the posts the reader was shown.
type MarkReadRequest struct {
	// UpTo is the newest post id shown; a later post stays unread.
	UpTo MessageID `json:"up_to"`
}

// MarkedRead is how many posts a mark-read stamped.
type MarkedRead struct {
	Read int `json:"read"`
}

// PostTarget is where a post goes: exactly one of its fields.
type PostTarget struct {
	Path     WorkPath `json:"path,omitempty"`
	Agent    string   `json:"agent,omitempty"`
	Announce bool     `json:"announce,omitempty"`
}

// AgentParams names an agent.
type AgentParams struct {
	Name string `json:"name"`
}

// EventChanged names the event stream's one event, whose data is Changed.
const EventChanged = "changed"

// Changed is the event stream's one event: what a commit wrote.
type Changed struct {
	// Conversations gained a post, had a post read, or had a post or
	// themselves expire; one that expired answers not_found.
	Conversations []uint64 `json:"conversations"`
	// Agents is set when an agent or a reservation changed.
	Agents bool `json:"agents"`
}

// Methods are the sign-in methods the owner has left on.
type Methods struct {
	Password bool `json:"password"`
	Passkeys bool `json:"passkeys"`
	// OIDC is single sign-on, which also needs the server's OIDC_* settings.
	OIDC bool `json:"oidc"`
}

// Settings are what the Settings screen changes, and the bounds it holds
// the history retention to.
type Settings struct {
	// Revision counts the stored saves, 0 before the first; a save sends
	// it back.
	Revision uint64 `json:"revision"`
	// RetentionMS is how long a thread, post or event lives after it is
	// written.
	RetentionMS    int64   `json:"retention_ms"`
	RetentionMinMS int64   `json:"retention_min_ms"`
	RetentionMaxMS int64   `json:"retention_max_ms"`
	Methods        Methods `json:"methods"`
	// OIDCConfigured is false when the server has no single sign-on
	// provider, so its switch does nothing.
	OIDCConfigured bool `json:"oidc_configured"`
}

// The history retention the settings take: 1 hour to 90 days.
const (
	RetentionMinMS = 3_600_000
	RetentionMaxMS = 90 * 24 * RetentionMinMS
)

// RetentionMS is a history retention in milliseconds.
type RetentionMS int64

// Range is the limits the server takes, which the document states.
func (RetentionMS) Range() (lo, hi int64) { return RetentionMinMS, RetentionMaxMS }

// SettingsRequest replaces the settings. A change of methods is a
// session's alone, after a sign-in or step-up of the last 10 minutes; a
// key that sends one gets person_reserved.
type SettingsRequest struct {
	Methods Methods `json:"methods"`
	// Revision is the Settings revision the change was made over; any
	// other is stale_revision.
	Revision    uint64      `json:"revision"`
	RetentionMS RetentionMS `json:"retention_ms"`
}

// SignIn is what the sign-in page shows beside access's state.
type SignIn struct {
	// OIDCLabel names the single sign-on provider; empty when the server
	// has none.
	OIDCLabel string `json:"oidc_label"`
}
