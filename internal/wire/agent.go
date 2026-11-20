package wire

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"time"
)

// The headers of a request acting as an agent identity, and of its answer.
const (
	// HeaderVersion is the client's version on a request, the server's on
	// every answer the gate admitted.
	HeaderVersion = "Grelot-Version"
	// HeaderSession is <provider>:<host session id>, the session acted as.
	HeaderSession = "Grelot-Session"
	// HeaderAs is a delegate's handle, acting as that delegate.
	HeaderAs = "Grelot-As"
	// HeaderSelf is 1 on a request the agent's own command sent.
	HeaderSelf = "Grelot-Self"
	// HeaderStatus is the session's status line on an answer.
	HeaderStatus = "Grelot-Status"
	// HeaderEnvironment and HeaderMachine carry the session start hook's
	// environment and machine for GET /v1/me's take-over hint, never the
	// query, which access logs keep.
	HeaderEnvironment = "Grelot-Environment"
	HeaderMachine     = "Grelot-Machine"
	// HeaderIdempotencyKey is a keyed row's key, a quoted RFC 8941 String
	// of IdempotencyKeyMin to IdempotencyKeyMax characters of
	// [A-Za-z0-9_-] (draft-ietf-httpapi-idempotency-key-header).
	HeaderIdempotencyKey = "Idempotency-Key"
)

// The identity states: GET /v1/me's State, and an identity's.
const (
	StateLive    = "live"
	StateDormant = "dormant"
	StateNone    = "none"
)

// The states of a receipt's recipient.
const (
	ReceiptRead    = "read"
	ReceiptUnread  = "unread"
	ReceiptDormant = "dormant"
	ReceiptRetired = "retired"
)

// Where is the machine, environment and checkouts a session reports.
type Where struct {
	Machine     MachineID     `json:"machine,omitempty"`
	Environment EnvironmentID `json:"environment,omitempty"`
	Checkouts   Checkouts     `json:"checkouts,omitempty"`
}

// Checkout is one working tree of the repo whose canonical root is Repo;
// Remote is a keyed hash of the clone's normalized remote.
type Checkout struct {
	Repo   WorkPath `json:"repo"`
	ID     Hash     `json:"id"`
	Remote Hash     `json:"remote"`
}

// The bounds of a request's paths, scope lists and checkouts, which the
// document states and the store holds them to.
const (
	// MaxPaths bounds one write's join-card fan-out, since each added work
	// path owes a card to every overlapping identity.
	MaxPaths = 16
	// MaxPathBytes bounds one stored path.
	MaxPathBytes = 1024
	// MaxScope bounds each allow and deny list of a grant.
	MaxScope = 16
	// MaxCheckouts matches the MaxPaths work paths an identity may hold.
	MaxCheckouts = 16
)

// The forms of a where's values: a machine is <kind>:<32 hex digits> and
// an environment 32 hex digits, each empty when unknown; a checkout's id
// and remote are 32 hex digits.
const (
	MachinePattern     = `^((dmi|macos|windows|machine-id):[0-9a-f]{32})?$`
	EnvironmentPattern = `^([0-9a-f]{32})?$`
	HashPattern        = `^[0-9a-f]{32}$`
)

// MachineID is a keyed hash of the machine, empty when unknown.
type MachineID string

// Pattern is the form the server takes, which the document states.
func (MachineID) Pattern() string { return MachinePattern }

// EnvironmentID is a keyed hash of the environment, empty when unknown.
type EnvironmentID string

// Pattern is the form the server takes, which the document states.
func (EnvironmentID) Pattern() string { return EnvironmentPattern }

// Hash is a checkout's keyed hash.
type Hash string

// Pattern is the form the server takes, which the document states.
func (Hash) Pattern() string { return HashPattern }

// Checkouts are a where's working trees, one per repo.
type Checkouts []Checkout

// Count is the entries the server takes, which the document states.
func (Checkouts) Count() (lo, hi int) { return 0, MaxCheckouts }

// WorkPath is a canonical path: absolute, clean, with no "..".
type WorkPath string

// MaxBytes is the length the server takes, which the document states.
func (WorkPath) MaxBytes() int { return MaxPathBytes }

// WorkPaths are an identity's work paths; a post's keep them as the one
// element NoChange.
type WorkPaths []WorkPath

// Count is the entries the server takes, which the document states.
func (WorkPaths) Count() (lo, hi int) { return 0, MaxPaths }

// NoChange is the value an identity field takes to keep its value.
const NoChange = "no change"

// AgentName is an identity's name.
type AgentName string

// Pattern is the form the server takes, which the document states.
func (AgentName) Pattern() string { return NamePattern }

// NewName is an identity's new name, or NoChange to keep it.
type NewName string

// Pattern is the form the server takes, which the document states.
func (NewName) Pattern() string { return NewNamePattern }

// Label is a delegate's label, which its handle ends with.
type Label string

// Pattern is the form the server takes, which the document states.
func (Label) Pattern() string { return NamePattern }

// ThreadScope is a grant's thread list: paths, or "announce".
type ThreadScope []WorkPath

// Count is the entries the server takes, which the document states.
func (ThreadScope) Count() (lo, hi int) { return 0, MaxScope }

// AgentScope is a grant's agent list, by name.
type AgentScope []string

// Count is the entries the server takes, which the document states.
func (AgentScope) Count() (lo, hi int) { return 0, MaxScope }

// Identity is an identity as its own session sees it. It never carries a
// machine, environment or checkout value, only whether each is known.
type Identity struct {
	Expires          time.Time `json:"expires_at"`
	RegisteredAt     time.Time `json:"registered_at"`
	LastSeen         time.Time `json:"last_seen,omitzero"`
	DormantSince     time.Time `json:"dormant_since,omitzero"`
	Name             string    `json:"name"`
	Description      string    `json:"description"`
	State            string    `json:"state"`
	Host             string    `json:"host"`
	OS               string    `json:"os"`
	Arch             string    `json:"arch"`
	Provider         string    `json:"provider"`
	MachineKind      string    `json:"machine_kind,omitempty"`
	Notice           string    `json:"notice,omitempty"`
	Paths            []string  `json:"paths"`
	Follows          []string  `json:"follows"`
	TTLMS            int64     `json:"ttl_ms"`
	EnvironmentKnown bool      `json:"environment_known"`
	Ended            bool      `json:"ended,omitempty"`
	Threaded         bool      `json:"threaded"`
}

// RegisterRequest is POST /v1/register; Delegate is a delegate link to
// register from.
type RegisterRequest struct {
	Where       *Where    `json:"where"`
	Name        AgentName `json:"name,omitempty"`
	Description string    `json:"description"`
	Host        string    `json:"host,omitempty"`
	OS          string    `json:"os,omitempty"`
	Arch        string    `json:"arch,omitempty"`
	Proc        string    `json:"proc,omitempty"`
	Delegate    string    `json:"delegate,omitempty"`
	Paths       WorkPaths `json:"paths,omitempty"`
	TTLMS       int64     `json:"ttl_ms,omitempty"`
	TakeOver    bool      `json:"take_over,omitempty"`
}

// ReviveRequest is POST /v1/revive: this session's dormant identity, or a
// dormant one of this environment named by Name.
type ReviveRequest struct {
	Where *Where    `json:"where"`
	Name  AgentName `json:"name,omitempty"`
	Host  string    `json:"host,omitempty"`
	OS    string    `json:"os,omitempty"`
	Arch  string    `json:"arch,omitempty"`
	Proc  string    `json:"proc,omitempty"`
	TTLMS int64     `json:"ttl_ms"`
}

// Registered is a register's or a revive's identity. NoEnvironment is set
// when the session sent no environment id; Unread counts a revived
// identity's deliveries past its read cursor.
type Registered struct {
	NoEnvironment string   `json:"no_environment,omitempty"`
	Identity      Identity `json:"identity"`
	Unread        int      `json:"unread,omitempty"`
	Existing      bool     `json:"existing,omitempty"`
	Moved         bool     `json:"moved,omitempty"`
}

// MeQuery is GET /v1/me's query: turn=start opens the turn unless signal
// names a signal line already read; proc asks for the take-over hint.
type MeQuery struct {
	Turn   Turn   `json:"turn,omitempty"`
	Proc   string `json:"proc,omitempty"`
	Signal Seq    `json:"signal,omitempty"`
}

// Seq is a mailbox entry's seq; seqs start at 1.
type Seq uint64

// Range is the limits the server takes, which the document states.
func (Seq) Range() (lo, hi int64) { return 1, math.MaxInt64 }

// Me is GET /v1/me. State is live, dormant or none; a session with no
// identity gets State, the hint when one applies, and its status line.
type Me struct {
	Identity     *Identity     `json:"identity,omitempty"`
	Unread       *Counts       `json:"unread,omitempty"`
	Hint         *Hint         `json:"hint,omitempty"`
	State        string        `json:"state"`
	Wake         string        `json:"wake,omitempty"`
	Push         string        `json:"push,omitempty"`
	Version      string        `json:"version"`
	PathRoot     string        `json:"path_root"`
	Reservations []Reservation `json:"reservations,omitempty"`
	Delegates    []Delegate    `json:"delegates,omitempty"`
	Links        []Link        `json:"links,omitempty"`
	Online       bool          `json:"online"`
	SignalRead   bool          `json:"signal_read,omitempty"`
}

// Hint is the take-over hint: the identity a new session may go on as,
// and the command that does it, which only the agent runs.
type Hint struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Line  string `json:"line"`
}

// Reservation is a grant or queue entry; Relation is its holder's relation
// to the caller at Path.
type Reservation struct {
	Expires  time.Time `json:"expires_at,omitzero"`
	Since    time.Time `json:"since"`
	Path     string    `json:"path"`
	Reason   string    `json:"reason"`
	State    string    `json:"state"`
	Holder   string    `json:"holder"`
	Host     string    `json:"host"`
	Relation string    `json:"relation"`
	TTLMS    int64     `json:"ttl_ms"`
	ID       uint64    `json:"id"`
	// Place is a queued entry's place among the queue entries overlapping
	// it, from 1; a grant has none.
	Place int `json:"place,omitempty"`
}

// Delegate is one of the caller's live delegates.
type Delegate struct {
	Expires     time.Time `json:"expires_at"`
	LastSeen    time.Time `json:"last_seen,omitzero"`
	Handle      string    `json:"handle"`
	Description string    `json:"description"`
	Bound       bool      `json:"bound"`
}

// Link is one of the caller's unused delegate links.
type Link struct {
	Expires time.Time `json:"expires_at"`
	Handle  string    `json:"handle"`
}

// Counts is deliveries by kind.
type Counts struct {
	Direct      int `json:"direct"`
	Path        int `json:"path"`
	Announce    int `json:"announce"`
	Identity    int `json:"identity"`
	Reservation int `json:"reservation"`
	Receipts    int `json:"receipts"`
	Cards       int `json:"cards"`
	Copies      int `json:"copies"`
	QuietPath   int `json:"quiet_path"`
	Wake        int `json:"wake"`
	Total       int `json:"total"`
}

// PatchMeRequest is PATCH /v1/me: new fields, with Where when the paths
// change, or TTLMS and Where to renew the lease.
type PatchMeRequest struct {
	Where       *Where    `json:"where"`
	Name        NewName   `json:"name,omitempty"`
	Description string    `json:"description,omitempty"`
	Paths       WorkPaths `json:"paths,omitempty"`
	TTLMS       int64     `json:"ttl_ms,omitempty"`
}

// IdentityAnswer is the caller's identity after a change, with the
// change's notices.
type IdentityAnswer struct {
	Notices  []string `json:"notices"`
	Identity Identity `json:"identity"`
}

// Retired is DELETE /v1/me's answer.
type Retired struct {
	Retired bool `json:"retired"`
}

// AgentsQuery is GET /v1/agents' query; Here is an agent caller's alone.
type AgentsQuery struct {
	Path   WorkPath `json:"path,omitempty"`
	Repo   string   `json:"repo,omitempty"`
	Holds  WorkPath `json:"holds,omitempty"`
	Queued WorkPath `json:"queued,omitempty"`
	Q      string   `json:"q,omitempty"`
	Online Flag     `json:"online,omitempty"`
	Here   Flag     `json:"here,omitempty"`
	All    Flag     `json:"all,omitempty"`
	Page
}

// Agents is GET /v1/agents: the agents by name.
type Agents struct {
	List[Agent]
}

// Agent is one agent as any caller sees it, GET /v1/agents/{name} and one
// item of GET /v1/agents. It never carries a where value, a session id or
// a delegate's scope. A delegate read by its handle has no Delegates.
// Relation is its relation to an agent caller, unknown for the person; a
// dormant agent's Expires is when it is purged.
type Agent struct {
	Expires      time.Time          `json:"expires_at"`
	RegisteredAt time.Time          `json:"registered_at"`
	LastSeen     time.Time          `json:"last_seen,omitzero"`
	DormantSince time.Time          `json:"dormant_since,omitzero"`
	Name         string             `json:"name"`
	Description  string             `json:"description"`
	State        AgentState         `json:"state"`
	Host         string             `json:"host"`
	OS           string             `json:"os"`
	Arch         string             `json:"arch"`
	Provider     string             `json:"provider,omitempty"`
	Relation     string             `json:"relation"`
	Paths        []string           `json:"paths"`
	Follows      []string           `json:"follows"`
	Reservations []AgentReservation `json:"reservations"`
	Queued       []AgentQueued      `json:"queued"`
	Delegates    []AgentDelegate    `json:"delegates"`
	// Online marks a live agent holding a standing wait.
	Online bool `json:"online"`
}

// AgentReservation is a path an agent holds, with its queue's length.
type AgentReservation struct {
	Expires time.Time `json:"expires_at"`
	Path    string    `json:"path"`
	Queue   int       `json:"queue"`
}

// AgentQueued is a path an agent waits for, at its place in the queue.
type AgentQueued struct {
	Path  string `json:"path"`
	Place int    `json:"place"`
}

// AgentDelegate is one of an agent's live delegates.
type AgentDelegate struct {
	LastSeen    time.Time `json:"last_seen,omitzero"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Online      bool      `json:"online"`
}

// Version is GET /v1/version: the server's version and path root.
type Version struct {
	Version  string `json:"version"`
	PathRoot string `json:"path_root"`
}

// PostRequest is POST /v1/posts. Where, Identity, NotifyRead and ByMS are
// an agent caller's alone, which the person posting as @user is refused
// (agent_only). ByMS is how long a read receipt is asked within.
type PostRequest struct {
	Where      *Where          `json:"where,omitempty"`
	Identity   *IdentityFields `json:"identity,omitempty"`
	ByMS       *ByMS           `json:"by_ms,omitempty"`
	NotifyRead *NotifyRead     `json:"notify_read,omitempty"`
	Subject    string          `json:"subject"`
	Body       string          `json:"body"`
	To         PostTarget      `json:"to"`
}

// NotifyRead is a post's notify_read: NotifyReadAll asks a receipt of
// every recipient, a list of at least one name asks it of those named,
// each a RecipientPattern name. It refuses its own value with a
// *ValueError.
type NotifyRead struct {
	Names []string
	All   bool
}

// NotifyReadAll is the notify_read word for every recipient.
const NotifyReadAll = "all"

// ByMS is how long a read receipt is asked within; 0 asks none.
type ByMS int64

// Range is the limits the server takes, which the document states.
func (ByMS) Range() (lo, hi int64) { return 0, math.MaxInt64 }

// The forms of an identity name, of a new one, which NoChange keeps, and
// of a notify_read recipient: a name, or a delegate's handle, its
// parent's name and its label joined by /.
const (
	NamePattern      = "^" + nameForm + "$"
	NewNamePattern   = "^(" + NoChange + "|" + nameForm + ")$"
	RecipientPattern = "^" + nameForm + "(/" + nameForm + ")?$"
	nameForm         = "[a-z0-9][a-z0-9-]{1,47}"
)

var recipientPattern = regexp.MustCompile(RecipientPattern)

// MarshalJSON writes NotifyReadAll or the names.
func (n NotifyRead) MarshalJSON() ([]byte, error) {
	if n.All {
		return json.Marshal(NotifyReadAll)
	}
	if n.Names == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(n.Names)
}

// UnmarshalJSON reads NotifyReadAll or a list of at least one recipient,
// refusing every part that is neither; null leaves n as it is, as
// encoding/json's Unmarshaler convention asks.
func (n *NotifyRead) UnmarshalJSON(b []byte) error {
	if string(bytes.TrimSpace(b)) == "null" {
		return nil
	}
	var word string
	if json.Unmarshal(b, &word) == nil && word == NotifyReadAll {
		*n = NotifyRead{All: true}
		return nil
	}
	var elems []json.RawMessage
	if json.Unmarshal(b, &elems) != nil {
		return &ValueError{Parts: []ValuePart{{Code: FieldWrongType, Reason: `must be "all" or a list of recipient names`}}}
	}
	if len(elems) == 0 {
		return &ValueError{Parts: []ValuePart{{Code: FieldRequired, Reason: "must name at least one recipient"}}}
	}
	names := make([]string, len(elems))
	var refused []ValuePart
	for i, e := range elems {
		if json.Unmarshal(e, &names[i]) != nil || !recipientPattern.MatchString(names[i]) {
			refused = append(refused, ValuePart{At: strconv.Itoa(i), Code: FieldWrongType, Reason: "must be an identity name or a delegate handle"})
		}
	}
	if refused != nil {
		return &ValueError{Parts: refused}
	}
	*n = NotifyRead{Names: names}
	return nil
}

// IdentityFields are the identity block every post fills, each a new
// value or "no change"; a delegate's post fills only Description.
type IdentityFields struct {
	Name        NewName   `json:"name,omitempty"`
	Description string    `json:"description"`
	Paths       WorkPaths `json:"paths,omitempty"`
}

// Posted is a post the server stored; Identity is the posting agent's and
// Notices its advice, absent and empty for @user.
type Posted struct {
	Identity   *Identity  `json:"identity,omitempty"`
	Notices    []string   `json:"notices"`
	Recipients Recipients `json:"recipients"`
	Message    uint64     `json:"message"`
	Thread     uint64     `json:"thread"`
}

// Recipients counts a post's recipients; Woken and Quiet are set only for
// a path post whose opening @names matched an identity.
type Recipients struct {
	Woken           []string `json:"woken,omitempty"`
	Total           int      `json:"total"`
	SameEnvironment int      `json:"same_environment"`
	Other           int      `json:"other"`
	Quiet           int      `json:"quiet,omitempty"`
}

// PathQuery is a query naming one path.
type PathQuery struct {
	Path WorkPath `json:"path,omitempty"`
}

// ThreadsQuery is GET /v1/threads' query.
type ThreadsQuery struct {
	Path WorkPath `json:"path,omitempty"`
	Page
}

// Threads is GET /v1/threads: the live path threads under the path, by
// path.
type Threads struct {
	List[Thread]
}

// Thread is one live path thread.
type Thread struct {
	Expires time.Time `json:"expires_at"`
	Path    string    `json:"path"`
	ID      uint64    `json:"id"`
}

// Receipts is one message's read receipts.
type Receipts struct {
	PostedAt        time.Time `json:"posted_at"`
	Subject         string    `json:"subject"`
	Kind            string    `json:"kind"`
	Recipients      []Receipt `json:"recipients"`
	Message         uint64    `json:"message"`
	RegisteredSince int       `json:"registered_since,omitempty"`
}

// Receipt is one recipient's receipt.
type Receipt struct {
	ReadAt   time.Time `json:"read_at,omitzero"`
	Name     string    `json:"name"`
	Host     string    `json:"host"`
	Relation string    `json:"relation"`
	State    string    `json:"state"`
}

// HistoryQuery is GET /v1/history's query. From is @me or a name; the
// person must send it, naming the agent whose history is read, and With,
// LastRead and From=@me are an agent caller's alone.
type HistoryQuery struct {
	// Since is an RFC 3339 instant, the oldest entry's earliest time; when
	// absent, an agent caller reads the 24 hours before the first page, or
	// every entry with path or last_read=1, and the person every entry.
	Since *time.Time `json:"since,omitempty"`
	// Until is an RFC 3339 instant, the newest entry's latest time.
	Until    *time.Time `json:"until,omitempty"`
	Path     WorkPath   `json:"path,omitempty"`
	With     string     `json:"with,omitempty"`
	From     string     `json:"from,omitempty"`
	Grep     string     `json:"grep,omitempty"`
	Announce Flag       `json:"announce,omitempty"`
	Full     Flag       `json:"full,omitempty"`
	LastRead Flag       `json:"last_read,omitempty"`
	Page
	Thread ThreadID `json:"thread,omitempty"`
}

// ThreadID names a thread; ids start at 1.
type ThreadID uint64

// Range is the limits the server takes, which the document states.
func (ThreadID) Range() (lo, hi int64) { return 1, math.MaxInt64 }

// History is GET /v1/history: an agent caller's mailbox, or the posts the
// agent the person names sent or received, moving nothing; pages go back
// in time, each oldest first.
type History struct {
	List[Entry]
}

// Entry is one inbox or history entry. Subject, body, text and the paths
// are other agents' text, which the client labels as data. A history post
// carries its Conversation and FromKind, and Read where the caller may
// read its receipts.
type Entry struct {
	Conversation *ConversationThread `json:"conversation,omitempty"`
	Read         *ReadCount          `json:"read,omitempty"`
	PostedAt     time.Time           `json:"posted_at,omitzero"`
	Written      time.Time           `json:"written"`
	ReadAt       time.Time           `json:"read_at,omitzero"`
	Kind         string              `json:"kind"`
	Subject      string              `json:"subject,omitempty"`
	Body         string              `json:"body,omitempty"`
	Text         string              `json:"text,omitempty"`
	ThreadPath   string              `json:"thread_path,omitempty"`
	Matched      string              `json:"matched,omitempty"`
	From         string              `json:"from,omitempty"`
	Host         string              `json:"host,omitempty"`
	OS           string              `json:"os,omitempty"`
	Arch         string              `json:"arch,omitempty"`
	Relation     string              `json:"relation,omitempty"`
	Via          string              `json:"via,omitempty"`
	FromKind     SenderKind          `json:"from_kind,omitempty"`
	Seq          uint64              `json:"seq,omitempty"`
	Message      uint64              `json:"message,omitempty"`
	Thread       uint64              `json:"thread,omitempty"`
	Wake         bool                `json:"wake"`
	Truncated    bool                `json:"truncated,omitempty"`
}

// InboxQuery is GET /v1/inbox's query; WaitMS, up to MaxWaitMS, holds the
// read until wake mail arrives.
type InboxQuery struct {
	Page
	WaitMS InboxWaitMS `json:"wait_ms,omitempty"`
}

// Inbox is GET /v1/inbox: the unread entries oldest first, which it marks
// nothing read; Total counts the unread entries.
type Inbox struct {
	List[Entry]
	Unread Counts `json:"unread"`
}

// AckRequest marks read every entry up to Upto.
type AckRequest struct {
	Upto uint64 `json:"upto"`
}

// Acked is what an ack left unread.
type Acked struct {
	Left Counts `json:"left"`
	Read uint64 `json:"read"`
}

// ReserveRequest is POST /v1/reservations: a grant, or with Queue a queue
// entry when the path is taken.
type ReserveRequest struct {
	Path   WorkPath `json:"path"`
	Reason string   `json:"reason"`
	TTLMS  int64    `json:"ttl_ms"`
	Queue  bool     `json:"queue,omitempty"`
}

// Reserved is a new reservation; Behind is the grant a queue entry waits
// on.
type Reserved struct {
	Behind      *Reservation `json:"behind,omitempty"`
	Reservation Reservation  `json:"reservation"`
}

// ReservationsQuery is GET /v1/reservations' query: Path keeps the
// entries at, above or under it, Holder those of the live or dormant
// agent of that name.
type ReservationsQuery struct {
	Path   WorkPath `json:"path,omitempty"`
	Holder string   `json:"holder,omitempty"`
	Page
}

// Reservations is GET /v1/reservations: the grants and queue entries by
// id.
type Reservations struct {
	List[Reservation]
}

// Holding is one grant another agent holds over the queried paths; Queued
// is the caller's own oldest queue entry overlapping both the grant and a
// queried path, nil for none.
type Holding struct {
	Queued *Reservation `json:"queued,omitempty"`
	Held   Reservation  `json:"held"`
}

// Holders is GET /v1/holders: each grant another agent holds over any
// queried path, once, in grant id order.
type Holders struct {
	Holders []Holding `json:"holders"`
}

// ReservationParams names a reservation.
type ReservationParams struct {
	ID ReservationID `json:"id"`
}

// ReservationID names a reservation; ids start at 1.
type ReservationID uint64

// Range is the limits the server takes, which the document states.
func (ReservationID) Range() (lo, hi int64) { return 1, math.MaxInt64 }

// RenewRequest renews a reservation.
type RenewRequest struct {
	TTLMS int64 `json:"ttl_ms"`
}

// ReservationAnswer is a reservation after a renewal or a release.
type ReservationAnswer struct {
	Reservation Reservation `json:"reservation"`
}

// GrantRequest is POST /v1/delegates: a single-use link a subagent
// registers with, scoped by the allow and deny lists.
type GrantRequest struct {
	Label        Label       `json:"label"`
	AllowThreads ThreadScope `json:"allow_threads,omitempty"`
	AllowAgents  AgentScope  `json:"allow_agents,omitempty"`
	DenyThreads  ThreadScope `json:"deny_threads,omitempty"`
	DenyAgents   AgentScope  `json:"deny_agents,omitempty"`
	TTLMS        int64       `json:"ttl_ms"`
}

// Granted is a new delegate link.
type Granted struct {
	Expires time.Time `json:"expires_at"`
	Link    string    `json:"link"`
	Handle  string    `json:"handle"`
}

// DelegateParams names a delegate by its label.
type DelegateParams struct {
	Label Label `json:"label"`
}

// Revoked is the delegates a revoke ended, and whether it revoked an
// unused link.
type Revoked struct {
	Ended []string `json:"ended"`
	Link  bool     `json:"link"`
}

// LifecycleRequest is a hook's report: Event is session_end, subagent_stop
// or turn_end, AgentID set when it came from inside a subagent.
type LifecycleRequest struct {
	Event   string `json:"event"`
	AgentID string `json:"agent_id,omitempty"`
}

// Lifecycle is the event a lifecycle report recorded.
type Lifecycle struct {
	Event string `json:"event"`
}

// HoldRequest is the stop hook's hold; For is "stop", and Last says the
// host runs no second stop hook this turn.
type HoldRequest struct {
	For  string `json:"for"`
	Last bool   `json:"last,omitempty"`
}

// Held is a stop hold's answer. Counts are the deliveries past read and
// Shown the shown cursor as it stood; Block holds the turn for the wake
// mail counted; Down is set once per down episode.
type Held struct {
	Wake   string `json:"wake"`
	Counts Counts `json:"counts"`
	Shown  uint64 `json:"shown"`
	Block  bool   `json:"block"`
	Down   bool   `json:"down"`
}

// WaitRequest is a standing wait of up to MaxWaitMS.
type WaitRequest struct {
	WaitMS StandingWaitMS `json:"wait_ms"`
}

// MaxWaitMS bounds a held wait.
const MaxWaitMS = 55_000

// InboxWaitMS is how long an inbox read holds for wake mail; 0 holds
// nothing.
type InboxWaitMS int64

// Range is the limits the server takes, which the document states.
func (InboxWaitMS) Range() (lo, hi int64) { return 0, MaxWaitMS }

// StandingWaitMS is how long a standing wait holds.
type StandingWaitMS int64

// Range is the limits the server takes, which the document states.
func (StandingWaitMS) Range() (lo, hi int64) { return 1, MaxWaitMS }

// Nudge is a nudge as a standing wait returns it: the signal line's seq,
// the wake deliveries past read, and which send it is, 1 to 4.
type Nudge struct {
	Seq     uint64 `json:"seq"`
	Count   int    `json:"count"`
	Attempt int    `json:"attempt"`
}
