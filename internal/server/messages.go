package server

import (
	"context"
	"encoding/binary"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/secretwarn"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// PostTarget is where a post goes: kind path names Path, direct names
// Name, and announce names none.
type PostTarget struct {
	Path *wire.WorkPath  `json:"path,omitempty"`
	Name *wire.Name      `json:"name,omitempty"`
	Kind rule.ThreadKind `json:"kind"`
}

// PostAbout is what a post is about: kind none for a root, or the root a
// comment is on, by its id.
type PostAbout struct {
	ID   *wire.RootID   `json:"id,omitempty"`
	Kind rule.AboutKind `json:"kind"`
}

// PostBody is a post. About is required; Target is required on a root and
// refused on a comment, whose thread is its root's. Poll makes a root a
// poll, its subject the question; Choice is a ballot's option. Names are
// the names a names wake wakes; NotifyRead asks them to confirm their read
// within ByMS.
type PostBody struct {
	ByMS       *wire.ByMS      `json:"by_ms,omitempty"`
	About      *PostAbout      `json:"about,omitempty"`
	Poll       *PollBody       `json:"poll,omitempty"`
	Target     *PostTarget     `json:"target,omitempty"`
	Choice     *wire.OptionKey `json:"choice,omitempty"`
	Subject    wire.Subject    `json:"subject"`
	Body       wire.PostText   `json:"body"`
	Wake       rule.Wake       `json:"wake"`
	Names      wire.Names      `json:"names,omitempty"`
	NotifyRead wire.Names      `json:"notify_read,omitempty"`
}

// PollBody is a new poll: its option keys, its time to the close in whole
// minutes, the live ballot count that wakes its author and the task it is
// about.
type PollBody struct {
	ClosesInMS  *wire.ClosesInMS  `json:"closes_in_ms,omitempty"`
	BallotCount *wire.BallotCount `json:"ballot_count,omitempty"`
	Task        *wire.RootID      `json:"task,omitempty"`
	Options     wire.PollOptions  `json:"options"`
}

// PostAnswer is a post's reference, what it is about and the thread it
// went to, the names that matched nobody and the old names that resolved
// to a renamed identity. A comment's answer carries its root's Comments
// and Following; FollowHint is set only on a root, an agent's first post
// in a path thread none of its subscriptions match. SecretWarning is set
// when the post matched a secret pattern, which never refuses it. A
// poll's answer carries its ClosesAt.
type PostAnswer struct {
	ClosesAt      *time.Time          `json:"closes_at,omitempty"`
	FollowHint    *SubscriptionTarget `json:"follow_hint,omitempty"`
	SecretWarning *SecretWarning      `json:"secret_warning,omitempty"`
	Comments      *wire.Count         `json:"comments,omitempty"`
	Following     *bool               `json:"following,omitempty"`
	Unmatched     []wire.Name         `json:"unmatched"`
	Renamed       []RenamedName       `json:"renamed"`
	About         AboutRow            `json:"about"`
	Ref           ids.MessageRef      `json:"ref"`
	Thread        wire.ThreadID       `json:"thread"`
}

// AboutRow is what a message is about: kind none on a root; on a comment
// the root's kind and id, the root post's subject or the task's title, and
// Removed in place of the subject when the root is a tombstone.
type AboutRow struct {
	ID      *wire.RootID   `json:"id,omitempty"`
	Subject *string        `json:"subject,omitempty"`
	Removed *bool          `json:"removed,omitempty"`
	Kind    rule.AboutKind `json:"kind"`
}

// OpenedRow is one task an opening post opens, as the read finds it.
type OpenedRow struct {
	Title     string      `json:"title"`
	ID        wire.TaskID `json:"id"`
	Comments  wire.Count  `json:"comments"`
	Ready     bool        `json:"ready"`
	Following bool        `json:"following"`
}

// OptionCountRow is one poll option's count of live ballots.
type OptionCountRow struct {
	Option wire.OptionKey `json:"option"`
	Count  wire.Count     `json:"count"`
}

// PollState is whether a poll still takes ballots at the read.
type PollState string

// The poll states.
const (
	PollOpen   PollState = "open"
	PollClosed PollState = "closed"
)

// Values lists every PollState, in the order the document does.
func (PollState) Values() []string { return []string{string(PollOpen), string(PollClosed)} }

// PollRow is a poll as one reader reads it: every option's live count in
// declared order, its close and state, its ballot count, the task it is
// about, its result once closed and the reader's own live ballot.
type PollRow struct {
	ClosesAt    time.Time         `json:"closes_at"`
	BallotCount *wire.BallotCount `json:"ballot_count,omitempty"`
	Task        *TaskLink         `json:"task,omitempty"`
	Result      *PollResultRow    `json:"result,omitempty"`
	Mine        *MyBallotRow      `json:"mine,omitempty"`
	State       PollState         `json:"state"`
	Options     []OptionCountRow  `json:"options"`
}

// TaskLink is the task a poll is about; Kind is always task.
type TaskLink struct {
	Kind rule.AboutKind `json:"kind"`
	ID   wire.TaskID    `json:"id"`
}

// PollResultRow is a closed poll's outcome and the options it names, in
// declared order.
type PollResultRow struct {
	Outcome rule.PollOutcome `json:"outcome"`
	Options []wire.OptionKey `json:"options"`
}

// MyBallotRow is the reader's live ballot; ReplaceBy is set while a
// replace can still succeed.
type MyBallotRow struct {
	ReplaceBy *time.Time     `json:"replace_by,omitempty"`
	Choice    wire.OptionKey `json:"choice"`
	Ref       ids.MessageRef `json:"ref"`
}

// PollLinkRow is one live poll linked to a task.
type PollLinkRow struct {
	ClosesAt time.Time      `json:"closes_at"`
	Question string         `json:"question"`
	State    PollState      `json:"state"`
	Ref      ids.MessageRef `json:"ref"`
}

// RenamedName is an old name a post spelled, and the identity it named,
// under its current name.
type RenamedName struct {
	Name wire.Name   `json:"name"`
	Now  IdentityRef `json:"now"`
}

// SecretWarning names, to the post's author only, the secret pattern a
// post matched, the post, and on an agent's post the instant its retract
// window closes; the owner's post has no retract, only the owner's delete.
type SecretWarning struct {
	RetractBy *time.Time     `json:"retract_by,omitempty"`
	Rule      string         `json:"rule"`
	Ref       ids.MessageRef `json:"ref"`
}

// SecretFlag is the warning every read of a warned post carries: Generic
// is always true, and no rule is named.
type SecretFlag struct {
	Generic bool `json:"generic"`
}

// Thread is a message's thread as the wire names it.
type Thread struct {
	Path   *wire.WorkPath  `json:"path,omitempty"`
	Direct *IdentityRef    `json:"direct,omitempty"`
	Kind   rule.ThreadKind `json:"kind"`
	ID     wire.ThreadID   `json:"id"`
}

// MessageRow is a stored message, its identities under their current
// names. A removed message is its tombstone: Removed is set, Subject and
// Body are absent. A server post carries Status, Actor and its kind's
// fact fields, Task, Opens, To, Reason, Count, Counts and Result, and no
// Sender, Subject or Body. A root carries Comments and Following, a poll Poll and
// a ballot Choice. ReplacedAt, the latest replace's time, is set when the
// reader is the sender or the posting delegate's parent, or holds a
// delivery a replace made unread again or a stale ack left unread.
type MessageRow struct {
	At            time.Time          `json:"at"`
	ReplacedAt    *time.Time         `json:"replaced_at,omitempty"`
	Status        *rule.Status       `json:"status,omitempty"`
	Poll          *PollRow           `json:"poll,omitempty"`
	Result        *PollResultRow     `json:"result,omitempty"`
	Removed       *RemovalRow        `json:"removed,omitempty"`
	SecretWarning *SecretFlag        `json:"secret_warning,omitempty"`
	Subject       *string            `json:"subject,omitempty"`
	Body          *string            `json:"body,omitempty"`
	Choice        *wire.OptionKey    `json:"choice,omitempty"`
	Comments      *wire.Count        `json:"comments,omitempty"`
	Following     *bool              `json:"following,omitempty"`
	Sender        *IdentityRef       `json:"sender,omitempty"`
	Actor         *IdentityRef       `json:"actor,omitempty"`
	Task          *wire.TaskID       `json:"task,omitempty"`
	To            *IdentityRef       `json:"to,omitempty"`
	Reason        *store.FreedReason `json:"reason,omitempty"`
	Count         *wire.Count        `json:"count,omitempty"`
	Opens         []OpenedRow        `json:"opens,omitempty"`
	Counts        []OptionCountRow   `json:"counts,omitempty"`
	Wake          rule.Wake          `json:"wake"`
	About         AboutRow           `json:"about"`
	Thread        Thread             `json:"thread"`
	Ref           ids.MessageRef     `json:"ref"`
}

// RemovalRow is how a message was removed, by whom and when.
type RemovalRow struct {
	At   time.Time         `json:"at"`
	Kind store.RemovalKind `json:"kind"`
	By   IdentityRef       `json:"by"`
}

// NoticeRow tells the caller that a message or a whole thread it had read
// was removed. Ref is absent for a thread's notice; ID orders the
// caller's notices.
type NoticeRow struct {
	Ref    *ids.MessageRef   `json:"ref,omitempty"`
	At     time.Time         `json:"at"`
	Kind   store.RemovalKind `json:"kind"`
	By     IdentityRef       `json:"by"`
	ID     wire.NoticeID     `json:"id"`
	Thread wire.ThreadID     `json:"thread"`
}

// HistoryQuery is a history page of roots, of one thread or of every
// thread, or with About the comments on one root; Choice keeps a poll's
// ballots of that option.
type HistoryQuery struct {
	Thread *wire.ThreadID  `json:"thread,omitempty"`
	About  *wire.AboutRef  `json:"about,omitempty"`
	Choice *wire.OptionKey `json:"choice,omitempty"`
	httpwire.Page
}

// HistoryPage is a history page; on an about read Root is the root its
// comments are on, absent once that root is gone.
type HistoryPage struct {
	Root *HistoryRoot `json:"root,omitempty"`
	httpwire.List[MessageRow]
}

// HistoryRoot is an about read's root by Kind: a post's or poll's
// Message, or a task's Task as tasks.get answers it, with its opening
// post, Opened, while that post lives.
type HistoryRoot struct {
	Message *MessageRow    `json:"message,omitempty"`
	Task    *TaskAnswer    `json:"task,omitempty"`
	Opened  *MessageRow    `json:"opened,omitempty"`
	Kind    rule.AboutKind `json:"kind"`
}

// ConversationRow is a thread as the caller sees it.
type ConversationRow struct {
	Thread Thread     `json:"thread"`
	Last   MessageRow `json:"last"`
	Unread wire.Count `json:"unread"`
}

// InboxPage is a page of the caller's unread messages in delivery order,
// its removal notices not yet acked, and the token its ack carries back;
// a page listing no message and no notice has no token.
type InboxPage struct {
	Token   wire.PageToken `json:"token,omitempty"`
	Notices []NoticeRow    `json:"notices"`
	httpwire.List[MessageRow]
}

// InboxQuery is an inbox page.
type InboxQuery struct {
	httpwire.Page
}

// AckBody acks the inbox page whose token it carries.
type AckBody struct {
	Token wire.PageToken `json:"token"`
}

// MessageParams names a message.
type MessageParams struct {
	ID wire.MessageID `json:"id"`
}

// ReceiptRow is one recipient's delivery of a message.
type ReceiptRow struct {
	Read  *time.Time  `json:"read,omitempty"`
	Who   IdentityRef `json:"who"`
	Woken bool        `json:"woken"`
}

// ReceiptsAnswer is a message's deliveries.
type ReceiptsAnswer struct {
	Receipts []ReceiptRow `json:"receipts"`
}

// SubscriptionTarget is what a follow points at: kind path names Path;
// thread, task and post name ID, the thread's id, the task's number or
// the root post's or poll's id.
type SubscriptionTarget struct {
	Path *wire.WorkPath  `json:"path,omitempty"`
	ID   *wire.RootID    `json:"id,omitempty"`
	Kind rule.TargetKind `json:"kind"`
}

// SubscriptionBody is one of the caller's voluntary follows. Level is
// required on a path or thread follow and refused on a task or post
// follow, which wakes on every comment.
type SubscriptionBody struct {
	Level  *rule.Level        `json:"level,omitempty"`
	Target SubscriptionTarget `json:"target"`
}

// maxPostRequest is a post request's byte bound: a body of
// wire.MaxPostBytes JSON-escaped is at most six times as long (\u00XX per
// byte, RFC 8259 section 7), beside the subject and the name lists.
const maxPostRequest = 7 * wire.MaxPostBytes

func messageRows() []httpwire.Endpoint {
	storeOwners := []*httpwire.Owner{store.RowOwner}
	rootOwners := []*httpwire.Owner{store.RowOwner, store.RootOwner}
	postOwners := []*httpwire.Owner{store.RowOwner, store.RootOwner, store.PollOwner}
	receipts := func(name, path, summary, desc string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: desc,
			Params: reflect.TypeFor[MessageParams](), Response: reflect.TypeFor[ReceiptsAnswer](),
			Access: accessAgentOrOwner, Owners: storeOwners,
		}
	}
	return []httpwire.Endpoint{
		{
			Name: "posts.create", Method: http.MethodPost, Path: "/posts", Summary: "Post a message",
			Description: "Posts a root, with about none, to a path, a name or announce, a poll to a path or announce among them, or a comment on a task, a post or a poll, which goes to its root's thread; the answer names the names that matched nobody.",
			Request:     reflect.TypeFor[PostBody](), Response: reflect.TypeFor[PostAnswer](),
			Status: http.StatusCreated, Access: accessAgentOrOwner, Owners: postOwners, MaxBody: maxPostRequest,
			Codes: []errcode.Code{CodeAnnounceAddressed, codeInvalidBody, CodeNotWholeMinutes},
		},
		{
			Name: "history.list", Method: http.MethodGet, Path: "/history", Summary: "Read history",
			Description: "Lists the root posts of one thread, or of every thread, each with its comment count, newest first; with about, lists that root's comments newest first and answers the root beside them.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[HistoryPage](),
			List: true, Access: accessAgentOrOwner, Owners: listOwners, Codes: []errcode.Code{codeBadQuery},
		},
		{
			Name: "conversations.list", Method: http.MethodGet, Path: "/conversations", Summary: "List conversations",
			Description: "Lists the caller's threads with their newest root post and the caller's unread count, comments included, newest first.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[ConversationRow]](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: listOwners,
		},
		{
			Name: "inbox.list", Method: http.MethodGet, Path: "/inbox", Summary: "Read the inbox",
			Description: "Lists a page of the caller's unread messages in delivery order, quiet ones included, with its removal notices and the token its ack carries; the read marks nothing.",
			Query:       reflect.TypeFor[InboxQuery](), Response: reflect.TypeFor[InboxPage](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: listOwners,
		},
		{
			Name: "inbox.ack", Method: http.MethodPost, Path: "/inbox/ack", Summary: "Mark a page read",
			Description: "Marks read the messages the token's page listed, deletes the notices it listed and records the last read, so the caller's next wait can wake again; a repeat marks nothing more and records its time as the last read.",
			Request:     reflect.TypeFor[AckBody](),
			Access:      accessAgentOrOwner, Owners: storeOwners, Codes: []errcode.Code{CodeInboxToken},
		},
		receipts("posts.receipts", "/posts/{id}/receipts", "Read a message's receipts", "Lists a message's deliveries and who has read it."),
		receipts("announcements.receipts", "/announcements/{id}/receipts", "Read an announcement's receipts", "Lists an announcement's deliveries and who has read it."),
		{
			Name: "subscriptions.follow", Method: http.MethodPost, Path: "/subscriptions/follow", Summary: "Follow",
			Description: "Sets the caller's follow of a path or a thread at a wake level, or of a task or a root post or poll, which wakes on every comment on it.",
			Request:     reflect.TypeFor[SubscriptionBody](),
			Access:      accessAgentOrOwner, Owners: rootOwners, Codes: []errcode.Code{codeInvalidBody},
		},
		{
			Name: "subscriptions.delete", Method: http.MethodDelete, Path: "/subscriptions", Summary: "Unfollow",
			Description: "Ends the caller's follow of a path, a thread, a task or a root post or poll; a missing one changes nothing.",
			Query:       reflect.TypeFor[SubscriptionTarget](),
			Access:      accessAgentOrOwner, Owners: rootOwners, Codes: []errcode.Code{codeBadQuery},
		},
	}
}

func (s *Server) messageBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("posts.create", s.post),
		bind("history.list", s.history),
		bind("conversations.list", s.conversations),
		bind("inbox.list", s.inbox),
		bind("inbox.ack", s.ack),
		bind("posts.receipts", s.receipts(ids.MessagePost)),
		bind("announcements.receipts", s.receipts(ids.MessageAnnouncement)),
		bind("subscriptions.follow", s.subscribe),
		bind("subscriptions.delete", s.unsubscribe),
	}
}

func (s *Server) post(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, PostBody, httpwire.None]) (PostAnswer, error) {
	b := &c.Body
	w, err := postWrite(b)
	if err != nil {
		return PostAnswer{}, err
	}
	w.Sender = callerOf(ctx).ID
	secret, warned := secretwarn.Match(w.Subject, w.Body)
	w.SecretWarned = warned
	p, err := s.stores.Messages.Post(ctx, w)
	if err != nil {
		field := "about.id"
		if w.Poll != nil {
			field = "poll.task"
		}
		return PostAnswer{}, rootRefusal(err, field)
	}
	a := PostAnswer{Ref: p.Message.Ref(), About: aboutRow(&p.Message.About), Thread: wire.ThreadID(p.Message.Thread), Unmatched: union(nil, textsAs[wire.Name](p.Unmatched)), Renamed: renamedOf(p.Names, p.Renamed)}
	if w.About.Kind != rule.AboutNone {
		a.Comments, a.Following = new(wire.Count(p.Comments)), new(p.Following)
	} else if h := p.FollowHint; h != nil {
		a.FollowHint = &SubscriptionTarget{Kind: rule.TargetPath, Path: new(wire.WorkPath(h.Path))}
	}
	if pl := p.Message.Poll; pl != nil {
		a.ClosesAt = new(pl.ClosesAt)
	}
	if warned {
		a.SecretWarning = &SecretWarning{Rule: secret, Ref: a.Ref, RetractBy: instant(p.RetractBy)}
		slog.WarnContext(ctx, "post matched a secret pattern", "ref", a.Ref.String())
	}
	return a, nil
}

// postWrite answers b as the store writes it, its names as spelled,
// refusing an about, target, wake or choice whose fields do not go
// together and a post to announce that names anyone but rule.Everyone,
// before any name resolves.
func postWrite(b *PostBody) (*store.PostWrite, error) {
	w := &store.PostWrite{Subject: string(b.Subject), Body: string(b.Body), Wake: b.Wake, Names: textsAs[ids.Name](b.Names), NotifyRead: textsAs[ids.Name](b.NotifyRead)}
	if b.Poll != nil && b.About != nil && b.About.Kind != rule.AboutNone {
		return nil, refuse(codeInvalidBody, "a poll is a root: send about none", errcode.FieldErrors{{Path: "about.kind", Code: errcode.FieldEnum}})
	}
	if err := checkAbout(b); err != nil {
		return nil, err
	}
	w.About.Kind = b.About.Kind
	if b.Choice != nil {
		w.Choice = string(*b.Choice)
	}
	if b.About.Kind != rule.AboutNone {
		w.About.ID = int64(*b.About.ID)
		if err := checkWake(b); err != nil {
			return nil, err
		}
		return withReceipt(w, b)
	}
	if err := setRootTarget(w, b); err != nil {
		return nil, err
	}
	if err := checkWake(b); err != nil {
		return nil, err
	}
	return withReceipt(w, b)
}

// setRootTarget sets a root's target and poll on w, refusing a target kind
// without its one field, and a poll to a direct thread.
func setRootTarget(w *store.PostWrite, b *PostBody) error {
	t := b.Target
	given := map[string]bool{fieldPath: t.Path != nil, fieldName: t.Name != nil}
	want := map[rule.ThreadKind]string{rule.ThreadPath: fieldPath, rule.ThreadDirect: fieldName, rule.ThreadAnnounce: ""}
	field, ok := want[t.Kind]
	if !ok {
		return refuse(codeInvalidBody, "a post goes to a path, a name or announce", errcode.FieldErrors{{Path: "target.kind", Code: errcode.FieldEnum}})
	}
	for f, set := range given {
		if set != (f == field) {
			return refuse(codeInvalidBody, "a "+string(t.Kind)+" target names "+fieldOrNone(field), errcode.FieldErrors{{Path: "target." + f, Code: errcode.FieldRequired}})
		}
	}
	if b.Poll != nil {
		if t.Kind == rule.ThreadDirect {
			return refuse(codeInvalidBody, "polls go to a path or to announce: name the voters with @names in the poll", errcode.FieldErrors{{Path: "target", Code: errcode.FieldEnum}})
		}
		var err error
		if w.Poll, err = pollWrite(b.Poll); err != nil {
			return err
		}
	}
	w.Target.Kind = t.Kind
	switch t.Kind {
	case rule.ThreadPath:
		w.Target.Path = ids.WorkPath(*t.Path)
	case rule.ThreadDirect:
		w.To = ids.Name(*t.Name)
	case rule.ThreadAnnounce, rule.ThreadCards:
		// No path and no recipient.
	}
	return nil
}

// pollWrite answers p as the store writes it, refusing a key outside
// rule.ValidOption's grammar, a repeated key and a close missing or not in
// whole minutes, in that order.
func pollWrite(p *PollBody) (*store.PollWrite, error) {
	field := func(path string, c errcode.Code, msg string) error {
		return refuse(codeInvalidBody, msg, errcode.FieldErrors{{Path: path, Code: c}})
	}
	w := &store.PollWrite{Options: make([]string, len(p.Options))}
	for i, o := range p.Options {
		at := "poll.options[" + strconv.Itoa(i) + "]"
		switch {
		case !rule.ValidOption(string(o)):
			return nil, field(at, errcode.FieldPattern, "an option key is A-Z, a-z, 0-9, '.', '_' and '-', starting with a letter or a digit")
		case slices.Contains(w.Options[:i], string(o)):
			return nil, field(at, errcode.FieldDuplicate, "each option key is distinct")
		}
		w.Options[i] = string(o)
	}
	switch {
	case p.ClosesInMS == nil:
		return nil, field("poll.closes_in_ms", errcode.FieldRequired, "a poll names its close, closes_in_ms")
	case *p.ClosesInMS%60_000 != 0:
		return nil, refuse(CodeNotWholeMinutes, "a poll's close is a whole number of minutes", errcode.FieldErrors{{Path: "poll.closes_in_ms", Code: CodeNotWholeMinutes}})
	}
	w.ClosesIn = time.Duration(*p.ClosesInMS) * time.Millisecond
	if p.BallotCount != nil {
		w.BallotCount = int(*p.BallotCount)
	}
	if p.Task != nil {
		w.Task = ids.Task(*p.Task)
	}
	return w, nil
}

// withReceipt sets w's read receipt deadline, refusing notify_read and
// by_ms sent apart.
func withReceipt(w *store.PostWrite, b *PostBody) (*store.PostWrite, error) {
	if (b.ByMS == nil) != (len(b.NotifyRead) == 0) {
		return nil, refuse(codeInvalidBody, "notify_read and by_ms go together", errcode.FieldErrors{{Path: "by_ms", Code: errcode.FieldRequired}})
	}
	if b.ByMS != nil {
		w.By = time.Duration(*b.ByMS) * time.Millisecond
	}
	return w, nil
}

// checkAbout refuses a missing about, an id its kind does not take and a
// target on a comment or none on a root, in that order, then
// checkCommentWake's refusals.
func checkAbout(b *PostBody) error {
	field := func(path string, c errcode.Code, msg string) error {
		return refuse(codeInvalidBody, msg, errcode.FieldErrors{{Path: path, Code: c}})
	}
	a := b.About
	switch {
	case a == nil:
		return field("about", errcode.FieldRequired, "every post says what it is about: none for a new topic, or the task, post or poll it comments on")
	case a.Kind != rule.AboutNone && a.ID == nil:
		return field("about.id", errcode.FieldRequired, "a comment names its root's id")
	case a.Kind == rule.AboutNone && a.ID != nil:
		return field("about.id", errcode.FieldUnknown, "a root names no id")
	case a.Kind == rule.AboutNone && b.Target == nil:
		return field("target", errcode.FieldRequired, "a root names its target")
	case a.Kind != rule.AboutNone && b.Target != nil:
		return field("target", errcode.FieldUnknown, "a comment goes to its root's thread: leave the target out")
	}
	return checkCommentWake(b, field)
}

// checkCommentWake refuses a wake a comment or a ballot does not take and
// a choice off a ballot, in that order.
func checkCommentWake(b *PostBody, field func(string, errcode.Code, string) error) error {
	a := b.About
	switch {
	case a.Kind == rule.AboutPoll && b.Wake != rule.WakeNone:
		return field("wake", errcode.FieldEnum, "a ballot wakes no one: send wake none")
	case a.Kind != rule.AboutNone && b.Wake == rule.WakeAll:
		return field("wake", errcode.FieldEnum, "a comment reaches its root's author, its followers and the agents it names: post with about none to reach the whole path")
	case a.Kind == rule.AboutPoll && b.Choice == nil:
		return field("choice", errcode.FieldRequired, "a ballot names one of the poll's options")
	case a.Kind != rule.AboutPoll && b.Choice != nil:
		return field("choice", errcode.FieldUnknown, "only a ballot carries a choice")
	}
	return nil
}

// rootRefusal answers a store's root refusal as its code, with the detail
// that code declares and a field error on field (none when field is
// empty), or on choice for an unknown choice; any other error passes
// through.
func rootRefusal(err error, field string) error {
	var code errcode.Code
	for _, c := range slices.Concat(store.RootOwner.Codes, store.PollOwner.Codes) {
		if errors.Is(err, c.Err) {
			code = c.Code
		}
	}
	if code == "" {
		return err
	}
	if code == store.CodePollChoiceUnknown {
		field = "choice"
	}
	msg := strings.TrimPrefix(err.Error(), "store: ")
	var fields errcode.FieldErrors
	if field != "" {
		fields = errcode.FieldErrors{{Path: field, Code: code}}
	}
	e := refuse(code, msg, fields)
	rr, ok := errors.AsType[*store.RootError](err)
	switch {
	case !ok:
	case code == store.CodeRootKindMismatch && rr.Root != nil:
		e.Detail = store.RootDetail{Root: *rr.Root}
	case code == store.CodePollClosed:
		e.Detail = store.ClosedDetail{ClosesAt: rr.ClosesAt}
	case code == store.CodePollChoiceUnknown:
		e.Detail = store.OptionsDetail{Options: rr.Options}
	case code == store.CodePollVoted && rr.Ballot != nil:
		e.Detail = store.BallotDetail{Ballot: *rr.Ballot}
	}
	return e
}

// checkWake refuses b's wake when its names do not go with it, and a root
// to announce that names anyone but rule.Everyone.
func checkWake(b *PostBody) error {
	if b.Wake == rule.WakeNames && len(b.Names) == 0 {
		return refuse(codeInvalidBody, "a names wake names one name or more", errcode.FieldErrors{{Path: "names", Code: errcode.FieldRequired}})
	}
	if b.Wake != rule.WakeNames && len(b.Names) > 0 {
		return refuse(codeInvalidBody, "names go with a names wake only", errcode.FieldErrors{{Path: "names", Code: errcode.FieldEnum}})
	}
	if b.Target != nil && b.Target.Kind == rule.ThreadAnnounce && (b.Wake == rule.WakeNames || slices.ContainsFunc(rule.OpeningNames(string(b.Body)), notEveryone)) {
		return &httpwire.Error{Code: CodeAnnounceAddressed, Message: "this post to announce names someone other than @all, in its wake or its opening names: nothing was posted"}
	}
	return nil
}

func notEveryone(name string) bool { return name != rule.Everyone }

// renamedOf renders each old name the post resolved once, in order, its
// identity under the current name.
func renamedOf(names map[ids.Identity]store.Named, rs []store.Renamed) []RenamedName {
	out := []RenamedName{}
	for i := range rs {
		n := RenamedName{Name: wire.Name(rs[i].Name), Now: refOf(names, rs[i].Now)}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func fieldOrNone(f string) string {
	if f == "" {
		return "no path or name"
	}
	return "its " + f + " and nothing else"
}

// union answers a then the names of b a does not hold.
func union(a, b []wire.Name) []wire.Name {
	out := append(make([]wire.Name, 0, len(a)+len(b)), a...)
	for _, n := range b {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func (s *Server) history(ctx context.Context, c httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (HistoryPage, error) {
	q, err := historyQuery(&c.Query)
	if err != nil {
		return HistoryPage{}, err
	}
	q.Window = window(ctx, c.Position, c.Backward, c.Limit)
	q.Reader = callerOf(ctx).ID
	p, err := s.stores.Messages.History(ctx, q)
	if err != nil {
		return HistoryPage{}, err
	}
	ms := p.Page.Rows
	if r := p.Root; r != nil {
		for _, m := range []*store.Message{r.Message, r.Opened} {
			if m != nil {
				ms = append(slices.Clip(ms), *m)
			}
		}
	}
	rows, err := s.messageRows(ctx, ms)
	if err != nil {
		return HistoryPage{}, err
	}
	n := len(p.Page.Rows)
	var out HistoryPage
	if out.List, err = listOf(c.SealNext, c.SealPrev, rows[:n:n], &p.Page); err != nil {
		return HistoryPage{}, err
	}
	out.Root, err = s.historyRoot(ctx, p.Root, rows[n:])
	return out, err
}

// historyQuery answers q as the store reads it, refusing an about that
// does not parse or comes with a thread, and a choice off a poll's list.
func historyQuery(q *HistoryQuery) (*store.HistoryQuery, error) {
	field := func(path string, c errcode.Code, msg string) error {
		return refuse(codeBadQuery, msg, errcode.FieldErrors{{Path: path, Code: c}})
	}
	out := &store.HistoryQuery{}
	if q.Thread != nil {
		out.Thread = ids.Thread(*q.Thread)
	}
	if q.About != nil {
		a, ok := parseAbout(string(*q.About))
		switch {
		case !ok:
			return nil, field("about", errcode.FieldMalformed, "about names a root as task:<n>, post:<id> or poll:<id>")
		case q.Thread != nil:
			return nil, field("about", errcode.FieldDuplicate, "about reads one root's comments: leave the thread out")
		}
		out.About = a
	}
	if q.Choice != nil {
		if out.About.Kind != rule.AboutPoll {
			return nil, field("choice", errcode.FieldUnknown, "choice filters a poll's ballots: read the poll with about poll:<id>")
		}
		out.Choice = string(*q.Choice)
	}
	return out, nil
}

// parseAbout reads <kind>:<id>, kind task, post or poll and id 1 to
// wire.MaxID.
func parseAbout(v string) (store.About, bool) {
	k, id, ok := strings.Cut(v, ":")
	n, err := strconv.ParseInt(id, 10, 64)
	switch kind := rule.AboutKind(k); {
	case !ok || err != nil || n < 1 || n > wire.MaxID || id != strconv.FormatInt(n, 10):
	case kind == rule.AboutTask, kind == rule.AboutPost, kind == rule.AboutPoll:
		return store.About{Kind: kind, ID: n}, true
	}
	return store.About{}, false
}

// historyRoot renders an about read's root, rows holding r's Message
// then its Opened as rendered: a task's row is read after the page, and a
// task gone from work answers no root.
func (s *Server) historyRoot(ctx context.Context, r *store.HistoryRoot, rows []MessageRow) (*HistoryRoot, error) {
	switch {
	case r == nil:
		return nil, nil
	case r.Task == 0 && r.Message != nil:
		out := &HistoryRoot{Kind: rule.AboutPost, Message: &rows[0]}
		if r.Message.Poll != nil {
			out.Kind = rule.AboutPoll
		}
		return out, nil
	case r.Task == 0:
		return nil, nil
	}
	t, err := s.stores.Tasks.Task(ctx, r.Task)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	task, err := s.taskRows(ctx, []store.Task{t})
	if err != nil {
		return nil, err
	}
	answer, err := s.withPolls(ctx, &task[0])
	if err != nil {
		return nil, err
	}
	out := &HistoryRoot{Kind: rule.AboutTask, Task: &answer}
	if r.Opened != nil {
		out.Opened = &rows[len(rows)-1]
	}
	return out, nil
}

func (s *Server) conversations(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[ConversationRow], error) {
	p, err := s.stores.Messages.Conversations(ctx, callerOf(ctx).ID, window(ctx, c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[ConversationRow]{}, err
	}
	last := make([]store.Message, len(p.Rows))
	for i := range p.Rows {
		last[i] = p.Rows[i].Last
	}
	who := identitiesOf(last)
	for i := range p.Rows {
		if p.Rows[i].Target.Kind == rule.ThreadDirect {
			who = append(who, p.Rows[i].Target.Direct)
		}
	}
	names, err := s.stores.Identities.Names(ctx, who)
	if err != nil {
		return httpwire.List[ConversationRow]{}, err
	}
	msgs := messageRowsOf(names, last)
	ref := func(id ids.Identity) IdentityRef { return refOf(names, id) }
	rows := make([]ConversationRow, len(p.Rows))
	for i := range p.Rows {
		c := &p.Rows[i]
		rows[i] = ConversationRow{Last: msgs[i], Thread: threadOf(c.Thread, c.Target, ref), Unread: wire.Count(c.Unread)}
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) inbox(ctx context.Context, c httpwire.Call[httpwire.None, InboxQuery, httpwire.None, httpwire.None]) (InboxPage, error) {
	who := callerOf(ctx).ID
	in, err := s.stores.Messages.Inbox(ctx, who, window(ctx, c.Position, c.Backward, c.Limit))
	if err != nil {
		return InboxPage{}, err
	}
	l, err := listOf(c.SealNext, c.SealPrev, messageRowsOf(in.Names, in.Page.Rows), &in.Page)
	if err != nil {
		return InboxPage{}, err
	}
	out := InboxPage{List: l, Notices: make([]NoticeRow, len(in.Notices))}
	t := pageToken{who: who, head: in.Head}
	for i := range in.Notices {
		n := &in.Notices[i]
		out.Notices[i] = NoticeRow{ID: wire.NoticeID(n.ID), At: n.At, Kind: n.Kind, By: refOf(in.Names, n.By), Thread: wire.ThreadID(n.Thread)}
		if n.Ref.Kind != "" {
			out.Notices[i].Ref = new(n.Ref)
		}
		t.notices = max(t.notices, n.ID)
	}
	if rows := in.Page.Rows; len(rows) > 0 {
		t.lo, t.hi = rows[0].Seq, rows[len(rows)-1].Seq
	}
	if t.covers() {
		if out.Token, err = t.seal(ctx); err != nil {
			return InboxPage{}, err
		}
	}
	return out, nil
}

func (s *Server) ack(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, AckBody, httpwire.None]) (httpwire.None, error) {
	who := callerOf(ctx).ID
	t, err := openPageToken(ctx, c.Body.Token)
	if err != nil {
		return httpwire.None{}, err
	}
	if t.who != who {
		return httpwire.None{}, tokenInvalid()
	}
	if err := s.stores.Messages.Ack(ctx, who, store.Ack{At: s.now(), Head: t.head, Lo: t.lo, Hi: t.hi, NoticeThrough: t.notices}); err != nil {
		return httpwire.None{}, err
	}
	s.marks.lift(who)
	return httpwire.None{}, nil
}

// pageToken is what an inbox page's ack covers: the reading identity, the
// lowest and highest seq the page listed (0 for none), its highest notice
// id and the commit stamp head of the read that served it.
type pageToken struct {
	head    time.Time
	who     ids.Identity
	lo, hi  uint64
	notices ids.Notice
}

const (
	pageTokenPurpose = "inbox.page"
	pageTokenLen     = 40
	// pageTokenTTL bounds how long a printed page waits for its ack.
	pageTokenTTL = time.Hour
)

// tokenInvalid answers an ack whose token does not open for this
// credential, names another identity or covers nothing; it acks nothing.
func tokenInvalid() *httpwire.Error {
	return &httpwire.Error{Code: CodeInboxToken, Message: "this inbox page's token does not open for this credential and identity, or has passed its hour: nothing was marked read"}
}

func (t pageToken) covers() bool { return t.hi != 0 || t.notices != 0 }

func (t pageToken) seal(ctx context.Context) (wire.PageToken, error) {
	b := binary.BigEndian.AppendUint64(nil, uint64(t.who)) //nolint:gosec // G115: an id is never negative.
	b = binary.BigEndian.AppendUint64(b, t.lo)
	b = binary.BigEndian.AppendUint64(b, t.hi)
	b = binary.BigEndian.AppendUint64(b, uint64(t.notices)) //nolint:gosec // G115: an id is never negative.
	b = binary.BigEndian.AppendUint64(b, uint64(t.head.UnixMilli()))
	v, err := httpwire.Seal(ctx, pageTokenPurpose, b, pageTokenTTL)
	return wire.PageToken(v), err
}

// openPageToken answers the token v seals for this request's credential,
// tokenInvalid for one that does not open or covers nothing; a sealer
// holding no key stays the server's error.
func openPageToken(ctx context.Context, v wire.PageToken) (pageToken, error) {
	b, err := httpwire.Open(ctx, pageTokenPurpose, string(v))
	switch {
	case errors.Is(err, httpwire.ErrSealed):
		return pageToken{}, tokenInvalid()
	case err != nil:
		return pageToken{}, err
	case len(b) != pageTokenLen:
		return pageToken{}, tokenInvalid()
	}
	t := pageToken{
		who: ids.Identity(binary.BigEndian.Uint64(b)), //nolint:gosec // G115: ack refuses a who that is not the caller.
		lo:  binary.BigEndian.Uint64(b[8:]), hi: binary.BigEndian.Uint64(b[16:]),
		notices: ids.Notice(binary.BigEndian.Uint64(b[24:])),                  //nolint:gosec // G115: any value acks only the caller's own notices.
		head:    time.UnixMilli(int64(binary.BigEndian.Uint64(b[32:]))).UTC(), //nolint:gosec // G115: any bit pattern is a millisecond instant.
	}
	if !t.covers() {
		return pageToken{}, tokenInvalid()
	}
	return t, nil
}

// receipts answers the handler that reads the deliveries of a message of
// kind.
func (s *Server) receipts(kind ids.MessageKind) func(context.Context, httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (ReceiptsAnswer, error) {
	return func(ctx context.Context, c httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (ReceiptsAnswer, error) {
		return s.receiptsOf(ctx, ids.MessageRef{Kind: kind, ID: ids.Message(c.Params.ID)})
	}
}

func (s *Server) receiptsOf(ctx context.Context, ref ids.MessageRef) (ReceiptsAnswer, error) {
	rs, err := s.stores.Messages.Receipts(ctx, ref, callerOf(ctx).ID)
	if err != nil {
		return ReceiptsAnswer{}, err
	}
	readers := make([]ids.Identity, len(rs))
	for i := range rs {
		readers[i] = rs[i].Who
	}
	who, err := s.refs(ctx, readers...)
	if err != nil {
		return ReceiptsAnswer{}, err
	}
	out := ReceiptsAnswer{Receipts: make([]ReceiptRow, len(rs))}
	for i := range rs {
		out.Receipts[i] = ReceiptRow{Who: who[i], Woken: rs[i].Woken, Read: instant(rs[i].Read)}
	}
	return out, nil
}

func (s *Server) subscribe(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, SubscriptionBody, httpwire.None]) (httpwire.None, error) {
	b := &c.Body
	t, err := subscriptionTarget(&b.Target, codeInvalidBody, "target.")
	if err != nil {
		return httpwire.None{}, err
	}
	f := store.Follow{Target: t, Who: callerOf(ctx).ID}
	switch root := rootTarget(t.Kind); {
	case root && b.Level != nil:
		return httpwire.None{}, refuse(codeInvalidBody, "a task or post follow wakes on every comment and takes no level", errcode.FieldErrors{{Path: "level", Code: errcode.FieldUnknown}})
	case !root && b.Level == nil:
		return httpwire.None{}, refuse(codeInvalidBody, "a path or thread follow names its wake level", errcode.FieldErrors{{Path: "level", Code: errcode.FieldRequired}})
	case !root:
		f.Level = *b.Level
	}
	return httpwire.None{}, rootRefusal(s.stores.Messages.Follow(ctx, f), "target.id")
}

func (s *Server) unsubscribe(ctx context.Context, c httpwire.Call[httpwire.None, SubscriptionTarget, httpwire.None, httpwire.None]) (httpwire.None, error) {
	t, err := subscriptionTarget(&c.Query, codeBadQuery, "")
	if err != nil {
		return httpwire.None{}, err
	}
	return httpwire.None{}, rootRefusal(s.stores.Messages.Unfollow(ctx, store.Follow{Target: t, Who: callerOf(ctx).ID}), "id")
}

func rootTarget(k rule.TargetKind) bool { return k == rule.TargetTask || k == rule.TargetPost }

// subscriptionTarget answers t as the rule package keys it, refusing with
// code c a path kind without its path or with an id, and any other kind
// without its id or with a path; at prefixes each field's path.
func subscriptionTarget(t *SubscriptionTarget, c errcode.Code, at string) (rule.Target, error) {
	field := func(f string, fc errcode.Code) error {
		return refuse(c, "a path target names its path, and a thread, task or post target its id", errcode.FieldErrors{{Path: at + f, Code: fc}})
	}
	isPath := t.Kind == rule.TargetPath
	switch {
	case isPath && t.Path == nil:
		return rule.Target{}, field(fieldPath, errcode.FieldRequired)
	case isPath && t.ID != nil:
		return rule.Target{}, field("id", errcode.FieldUnknown)
	case isPath:
		return rule.Target{Kind: t.Kind, Key: string(*t.Path)}, nil
	case t.ID == nil:
		return rule.Target{}, field("id", errcode.FieldRequired)
	case t.Path != nil:
		return rule.Target{}, field(fieldPath, errcode.FieldUnknown)
	}
	return rule.Target{Kind: t.Kind, Key: strconv.FormatInt(int64(*t.ID), 10)}, nil
}

// messageRows renders ms with every identity under its current name.
func (s *Server) messageRows(ctx context.Context, ms []store.Message) ([]MessageRow, error) {
	names, err := s.stores.Identities.Names(ctx, identitiesOf(ms))
	if err != nil {
		return nil, err
	}
	return messageRowsOf(names, ms), nil
}

// identitiesOf is every identity ms's rows name.
func identitiesOf(ms []store.Message) []ids.Identity {
	who := make([]ids.Identity, 0, 2*len(ms))
	for i := range ms {
		who = append(who, ms[i].Identities()...)
	}
	return who
}

// messageRowsOf renders ms under the names names holds, a removed message
// as its tombstone and a server post as its status and fact.
func messageRowsOf(names map[ids.Identity]store.Named, ms []store.Message) []MessageRow {
	ref := func(id ids.Identity) IdentityRef { return refOf(names, id) }
	rows := make([]MessageRow, len(ms))
	for i := range ms {
		m := &ms[i]
		r := &rows[i]
		*r = MessageRow{
			At: m.At, ReplacedAt: instant(m.ReplacedAt), Wake: m.Wake, Ref: m.Ref(),
			About: aboutRow(&m.About), Thread: threadOf(m.Thread, m.Target, ref),
		}
		if m.Sender != 0 {
			r.Sender = new(ref(m.Sender))
		}
		switch {
		case m.Removal != nil:
			r.Removed = &RemovalRow{At: m.Removal.At, Kind: m.Removal.Kind, By: ref(m.Removal.By)}
		case m.Status != "":
			factOf(r, m, ref)
		default:
			r.Subject, r.Body = new(m.Subject), new(m.Body)
		}
		if m.About.Kind == rule.AboutNone {
			r.Comments, r.Following = new(wire.Count(m.Comments)), new(m.Following)
		}
		if m.Choice != "" {
			r.Choice = new(wire.OptionKey(m.Choice))
		}
		if m.Poll != nil {
			r.Poll = pollRow(m.Poll)
		}
		if m.SecretWarned {
			r.SecretWarning = &SecretFlag{Generic: true}
		}
	}
	return rows
}

// factOf sets a server post's status and the fact fields its kind holds.
func factOf(r *MessageRow, m *store.Message, ref func(ids.Identity) IdentityRef) {
	r.Status = new(m.Status)
	if m.Actor != 0 {
		r.Actor = new(ref(m.Actor))
	}
	if m.Task != 0 {
		r.Task = new(wire.TaskID(m.Task))
	}
	if m.To != 0 {
		r.To = new(ref(m.To))
	}
	if m.Reason != "" {
		r.Reason = new(m.Reason)
	}
	for _, o := range m.Opens {
		r.Opens = append(r.Opens, OpenedRow{ID: wire.TaskID(o.ID), Title: o.Title, Ready: o.Ready, Comments: wire.Count(o.Comments), Following: o.Following})
	}
	if m.Status == rule.StatusPollReached {
		r.Count = new(wire.Count(m.Count))
	}
	r.Counts = countRows(m.Counts)
	r.Result = resultRow(m.Result)
}

// pollRow renders p, its state read from Closed.
func pollRow(p *store.Poll) *PollRow {
	r := &PollRow{ClosesAt: p.ClosesAt, State: PollOpen, Options: countRows(p.Options), Result: resultRow(p.Result)}
	if p.Closed {
		r.State = PollClosed
	}
	if p.BallotCount != 0 {
		r.BallotCount = new(wire.BallotCount(p.BallotCount))
	}
	if p.Task != 0 {
		r.Task = &TaskLink{Kind: rule.AboutTask, ID: wire.TaskID(p.Task)}
	}
	if b := p.Mine; b != nil {
		r.Mine = &MyBallotRow{Ref: b.Ref, Choice: wire.OptionKey(b.Choice), ReplaceBy: instant(b.ReplaceBy)}
	}
	return r
}

func resultRow(p *rule.PollResult) *PollResultRow {
	if p == nil {
		return nil
	}
	r := &PollResultRow{Outcome: p.Outcome, Options: make([]wire.OptionKey, len(p.Options))}
	for i, o := range p.Options {
		r.Options[i] = wire.OptionKey(o)
	}
	return r
}

func countRows(cs []rule.OptionCount) []OptionCountRow {
	out := make([]OptionCountRow, 0, len(cs))
	for _, c := range cs {
		out = append(out, OptionCountRow{Option: wire.OptionKey(c.Option), Count: wire.Count(c.Count)})
	}
	return out
}

// aboutRow renders a's root, kind none alone on a root.
func aboutRow(a *store.About) AboutRow {
	out := AboutRow{Kind: a.Kind}
	if a.Kind == rule.AboutNone {
		return out
	}
	out.ID = new(wire.RootID(a.ID))
	if a.Removed {
		out.Removed = new(true)
	} else if a.Subject != "" {
		out.Subject = new(a.Subject)
	}
	return out
}

func threadOf(id ids.Thread, t store.Target, ref func(ids.Identity) IdentityRef) Thread {
	th := Thread{ID: wire.ThreadID(id), Kind: t.Kind}
	switch t.Kind {
	case rule.ThreadPath:
		th.Path = new(wire.WorkPath(t.Path))
	case rule.ThreadDirect:
		d := ref(t.Direct)
		th.Direct = &d
	case rule.ThreadAnnounce, rule.ThreadCards:
		// No path and no recipient.
	}
	return th
}

// instant is t, nil when zero.
func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
