package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// PostTarget is where a post goes: kind path names Path, task names Task,
// direct names Name, and announce names none.
type PostTarget struct {
	Path *wire.WorkPath  `json:"path,omitempty"`
	Task *wire.TaskID    `json:"task,omitempty"`
	Name *wire.Name      `json:"name,omitempty"`
	Kind rule.ThreadKind `json:"kind"`
}

// PostBody is a post. Names are the names a names wake wakes; NotifyRead
// asks them to confirm their read within ByMS.
type PostBody struct {
	ByMS       *wire.ByMS   `json:"by_ms,omitempty"`
	Target     PostTarget   `json:"target"`
	Subject    wire.Subject `json:"subject"`
	Body       wire.Text    `json:"body"`
	Wake       rule.Wake    `json:"wake"`
	Names      wire.Names   `json:"names,omitempty"`
	NotifyRead wire.Names   `json:"notify_read,omitempty"`
}

// PostAnswer is a post's reference and thread, the names that matched nobody and
// the old names that resolved to a renamed identity. FollowHint is the
// thread's canonical target on an agent's first post in a path or task
// thread none of its subscriptions match; SecretWarning is set when the
// post matched a secret pattern, which never refuses it.
type PostAnswer struct {
	FollowHint    *SubscriptionTarget `json:"follow_hint,omitempty"`
	SecretWarning *SecretWarning      `json:"secret_warning,omitempty"`
	Unmatched     []wire.Name         `json:"unmatched"`
	Renamed       []RenamedName       `json:"renamed"`
	Ref           wire.MessageRef     `json:"ref"`
	Thread        wire.ThreadID       `json:"thread"`
}

// RenamedName is an old name a post spelled, and the identity it named,
// under its current name.
type RenamedName struct {
	Name wire.Name   `json:"name"`
	Now  IdentityRef `json:"now"`
}

// SecretWarning names the secret pattern a post matched, the post, and on
// an agent's post the instant its retract window closes; the owner's post
// has no retract, only the owner's delete.
type SecretWarning struct {
	RetractBy *time.Time      `json:"retract_by,omitempty"`
	Rule      string          `json:"rule"`
	Ref       wire.MessageRef `json:"ref"`
}

// Thread is a message's thread as the wire names it.
type Thread struct {
	Path   *wire.WorkPath  `json:"path,omitempty"`
	Task   *wire.TaskID    `json:"task,omitempty"`
	Direct *IdentityRef    `json:"direct,omitempty"`
	Kind   rule.ThreadKind `json:"kind"`
	ID     wire.ThreadID   `json:"id"`
}

// MessageRow is a stored message, its sender under the current name. A
// removed message is its tombstone: Removed is set, Subject and Body are
// absent.
type MessageRow struct {
	At      time.Time       `json:"at"`
	Status  *rule.Status    `json:"status,omitempty"`
	Removed *RemovalRow     `json:"removed,omitempty"`
	Subject *string         `json:"subject,omitempty"`
	Body    *string         `json:"body,omitempty"`
	Wake    rule.Wake       `json:"wake"`
	Thread  Thread          `json:"thread"`
	Ref     wire.MessageRef `json:"ref"`
	Sender  IdentityRef     `json:"sender"`
}

// RemovalRow is how a message was removed, by whom and when.
type RemovalRow struct {
	At   time.Time         `json:"at"`
	Kind store.RemovalKind `json:"kind"`
	By   IdentityRef       `json:"by"`
}

// NoticeRow tells the caller that a message or a whole thread it had read
// was removed. Ref is absent for a thread's notice.
type NoticeRow struct {
	Ref    *wire.MessageRef  `json:"ref,omitempty"`
	At     time.Time         `json:"at"`
	Kind   store.RemovalKind `json:"kind"`
	By     IdentityRef       `json:"by"`
	Thread wire.ThreadID     `json:"thread"`
}

// HistoryQuery is a history page, of one thread or of every thread.
type HistoryQuery struct {
	Thread *wire.ThreadID `json:"thread,omitempty"`
	httpwire.Page
}

// ConversationRow is a thread as the caller sees it.
type ConversationRow struct {
	Thread Thread     `json:"thread"`
	Last   MessageRow `json:"last"`
	Unread int64      `json:"unread"`
}

// InboxAnswer is the caller's unread messages, in commit order, and its
// removal notices, each answered once.
type InboxAnswer struct {
	Messages []MessageRow `json:"messages"`
	Notices  []NoticeRow  `json:"notices"`
}

// AckBody marks read every delivery of the caller's committed at or before
// the message Through names.
type AckBody struct {
	Through wire.MessageRef `json:"through"`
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

// SubscriptionTarget names exactly one of a path, a task or a thread.
type SubscriptionTarget struct {
	Path   *wire.WorkPath `json:"path,omitempty"`
	Task   *wire.TaskID   `json:"task,omitempty"`
	Thread *wire.ThreadID `json:"thread,omitempty"`
}

// SubscriptionBody is one of the caller's voluntary follows.
type SubscriptionBody struct {
	Target SubscriptionTarget `json:"target"`
	Level  rule.Level         `json:"level"`
}

// readLimit is an inbox read's most messages.
const readLimit = 200

func messageRows() []httpwire.Endpoint {
	storeOwners := []*httpwire.Owner{storeOwner}
	bound := []*httpwire.Owner{storeOwner, historyOwner}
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
			Description: "Posts to a path, a task, a name or announce; the answer names the names that matched nobody.",
			Request:     reflect.TypeFor[PostBody](), Response: reflect.TypeFor[PostAnswer](),
			Status: http.StatusCreated, Access: accessAgentOrOwner, Keyed: true, Owners: storeOwners,
			Codes: []httpserver.ErrorCode{grelotCode(wire.CodeIncarnationChanged)},
		},
		{
			Name: "history.list", Method: http.MethodGet, Path: "/history", Summary: "Read history",
			Description: "Lists one thread's messages, or every thread's, newest first.",
			Query:       reflect.TypeFor[HistoryQuery](), Response: reflect.TypeFor[httpwire.List[MessageRow]](),
			List: true, Access: accessAgentOrOwner, Owners: storeOwners,
		},
		{
			Name: "conversations.list", Method: http.MethodGet, Path: "/conversations", Summary: "List conversations",
			Description: "Lists the caller's threads with their last message and unread count, newest first.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[ConversationRow]](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: storeOwners,
		},
		{
			Name: "inbox.read", Method: http.MethodGet, Path: "/inbox", Summary: "Read the inbox",
			Description: "Answers the caller's unread messages in commit order, quiet ones included.",
			Response:    reflect.TypeFor[InboxAnswer](),
			Personal:    true, Access: accessAgentOrOwner, Owners: storeOwners,
		},
		{
			Name: "inbox.ack", Method: http.MethodPost, Path: "/inbox/ack", Summary: "Mark messages read",
			Description: "Marks read every delivery of the caller's committed at or before the message named; a repeat changes nothing.",
			Request:     reflect.TypeFor[AckBody](),
			Access:      accessAgentOrOwner, Owners: storeOwners,
		},
		receipts("posts.receipts", "/posts/{id}/receipts", "Read a message's receipts", "Lists a message's deliveries and who has read it."),
		receipts("announcements.receipts", "/announcements/{id}/receipts", "Read an announcement's receipts", "Lists an announcement's deliveries and who has read it."),
		{
			Name: "subscriptions.put", Method: http.MethodPut, Path: "/subscriptions", Summary: "Follow",
			Description: "Sets the caller's follow of a path, a task or a thread at a wake level.",
			Request:     reflect.TypeFor[SubscriptionBody](),
			Access:      accessAgentOrOwner, Owners: bound,
		},
		{
			Name: "subscriptions.delete", Method: http.MethodDelete, Path: "/subscriptions", Summary: "Unfollow",
			Description: "Ends the caller's follow of a path, a task or a thread; a missing one changes nothing.",
			Query:       reflect.TypeFor[SubscriptionTarget](),
			Access:      accessAgentOrOwner, Owners: bound,
		},
	}
}

func (s *Server) messageBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("posts.create", s.post),
		httpwire.Bind("history.list", s.history),
		httpwire.Bind("conversations.list", s.conversations),
		httpwire.Bind("inbox.read", s.inbox),
		httpwire.Bind("inbox.ack", s.ack),
		httpwire.Bind("posts.receipts", s.receipts(wire.MessagePost)),
		httpwire.Bind("announcements.receipts", s.receipts(wire.MessageAnnouncement)),
		httpwire.Bind("subscriptions.put", s.subscribe),
		httpwire.Bind("subscriptions.delete", s.unsubscribe),
	}
}

func (s *Server) post(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, PostBody, httpwire.None]) (PostAnswer, error) {
	b := &c.Body
	w, err := postWrite(b)
	if err != nil {
		return PostAnswer{}, err
	}
	w.Sender = callerOf(ctx).ID
	p, err := s.stores.Messages.Post(ctx, w)
	if err != nil {
		return PostAnswer{}, unknownName(err)
	}
	renamed, err := s.renamedOf(ctx, p.Renamed)
	if err != nil {
		return PostAnswer{}, err
	}
	a := PostAnswer{Ref: p.Message.Ref(), Thread: p.Message.Thread, Unmatched: union(nil, p.Unmatched), Renamed: renamed}
	if h := p.FollowHint; h != nil {
		a.FollowHint = &SubscriptionTarget{}
		switch h.Kind {
		case rule.ThreadPath:
			a.FollowHint.Path = new(h.Path)
		case rule.ThreadTask:
			a.FollowHint.Task = new(h.Task)
		}
	}
	if p.SecretRule != "" {
		a.SecretWarning = &SecretWarning{Rule: p.SecretRule, Ref: a.Ref, RetractBy: instant(p.RetractBy)}
	}
	return a, nil
}

// postWrite answers b as the store writes it, its names as spelled,
// refusing a target or wake whose fields do not go together.
func postWrite(b *PostBody) (*store.PostWrite, error) {
	w := &store.PostWrite{Subject: string(b.Subject), Body: string(b.Body), Wake: b.Wake, Names: b.Names, NotifyRead: b.NotifyRead}
	t := &b.Target
	given := map[string]bool{"path": t.Path != nil, "task": t.Task != nil, "name": t.Name != nil}
	want := map[rule.ThreadKind]string{rule.ThreadPath: "path", rule.ThreadTask: "task", rule.ThreadDirect: "name", rule.ThreadAnnounce: ""}
	field, ok := want[t.Kind]
	if !ok {
		return nil, refuse(codeBadBody, "target.kind", wire.FieldEnum, "a post goes to a path, a task, a name or announce")
	}
	for f, set := range given {
		if set != (f == field) {
			return nil, refuse(codeBadBody, "target."+f, wire.FieldRequired, "a "+string(t.Kind)+" target names "+fieldOrNone(field))
		}
	}
	w.Target.Kind = t.Kind
	switch t.Kind {
	case rule.ThreadPath:
		w.Target.Path = *t.Path
	case rule.ThreadTask:
		w.Target.Task = *t.Task
	case rule.ThreadDirect:
		w.To = *t.Name
	}
	if b.Wake == rule.WakeNames && len(b.Names) == 0 {
		return nil, refuse(codeBadBody, "names", wire.FieldRequired, "a names wake names one name or more")
	}
	if b.Wake != rule.WakeNames && len(b.Names) > 0 {
		return nil, refuse(codeBadBody, "names", wire.FieldEnum, "names go with a names wake only")
	}
	if (b.ByMS == nil) != (len(b.NotifyRead) == 0) {
		return nil, refuse(codeBadBody, "by_ms", wire.FieldRequired, "notify_read and by_ms go together")
	}
	if b.ByMS != nil {
		w.By = time.Duration(*b.ByMS) * time.Millisecond
	}
	return w, nil
}

// renamedOf renders each old name the post resolved once, in order, its
// identity under the current name.
func (s *Server) renamedOf(ctx context.Context, rs []store.Renamed) ([]RenamedName, error) {
	ids := make([]wire.IdentityID, len(rs))
	for i := range rs {
		ids[i] = rs[i].Now
	}
	now, err := s.refs(ctx, ids...)
	if err != nil {
		return nil, err
	}
	out := []RenamedName{}
	for i := range rs {
		n := RenamedName{Name: rs[i].Name, Now: now[i]}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func fieldOrNone(f string) string {
	if f == "" {
		return "no path, task or name"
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

func (s *Server) history(ctx context.Context, c httpwire.Call[httpwire.None, HistoryQuery, httpwire.None, httpwire.None]) (httpwire.List[MessageRow], error) {
	q := &store.HistoryQuery{Window: window(c.Position, c.Backward, c.Limit)}
	if c.Query.Thread != nil {
		q.Thread = *c.Query.Thread
	}
	p, err := s.stores.Messages.History(ctx, q)
	if err != nil {
		return httpwire.List[MessageRow]{}, err
	}
	rows, err := s.messageRows(ctx, p.Rows)
	if err != nil {
		return httpwire.List[MessageRow]{}, err
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) conversations(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[ConversationRow], error) {
	p, err := s.stores.Messages.Conversations(ctx, callerOf(ctx).ID, window(c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[ConversationRow]{}, err
	}
	last := make([]store.Message, len(p.Rows))
	for i := range p.Rows {
		last[i] = p.Rows[i].Last
	}
	msgs, err := s.messageRows(ctx, last)
	if err != nil {
		return httpwire.List[ConversationRow]{}, err
	}
	rows := make([]ConversationRow, len(p.Rows))
	for i := range p.Rows {
		rows[i] = ConversationRow{Last: msgs[i], Thread: msgs[i].Thread, Unread: int64(p.Rows[i].Unread)}
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) inbox(ctx context.Context, _ httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (InboxAnswer, error) {
	in, err := s.stores.Messages.Inbox(ctx, callerOf(ctx).ID, readLimit)
	if err != nil {
		return InboxAnswer{}, err
	}
	rows, err := s.messageRows(ctx, in.Messages)
	if err != nil {
		return InboxAnswer{}, err
	}
	ids := make([]wire.IdentityID, len(in.Notices))
	for i := range in.Notices {
		ids[i] = in.Notices[i].By
	}
	by, err := s.refs(ctx, ids...)
	if err != nil {
		return InboxAnswer{}, err
	}
	notices := make([]NoticeRow, len(in.Notices))
	for i := range in.Notices {
		n := &in.Notices[i]
		notices[i] = NoticeRow{At: n.At, Kind: n.Kind, By: by[i], Thread: n.Thread}
		if n.Ref.Kind != "" {
			notices[i].Ref = new(n.Ref)
		}
	}
	return InboxAnswer{Messages: rows, Notices: notices}, nil
}

func (s *Server) ack(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, AckBody, httpwire.None]) (httpwire.None, error) {
	return httpwire.None{}, s.stores.Messages.Ack(ctx, callerOf(ctx).ID, c.Body.Through)
}

// receipts answers the handler that reads the deliveries of a message of
// kind.
func (s *Server) receipts(kind wire.MessageKind) func(context.Context, httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (ReceiptsAnswer, error) {
	return func(ctx context.Context, c httpwire.Call[MessageParams, httpwire.None, httpwire.None, httpwire.None]) (ReceiptsAnswer, error) {
		return s.receiptsOf(ctx, wire.MessageRef{Kind: kind, ID: c.Params.ID})
	}
}

func (s *Server) receiptsOf(ctx context.Context, ref wire.MessageRef) (ReceiptsAnswer, error) {
	rs, err := s.stores.Messages.Receipts(ctx, ref)
	if err != nil {
		return ReceiptsAnswer{}, err
	}
	ids := make([]wire.IdentityID, len(rs))
	for i := range rs {
		ids[i] = rs[i].Who
	}
	who, err := s.refs(ctx, ids...)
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
	t, err := subscriptionTarget(&c.Body.Target, codeBadBody, "target.")
	if err != nil {
		return httpwire.None{}, err
	}
	return httpwire.None{}, s.stores.Messages.Follow(ctx, store.Follow{Target: t, Incarnation: callerOf(ctx).Incarnation, Level: c.Body.Level, Who: callerOf(ctx).ID})
}

func (s *Server) unsubscribe(ctx context.Context, c httpwire.Call[httpwire.None, SubscriptionTarget, httpwire.None, httpwire.None]) (httpwire.None, error) {
	t, err := subscriptionTarget(&c.Query, codeBadQuery, "")
	if err != nil {
		return httpwire.None{}, err
	}
	return httpwire.None{}, s.stores.Messages.Unfollow(ctx, store.Follow{Target: t, Incarnation: callerOf(ctx).Incarnation, Who: callerOf(ctx).ID})
}

// subscriptionTarget answers t as the rule package keys it, refusing
// anything but exactly one of its fields with code c.
func subscriptionTarget(t *SubscriptionTarget, c httpserver.ErrorCode, at string) (rule.Target, error) {
	var out []rule.Target
	if t.Path != nil {
		out = append(out, rule.Target{Kind: rule.TargetPath, Key: string(*t.Path)})
	}
	if t.Task != nil {
		out = append(out, rule.Target{Kind: rule.TargetTask, Key: strconv.FormatUint(uint64(*t.Task), 10)})
	}
	if t.Thread != nil {
		out = append(out, rule.Target{Kind: rule.TargetThread, Key: strconv.FormatUint(uint64(*t.Thread), 10)})
	}
	if len(out) != 1 {
		return rule.Target{}, refuse(c, at+"path", wire.FieldRequired, "name exactly one of path, task and thread")
	}
	return out[0], nil
}

// messageRows renders ms with every identity under its current name, a
// removed message as its tombstone.
func (s *Server) messageRows(ctx context.Context, ms []store.Message) ([]MessageRow, error) {
	ids := make([]wire.IdentityID, 0, 2*len(ms))
	for i := range ms {
		ids = append(ids, ms[i].Sender)
		if ms[i].Target.Kind == rule.ThreadDirect {
			ids = append(ids, ms[i].Target.Direct)
		}
		if ms[i].Removal != nil {
			ids = append(ids, ms[i].Removal.By)
		}
	}
	names, err := s.stores.Identities.Names(ctx, ids)
	if err != nil {
		return nil, err
	}
	ref := func(id wire.IdentityID) IdentityRef { return refOf(names, id) }
	rows := make([]MessageRow, len(ms))
	for i := range ms {
		m := &ms[i]
		rows[i] = MessageRow{At: m.At, Sender: ref(m.Sender), Wake: m.Wake, Ref: m.Ref(), Thread: threadOf(m.Thread, m.Target, ref)}
		if r := m.Removal; r != nil {
			rows[i].Removed = &RemovalRow{At: r.At, Kind: r.Kind, By: ref(r.By)}
		} else {
			rows[i].Subject, rows[i].Body = new(m.Subject), new(m.Body)
		}
		if m.Status != "" {
			rows[i].Status = new(m.Status)
		}
	}
	return rows, nil
}

func threadOf(id wire.ThreadID, t store.Target, ref func(wire.IdentityID) IdentityRef) Thread {
	th := Thread{ID: id, Kind: t.Kind}
	switch t.Kind {
	case rule.ThreadPath:
		p := t.Path
		th.Path = &p
	case rule.ThreadTask:
		task := t.Task
		th.Task = &task
	case rule.ThreadDirect:
		d := ref(t.Direct)
		th.Direct = &d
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
