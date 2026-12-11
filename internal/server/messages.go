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
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/secretwarn"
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
	ByMS       *wire.ByMS    `json:"by_ms,omitempty"`
	Target     PostTarget    `json:"target"`
	Subject    wire.Subject  `json:"subject"`
	Body       wire.PostText `json:"body"`
	Wake       rule.Wake     `json:"wake"`
	Names      wire.Names    `json:"names,omitempty"`
	NotifyRead wire.Names    `json:"notify_read,omitempty"`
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

// SecretWarning names, to the post's author only, the secret pattern a
// post matched, the post, and on an agent's post the instant its retract
// window closes; the owner's post has no retract, only the owner's delete.
type SecretWarning struct {
	RetractBy *time.Time      `json:"retract_by,omitempty"`
	Rule      string          `json:"rule"`
	Ref       wire.MessageRef `json:"ref"`
}

// SecretFlag is the warning every read of a warned post carries: Generic
// is always true, and no rule is named.
type SecretFlag struct {
	Generic bool `json:"generic"`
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
	At            time.Time       `json:"at"`
	Status        *rule.Status    `json:"status,omitempty"`
	Removed       *RemovalRow     `json:"removed,omitempty"`
	SecretWarning *SecretFlag     `json:"secret_warning,omitempty"`
	Subject       *string         `json:"subject,omitempty"`
	Body          *string         `json:"body,omitempty"`
	Wake          rule.Wake       `json:"wake"`
	Thread        Thread          `json:"thread"`
	Ref           wire.MessageRef `json:"ref"`
	Sender        IdentityRef     `json:"sender"`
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
	Ref    *wire.MessageRef  `json:"ref,omitempty"`
	At     time.Time         `json:"at"`
	Kind   store.RemovalKind `json:"kind"`
	By     IdentityRef       `json:"by"`
	ID     wire.NoticeID     `json:"id"`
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

// maxPostRequest is a post request's byte bound: a body of
// wire.MaxPostBytes JSON-escaped is at most six times as long (\u00XX per
// byte, RFC 8259 section 7), beside the subject and the name lists.
const maxPostRequest = 7 * wire.MaxPostBytes

func messageRows() []httpwire.Endpoint {
	storeOwners := []*httpwire.Owner{store.RowOwner}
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
			Status: http.StatusCreated, Access: accessAgentOrOwner, Owners: storeOwners, MaxBody: maxPostRequest,
			Codes: []errcode.Code{CodeAnnounceAddressed, codeBodyFields},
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
			Name: "inbox.list", Method: http.MethodGet, Path: "/inbox", Summary: "Read the inbox",
			Description: "Lists a page of the caller's unread messages in delivery order, quiet ones included, with its removal notices and the token its ack carries; the read marks nothing.",
			Query:       reflect.TypeFor[InboxQuery](), Response: reflect.TypeFor[InboxPage](),
			List: true, Personal: true, Access: accessAgentOrOwner, Owners: storeOwners,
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
			Description: "Sets the caller's follow of a path, a task or a thread at a wake level.",
			Request:     reflect.TypeFor[SubscriptionBody](),
			Access:      accessAgentOrOwner, Owners: storeOwners, Codes: []errcode.Code{codeBodyFields},
		},
		{
			Name: "subscriptions.delete", Method: http.MethodDelete, Path: "/subscriptions", Summary: "Unfollow",
			Description: "Ends the caller's follow of a path, a task or a thread; a missing one changes nothing.",
			Query:       reflect.TypeFor[SubscriptionTarget](),
			Access:      accessAgentOrOwner, Owners: storeOwners, Codes: []errcode.Code{codeBadQuery},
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
		bind("posts.receipts", s.receipts(wire.MessagePost)),
		bind("announcements.receipts", s.receipts(wire.MessageAnnouncement)),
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
		return PostAnswer{}, unknownName(err)
	}
	a := PostAnswer{Ref: p.Message.Ref(), Thread: p.Message.Thread, Unmatched: union(nil, p.Unmatched), Renamed: renamedOf(p.Names, p.Renamed)}
	if h := p.FollowHint; h != nil {
		a.FollowHint = &SubscriptionTarget{}
		switch h.Kind {
		case rule.ThreadPath:
			a.FollowHint.Path = new(h.Path)
		case rule.ThreadTask:
			a.FollowHint.Task = new(h.Task)
		}
	}
	if warned {
		a.SecretWarning = &SecretWarning{Rule: secret, Ref: a.Ref, RetractBy: instant(p.RetractBy)}
		slog.WarnContext(ctx, "post matched a secret pattern", "ref", a.Ref.String())
	}
	return a, nil
}

// postWrite answers b as the store writes it, its names as spelled,
// refusing a target or wake whose fields do not go together and a post to
// announce that names anyone but rule.Everyone, before any name resolves.
func postWrite(b *PostBody) (*store.PostWrite, error) {
	w := &store.PostWrite{Subject: string(b.Subject), Body: string(b.Body), Wake: b.Wake, Names: b.Names, NotifyRead: b.NotifyRead}
	t := &b.Target
	given := map[string]bool{fieldPath: t.Path != nil, "task": t.Task != nil, fieldName: t.Name != nil}
	want := map[rule.ThreadKind]string{rule.ThreadPath: fieldPath, rule.ThreadTask: "task", rule.ThreadDirect: fieldName, rule.ThreadAnnounce: ""}
	field, ok := want[t.Kind]
	if !ok {
		return nil, refuse(codeBodyFields, "a post goes to a path, a task, a name or announce", errcode.FieldErrors{{Path: "target.kind", Code: errcode.FieldEnum}})
	}
	for f, set := range given {
		if set != (f == field) {
			return nil, refuse(codeBodyFields, "a "+string(t.Kind)+" target names "+fieldOrNone(field), errcode.FieldErrors{{Path: "target." + f, Code: errcode.FieldRequired}})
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
	if err := checkWake(b); err != nil {
		return nil, err
	}
	if (b.ByMS == nil) != (len(b.NotifyRead) == 0) {
		return nil, refuse(codeBodyFields, "notify_read and by_ms go together", errcode.FieldErrors{{Path: "by_ms", Code: errcode.FieldRequired}})
	}
	if b.ByMS != nil {
		w.By = time.Duration(*b.ByMS) * time.Millisecond
	}
	return w, nil
}

// checkWake refuses b's wake when its names do not go with it, and a post to
// announce that names anyone but rule.Everyone.
func checkWake(b *PostBody) error {
	if b.Wake == rule.WakeNames && len(b.Names) == 0 {
		return refuse(codeBodyFields, "a names wake names one name or more", errcode.FieldErrors{{Path: "names", Code: errcode.FieldRequired}})
	}
	if b.Wake != rule.WakeNames && len(b.Names) > 0 {
		return refuse(codeBodyFields, "names go with a names wake only", errcode.FieldErrors{{Path: "names", Code: errcode.FieldEnum}})
	}
	if b.Target.Kind == rule.ThreadAnnounce && (b.Wake == rule.WakeNames || slices.ContainsFunc(rule.OpeningNames(string(b.Body)), notEveryone)) {
		return &httpwire.Error{Code: CodeAnnounceAddressed, Message: "this post to announce names someone other than @all, in its wake or its opening names: nothing was posted"}
	}
	return nil
}

func notEveryone(name string) bool { return name != rule.Everyone }

// renamedOf renders each old name the post resolved once, in order, its
// identity under the current name.
func renamedOf(names map[wire.IdentityID]store.Named, rs []store.Renamed) []RenamedName {
	out := []RenamedName{}
	for i := range rs {
		n := RenamedName{Name: rs[i].Name, Now: refOf(names, rs[i].Now)}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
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
		rows[i] = ConversationRow{Last: msgs[i], Thread: msgs[i].Thread, Unread: wire.Count(p.Rows[i].Unread)}
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) inbox(ctx context.Context, c httpwire.Call[httpwire.None, InboxQuery, httpwire.None, httpwire.None]) (InboxPage, error) {
	who := callerOf(ctx).ID
	in, err := s.stores.Messages.Inbox(ctx, who, window(c.Position, c.Backward, c.Limit))
	if err != nil {
		return InboxPage{}, err
	}
	l, err := listOf(c.SealNext, c.SealPrev, messageRowsOf(in.Names, in.Page.Rows), &in.Page)
	if err != nil {
		return InboxPage{}, err
	}
	out := InboxPage{List: l, Notices: make([]NoticeRow, len(in.Notices))}
	t := pageToken{who: who}
	for i := range in.Notices {
		n := &in.Notices[i]
		out.Notices[i] = NoticeRow{ID: n.ID, At: n.At, Kind: n.Kind, By: refOf(in.Names, n.By), Thread: n.Thread}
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
	if err := s.stores.Messages.Ack(ctx, who, store.Ack{At: s.now(), Lo: t.lo, Hi: t.hi, NoticeThrough: t.notices}); err != nil {
		return httpwire.None{}, err
	}
	s.marks.lift(who)
	return httpwire.None{}, nil
}

// pageToken is what an inbox page's ack covers: the reading identity, the
// lowest and highest seq the page listed (0 for none) and its highest
// notice id.
type pageToken struct {
	who     wire.IdentityID
	lo, hi  uint64
	notices wire.NoticeID
}

const (
	pageTokenPurpose = "inbox.page"
	pageTokenLen     = 32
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
	b := binary.BigEndian.AppendUint64(nil, uint64(t.who)) //nolint:gosec // G115: ids are 1 to wire.MaxID.
	b = binary.BigEndian.AppendUint64(b, t.lo)
	b = binary.BigEndian.AppendUint64(b, t.hi)
	b = binary.BigEndian.AppendUint64(b, uint64(t.notices)) //nolint:gosec // G115: ids are 1 to wire.MaxID.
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
		who: wire.IdentityID(binary.BigEndian.Uint64(b)), //nolint:gosec // G115: a sealed id is 1 to wire.MaxID.
		lo:  binary.BigEndian.Uint64(b[8:]), hi: binary.BigEndian.Uint64(b[16:]),
		notices: wire.NoticeID(binary.BigEndian.Uint64(b[24:])), //nolint:gosec // G115: a sealed id is 1 to wire.MaxID.
	}
	if !t.covers() {
		return pageToken{}, tokenInvalid()
	}
	return t, nil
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
	t, err := subscriptionTarget(&c.Body.Target, codeBodyFields, "target.")
	if err != nil {
		return httpwire.None{}, err
	}
	return httpwire.None{}, s.stores.Messages.Follow(ctx, store.Follow{Target: t, Level: c.Body.Level, Who: callerOf(ctx).ID})
}

func (s *Server) unsubscribe(ctx context.Context, c httpwire.Call[httpwire.None, SubscriptionTarget, httpwire.None, httpwire.None]) (httpwire.None, error) {
	t, err := subscriptionTarget(&c.Query, codeBadQuery, "")
	if err != nil {
		return httpwire.None{}, err
	}
	return httpwire.None{}, s.stores.Messages.Unfollow(ctx, store.Follow{Target: t, Who: callerOf(ctx).ID})
}

// subscriptionTarget answers t as the rule package keys it, refusing
// anything but exactly one of its fields with code c.
func subscriptionTarget(t *SubscriptionTarget, c errcode.Code, at string) (rule.Target, error) {
	var out []rule.Target
	if t.Path != nil {
		out = append(out, rule.Target{Kind: rule.TargetPath, Key: string(*t.Path)})
	}
	if t.Task != nil {
		out = append(out, rule.Target{Kind: rule.TargetTask, Key: strconv.FormatInt(int64(*t.Task), 10)})
	}
	if t.Thread != nil {
		out = append(out, rule.Target{Kind: rule.TargetThread, Key: strconv.FormatInt(int64(*t.Thread), 10)})
	}
	if len(out) != 1 {
		return rule.Target{}, refuse(c, "name exactly one of path, task and thread", errcode.FieldErrors{{Path: at + fieldPath, Code: errcode.FieldRequired}})
	}
	return out[0], nil
}

// messageRows renders ms with every identity under its current name.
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
	return messageRowsOf(names, ms), nil
}

// messageRowsOf renders ms under the names names holds, a removed message
// as its tombstone.
func messageRowsOf(names map[wire.IdentityID]store.Named, ms []store.Message) []MessageRow {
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
		if m.SecretWarned {
			rows[i].SecretWarning = &SecretFlag{Generic: true}
		}
	}
	return rows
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
