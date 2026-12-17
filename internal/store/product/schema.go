package product

import (
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Every namespace and table of the product file is declared in this file,
// and nowhere else: a prefix byte is the table's for the file's life, so a
// retired table's byte is never given to another.
var (
	schema = bolttable.Must(bolttable.NewSchema("grelot"))

	// install holds the installation's own records, which no screen shows.
	// It is durable: no clear and no message reset touches it.
	install = bolttable.Must(schema.Namespace("install", bolttable.NamespaceOptions{ID: "install"}))

	metaCodec = bolttable.JSON[fileMeta](bolttable.JSONOptions{Revision: "1"})
	meta      = bolttable.Must(bolttable.DefineTable(install, 0x01, "meta", bolttable.StringKey{}, metaCodec, bolttable.TableOptions{ID: "install.meta"}))

	// coordination holds who is here and what they say. Its owner ruled
	// its rows disposable (grelot's messages are ephemeral, kept 72 hours),
	// so a format change clears a table with its clear group instead of
	// migrating it.
	coordination = bolttable.Must(schema.Namespace("grelot", bolttable.NamespaceOptions{ID: "grelot", Clearable: true}))

	identityCodec  = bolttable.JSON[identityRow](bolttable.JSONOptions{Revision: "1"})
	tombstoneCodec = bolttable.JSON[tombstoneRow](bolttable.JSONOptions{Revision: "1"})
	nameCodec      = bolttable.JSON[nameRow](bolttable.JSONOptions{Revision: "1"})
	linkCodec      = bolttable.JSON[linkRow](bolttable.JSONOptions{Revision: "1"})
	holdCodec      = bolttable.JSON[reservationRow](bolttable.JSONOptions{Revision: "1"})
	releasedCodec  = bolttable.JSON[releasedRow](bolttable.JSONOptions{Revision: "1"})
	subCodec       = bolttable.JSON[subscriptionRow](bolttable.JSONOptions{Revision: "1"})
	hintCodec      = bolttable.JSON[hintRow](bolttable.JSONOptions{Revision: "1"})

	threadCodec   = bolttable.JSON[threadRow](bolttable.JSONOptions{Revision: "1"})
	postCodec     = bolttable.JSON[postRow](bolttable.JSONOptions{Revision: "2"})
	deliveryCodec = bolttable.JSON[deliveryRow](bolttable.JSONOptions{Revision: "1"})
	watchCodec    = bolttable.JSON[watchRow](bolttable.JSONOptions{Revision: "1"})
	noticeCodec   = bolttable.JSON[noticeRow](bolttable.JSONOptions{Revision: "1"})
	ackCodec      = bolttable.JSON[ackRow](bolttable.JSONOptions{Revision: "2"})

	deliveryKeys = bolttable.OrderedKey(bolttable.OrderedKeyOptions{Format: "dev.cplieger.grelot.deliveries", Revision: "1"}, appendDeliveryKey, parseDeliveryKey)
	watchKeys    = bolttable.OrderedKey(bolttable.OrderedKeyOptions{Format: "dev.cplieger.grelot.receipt_watches", Revision: "1"}, appendMsgKey, parseMsgKey)
	noticeKeys   = bolttable.OrderedKey(bolttable.OrderedKeyOptions{Format: "dev.cplieger.grelot.removal_notices", Revision: "1"}, appendNoticeKey, parseNoticeKey)

	subKeys  = bolttable.OrderedKey(bolttable.OrderedKeyOptions{Format: "dev.cplieger.grelot.subscriptions", Revision: "1"}, appendSubKey, parseSubKey)
	hintKeys = bolttable.OrderedKey(bolttable.OrderedKeyOptions{Format: "dev.cplieger.grelot.follow_hints", Revision: "1"}, appendHintKey, parseHintKey)

	// The identities group: every table naming an identity id that a
	// clear of the identities would leave dangling.
	identities = bolttable.Must(bolttable.DefineTable(coordination, 0x10, "identities", bolttable.Int64Key{}, identityCodec, bolttable.TableOptions{ID: "grelot.identities", ClearGroup: identityGroup}))
	retired    = bolttable.Must(bolttable.DefineTable(coordination, 0x11, "retired", bolttable.Int64Key{}, tombstoneCodec, bolttable.TableOptions{ID: "grelot.retired", ClearGroup: identityGroup}))
	names      = bolttable.Must(bolttable.DefineTable(coordination, 0x12, "names", bolttable.StringKey{}, nameCodec, bolttable.TableOptions{ID: "grelot.names", ClearGroup: identityGroup}))
	links      = bolttable.Must(bolttable.DefineTable(coordination, 0x13, "links", bolttable.BytesKey{}, linkCodec, bolttable.TableOptions{ID: "grelot.links", ClearGroup: identityGroup}))
	// A reservation and the released row that replaces it share an id and
	// name their holder by id, so both clear with the identities.
	reservations = bolttable.Must(bolttable.DefineTable(coordination, 0x14, "reservations", bolttable.Int64Key{}, holdCodec, bolttable.TableOptions{ID: "grelot.reservations", ClearGroup: identityGroup}))
	released     = bolttable.Must(bolttable.DefineTable(coordination, 0x15, "released", bolttable.Int64Key{}, releasedCodec, bolttable.TableOptions{ID: "grelot.released", ClearGroup: identityGroup}))

	// subscriptions is every routing row. A clear of it alone is repaired
	// by rebuilding the owner and hold rows from tasks and reservations.
	subscriptions = bolttable.Must(bolttable.DefineTable(coordination, 0x16, "subscriptions", subKeys, subCodec, bolttable.TableOptions{ID: "grelot.subscriptions", ClearGroup: "grelot.subscriptions"}))
	// followHints clears on its own: a clear only shows each hint once more.
	followHints = bolttable.Must(bolttable.DefineTable(coordination, 0x17, "follow_hints", hintKeys, hintCodec, bolttable.TableOptions{ID: "grelot.follow_hints"}))

	// The message group: threads, the posts and announcements in them and
	// the rows naming a message, which a clear of one would leave dangling.
	threads        = bolttable.Must(bolttable.DefineTable(coordination, 0x18, "threads", bolttable.Int64Key{}, threadCodec, bolttable.TableOptions{ID: "grelot.threads", ClearGroup: messageGroup}))
	posts          = bolttable.Must(bolttable.DefineTable(coordination, 0x19, "posts", bolttable.Int64Key{}, postCodec, bolttable.TableOptions{ID: "grelot.posts", ClearGroup: messageGroup}))
	announcements  = bolttable.Must(bolttable.DefineTable(coordination, 0x1a, "announcements", bolttable.Int64Key{}, postCodec, bolttable.TableOptions{ID: "grelot.announcements", ClearGroup: messageGroup}))
	deliveries     = bolttable.Must(bolttable.DefineTable(coordination, 0x1b, "deliveries", deliveryKeys, deliveryCodec, bolttable.TableOptions{ID: "grelot.deliveries", ClearGroup: messageGroup}))
	receiptWatches = bolttable.Must(bolttable.DefineTable(coordination, 0x1c, "receipt_watches", watchKeys, watchCodec, bolttable.TableOptions{ID: "grelot.receipt_watches", ClearGroup: messageGroup}))
	removalNotices = bolttable.Must(bolttable.DefineTable(coordination, 0x1d, "removal_notices", noticeKeys, noticeCodec, bolttable.TableOptions{ID: "grelot.removal_notices", ClearGroup: messageGroup}))
	// acks is each identity's newest ack: a message reset clears its last
	// read with the deliveries it marked.
	acks = bolttable.Must(bolttable.DefineTable(coordination, 0x1e, "acks", bolttable.Int64Key{}, ackCodec, bolttable.TableOptions{ID: "grelot.acks", ClearGroup: messageGroup}))

	bySession     = bolttable.Must(bolttable.DefineIndex(identities, "by_session", bolttable.IndexOptions{Unique: true, Revision: "1"}, sessionEntries))
	byCurrentTask = bolttable.Must(bolttable.DefineIndex(identities, "by_current_task", bolttable.IndexOptions{Unique: true, Revision: "1"}, currentTaskEntries))

	holdsByPath     = bolttable.Must(bolttable.DefineIndex(reservations, "by_path", bolttable.IndexOptions{Revision: "1"}, holdPathEntries))
	holdsByHolder   = bolttable.Must(bolttable.DefineIndex(reservations, "by_holder", bolttable.IndexOptions{Revision: "1"}, holderEntries))
	releasedByPath  = bolttable.Must(bolttable.DefineIndex(released, "by_path", bolttable.IndexOptions{Revision: "1"}, releasedPathEntries))
	subscriptionsOf = bolttable.Must(bolttable.DefineIndex(subscriptions, "by_who", bolttable.IndexOptions{Revision: "1"}, subscriberEntries))

	threadsByPlace     = bolttable.Must(bolttable.DefineIndex(threads, "by_place", bolttable.IndexOptions{Unique: true, Revision: "1"}, placeEntries))
	postsByThread      = bolttable.Must(bolttable.DefineIndex(posts, "by_thread", bolttable.IndexOptions{Unique: true, Revision: "1"}, postThreadEntries))
	postsByAbout       = bolttable.Must(bolttable.DefineIndex(posts, "by_about", bolttable.IndexOptions{Unique: true, Revision: "1"}, aboutEntries))
	ballotsByVoter     = bolttable.Must(bolttable.DefineIndex(posts, "ballots", bolttable.IndexOptions{Unique: true, Revision: "1"}, ballotEntries))
	pollsByTask        = bolttable.Must(bolttable.DefineIndex(posts, "polls_by_task", bolttable.IndexOptions{Unique: true, Revision: "1"}, pollTaskEntries))
	announcedByThread  = bolttable.Must(bolttable.DefineIndex(announcements, "by_thread", bolttable.IndexOptions{Unique: true, Revision: "1"}, postThreadEntries))
	deliveriesByReader = bolttable.Must(bolttable.DefineIndex(deliveries, "by_reader", bolttable.IndexOptions{Unique: true, Revision: "1"}, readerEntries))
	postsByOpens       = bolttable.Must(bolttable.DefineIndex(posts, "by_opens", bolttable.IndexOptions{Unique: true, Revision: "1"}, opensEntries))

	// pollsByClose orders each standing poll by its close, for the sweep
	// that writes poll_closed. It is declared before its reader: a unique
	// index added to a stored file later forces a clear.
	//deadset:ignore DS1002 -- read by the poll close sweep; a unique index added to a stored file later forces a clear
	pollsByClose = bolttable.Must(bolttable.DefineIndex(posts, "polls_by_close", bolttable.IndexOptions{Unique: true, Revision: "1"}, closeEntries))

	// work holds the tasks agents coordinate on. It is durable: no clear
	// and no message reset touches it.
	work = bolttable.Must(schema.Namespace("work", bolttable.NamespaceOptions{ID: "work"}))

	taskCodec = bolttable.JSON[taskRow](bolttable.JSONOptions{Revision: "1"})
	tasks     = bolttable.Must(bolttable.DefineTable(work, 0x20, "tasks", bolttable.Int64Key{}, taskCodec, bolttable.TableOptions{ID: "work.tasks"}))

	tasksNeededBy   = bolttable.Must(bolttable.DefineIndex(tasks, "needed_by", bolttable.IndexOptions{Revision: "1"}, neededByEntries))
	tasksByOwner    = bolttable.Must(bolttable.DefineIndex(tasks, "by_owner", bolttable.IndexOptions{Revision: "1"}, taskOwnerEntries))
	readyByAge      = bolttable.Must(bolttable.DefineIndex(tasks, "ready_by_age", bolttable.IndexOptions{Unique: true, Revision: "1"}, readyEntries))
	draftsByRevisit = bolttable.Must(bolttable.DefineIndex(tasks, "drafts_by_revisit", bolttable.IndexOptions{Unique: true, Revision: "1"}, revisitEntries))
	tasksByProject  = bolttable.Must(bolttable.DefineIndex(tasks, "by_project", bolttable.IndexOptions{Revision: "1"}, countedEntries))

	projectCodec = bolttable.JSON[projectRow](bolttable.JSONOptions{Revision: "1"})
	projects     = bolttable.Must(bolttable.DefineTable(work, 0x21, "projects", bolttable.Int64Key{}, projectCodec, bolttable.TableOptions{ID: "work.projects"}))
)

const (
	identityGroup = "grelot.identities"
	messageGroup  = "grelot.messages"
)

// metaFile is the meta row holding the file's FileID.
const metaFile = "file"

// fileMeta is the file's FileID, a random 128-bit text Create writes once,
// so a new file, a reset or a restore has a new one.
type fileMeta struct {
	ID string `json:"id"`
}

// identityRow is a live or dormant identity: live while LeaseEnd is ahead
// of the operation's instant, and always for @user, whose LeaseEnd is
// zero. Session and KeyID are the pair by_session admits a key's call
// through; Session is empty once another identity took the pair. Old
// lists the names its old-name entries hold.
type identityRow struct {
	Created     time.Time      `json:"created"`
	LeaseEnd    time.Time      `json:"lease_end,omitzero"`
	Where       *whereRow      `json:"where,omitempty"`
	Name        ids.Name       `json:"name"`
	Description string         `json:"description,omitempty"`
	KeyID       string         `json:"key_id,omitempty"`
	Session     string         `json:"session,omitempty"`
	Provider    string         `json:"provider,omitempty"`
	Label       string         `json:"label,omitempty"`
	Paths       []ids.WorkPath `json:"paths,omitempty"`
	Old         []ids.Name     `json:"old,omitempty"`
	Generation  int64          `json:"generation"`
	Binding     uint64         `json:"binding"`
	Parent      int64          `json:"parent,omitempty"`
	CurrentTask int64          `json:"current_task,omitempty"`
	Ended       bool           `json:"ended,omitempty"`
}

// whereRow is where a session runs, as keyed hashes.
type whereRow struct {
	Machine     string        `json:"machine,omitempty"`
	Environment string        `json:"environment,omitempty"`
	Checkouts   []checkoutRow `json:"checkouts,omitempty"`
}

type checkoutRow struct {
	Repo   ids.WorkPath `json:"repo"`
	ID     string       `json:"id,omitempty"`
	Remote string       `json:"remote,omitempty"`
}

// tombstoneRow is a retired identity: its final name, kept so history
// still renders it, and since when.
type tombstoneRow struct {
	Retired time.Time `json:"retired"`
	Name    ids.Name  `json:"name"`
}

// nameRow is what holds a name: its identity and how.
type nameRow struct {
	Holder string `json:"holder"`
	ID     int64  `json:"id"`
}

// The name holders: a live or dormant identity's name, an old-name
// window, and a tombstone's final name.
const (
	holderCurrent = "current"
	holderOld     = "old"
	holderRetired = "retired"
)

// linkRow is an unspent delegate link under its SHA-256: the parent that
// minted it, its label and the instant it stops being spendable.
type linkRow struct {
	Expires time.Time `json:"expires"`
	Label   string    `json:"label"`
	Parent  int64     `json:"parent"`
}

func sessionEntries(_ int64, v *identityRow) ([]bolttable.Entry, error) {
	if v.Session == "" {
		return nil, nil
	}
	return []bolttable.Entry{{Key: sessionKey(v.KeyID, v.Session)}}, nil
}

func sessionKey(keyID, session string) []byte {
	return ordkey.AppendString(ordkey.AppendString(nil, keyID), session)
}

func currentTaskEntries(_ int64, v *identityRow) ([]bolttable.Entry, error) {
	if v.CurrentTask == 0 {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(nil, v.CurrentTask)}}, nil
}

// reservationRow is a held reservation: its holder works on Path until
// Expires, for Reason and, when Task is set, for that task.
type reservationRow struct {
	Expires time.Time    `json:"expires"`
	Path    ids.WorkPath `json:"path"`
	Reason  string       `json:"reason"`
	Holder  int64        `json:"holder"`
	Task    int64        `json:"task,omitempty"`
}

// releasedRow is a freed reservation under the id it was held by: who
// last held Path, since when and why it is free.
type releasedRow struct {
	FreedSince time.Time         `json:"freed_since"`
	Path       ids.WorkPath      `json:"path"`
	Reason     store.FreedReason `json:"freed_reason"`
	LastHolder int64             `json:"last_holder"`
	Task       int64             `json:"task,omitempty"`
}

// subKey is a subscription's key: its target first, so a post's audience
// reads each target it matches as one prefix, then who and why.
type subKey struct {
	Target rule.Target
	Reason rule.Reason
	Who    int64
}

// subscriptionRow is a subscription's wake level, empty on a task or post
// target.
type subscriptionRow struct {
	Level rule.Level `json:"level,omitempty"`
}

// hintKey is a follow hint shown to Who in the thread Thread.
type hintKey struct {
	Who    int64
	Thread int64
}

// hintRow is a follow hint, which the key alone says.
type hintRow struct{}

func appendTarget(dst []byte, t rule.Target) []byte {
	return ordkey.AppendString(ordkey.AppendString(dst, string(t.Kind)), t.Key)
}

func appendSubKey(dst []byte, k subKey) []byte {
	return ordkey.AppendString(ordkey.AppendInt64(appendTarget(dst, k.Target), k.Who), string(k.Reason))
}

func parseSubKey(r *ordkey.Reader) (subKey, error) {
	kind, err := r.ReadString()
	if err != nil {
		return subKey{}, err
	}
	key, err := r.ReadString()
	if err != nil {
		return subKey{}, err
	}
	who, err := r.ReadInt64()
	if err != nil {
		return subKey{}, err
	}
	reason, err := r.ReadString()
	return subKey{Target: rule.Target{Kind: rule.TargetKind(kind), Key: key}, Who: who, Reason: rule.Reason(reason)}, err
}

func appendHintKey(dst []byte, k hintKey) []byte {
	return ordkey.AppendInt64(ordkey.AppendInt64(dst, k.Who), k.Thread)
}

func parseHintKey(r *ordkey.Reader) (hintKey, error) {
	who, err := r.ReadInt64()
	if err != nil {
		return hintKey{}, err
	}
	thread, err := r.ReadInt64()
	return hintKey{Who: who, Thread: thread}, err
}

// The path indexes key a row by its path's own bytes, so a path's
// descendants are the prefix path+"/".
func holdPathEntries(_ int64, v *reservationRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: []byte(v.Path)}}, nil
}

func releasedPathEntries(_ int64, v *releasedRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: []byte(v.Path)}}, nil
}

func holderEntries(_ int64, v *reservationRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: ordkey.AppendInt64(nil, v.Holder)}}, nil
}

func subscriberEntries(k subKey, _ *subscriptionRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: ordkey.AppendInt64(nil, k.Who)}}, nil
}

// threadRow is a thread: one per path, one per pair of a direct thread's
// parties (A the lower id), one announce thread.
type threadRow struct {
	Created time.Time       `json:"created"`
	Kind    rule.ThreadKind `json:"kind"`
	Path    ids.WorkPath    `json:"path,omitempty"`
	A       int64           `json:"a,omitempty"`
	B       int64           `json:"b,omitempty"`
}

// placeEntries keys a thread by where it is, so a post finds its thread.
func placeEntries(_ int64, v *threadRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: placeKey(v)}}, nil
}

func placeKey(v *threadRow) []byte {
	k := ordkey.AppendString(nil, string(v.Kind))
	switch v.Kind {
	case rule.ThreadPath:
		k = ordkey.AppendString(k, string(v.Path))
	case rule.ThreadDirect:
		k = ordkey.AppendInt64(ordkey.AppendInt64(k, v.A), v.B)
	case rule.ThreadAnnounce, rule.ThreadCards:
	}
	return k
}

// postRow is a post or an announcement. At is its posting instant and Seq
// its place in its readers' delivery order; Kind, Path and Direct copy its
// thread's place. A comment names its root by About and Root, a ballot its
// Choice. Sender is 0 on a server post, which names its actor in Actor and
// carries Task, Opens, To, Reason, Count and Counts; Parent is a posting
// delegate's parent. ReplacedAt dates the latest replace and ReplacedStamp
// is its commit stamp (replaceIn owns the rule); Removal makes it a
// tombstone.
type postRow struct {
	At            time.Time         `json:"at"`
	ReplacedAt    time.Time         `json:"replaced_at,omitzero"`
	ReplacedStamp time.Time         `json:"replaced_stamp,omitzero"`
	Poll          *pollRow          `json:"poll,omitempty"`
	Removal       *removalRow       `json:"removal,omitempty"`
	Counts        []countRow        `json:"counts,omitempty"`
	Subject       string            `json:"subject,omitempty"`
	Body          string            `json:"body,omitempty"`
	Choice        string            `json:"choice,omitempty"`
	Wake          rule.Wake         `json:"wake"`
	About         rule.AboutKind    `json:"about"`
	Status        rule.Status       `json:"status,omitempty"`
	Reason        store.FreedReason `json:"reason,omitempty"`
	Kind          rule.ThreadKind   `json:"kind"`
	Path          ids.WorkPath      `json:"path,omitempty"`
	Opens         []int64           `json:"opens,omitempty"`
	Thread        int64             `json:"thread"`
	Root          int64             `json:"root,omitempty"`
	Direct        int64             `json:"direct,omitempty"`
	Sender        int64             `json:"sender,omitempty"`
	Parent        int64             `json:"parent,omitempty"`
	Actor         int64             `json:"actor,omitempty"`
	To            int64             `json:"to,omitempty"`
	Task          int64             `json:"task,omitempty"`
	Count         int               `json:"count,omitempty"`
	Seq           uint64            `json:"seq"`
	SecretWarned  bool              `json:"secret_warned,omitempty"`
}

// pollRow is a poll: its option keys in declared order, its close, the
// live ballot count that wakes its author (0 for none), the task it is
// about (0 for none) and whether that count's wake was written.
type pollRow struct {
	ClosesAt    time.Time `json:"closes_at"`
	Options     []string  `json:"options"`
	BallotCount int       `json:"ballot_count,omitempty"`
	Task        int64     `json:"task,omitempty"`
	Reached     bool      `json:"reached,omitempty"`
}

// removalRow is a tombstone's record.
type removalRow struct {
	At   time.Time         `json:"at"`
	Kind store.RemovalKind `json:"kind"`
	By   int64             `json:"by"`
}

// countRow is one option's live ballot count in a poll post's fact.
type countRow struct {
	Option string `json:"option"`
	Count  int    `json:"count"`
}

func postThreadEntries(_ int64, v *postRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: ordkey.AppendUint64(ordkey.AppendInt64(nil, v.Thread), v.Seq)}}, nil
}

// aboutEntries keys each comment by its root and its seq, so a root's
// comments are one prefix in posting order.
func aboutEntries(_ int64, v *postRow) ([]bolttable.Entry, error) {
	if v.About == rule.AboutNone {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendUint64(aboutPrefix(v.About, v.Root), v.Seq)}}, nil
}

func aboutPrefix(kind rule.AboutKind, root int64) []byte {
	return ordkey.AppendInt64(ordkey.AppendString(nil, string(kind)), root)
}

// ballotEntries keys each live ballot by its poll and voter, so a voter
// holds one live ballot per poll.
func ballotEntries(_ int64, v *postRow) ([]bolttable.Entry, error) {
	if v.About != rule.AboutPoll || v.Status != "" || v.Removal != nil {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ballotKey(v.Root, v.Sender)}}, nil
}

func ballotKey(poll, voter int64) []byte {
	return ordkey.AppendInt64(ordkey.AppendInt64(nil, poll), voter)
}

// closeEntries keys each standing poll by its close, the order the
// sweep reads.
func closeEntries(id int64, v *postRow) ([]bolttable.Entry, error) {
	if v.Poll == nil || v.Removal != nil {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(ordkey.AppendTime(nil, v.Poll.ClosesAt), id)}}, nil
}

// pollTaskEntries keys each standing poll linked to a task by the task
// and the poll's seq.
func pollTaskEntries(_ int64, v *postRow) ([]bolttable.Entry, error) {
	if v.Poll == nil || v.Poll.Task == 0 || v.Removal != nil {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendUint64(ordkey.AppendInt64(nil, v.Poll.Task), v.Seq)}}, nil
}

// The message tables, as a delivery's and a watch's key name them.
const (
	tablePosts         = "post"
	tableAnnouncements = "announcement"
)

// msgKey names one message: its table and its id there.
type msgKey struct {
	Table string
	ID    int64
}

// deliveryKey is one recipient's delivery of a message, led by the
// message, so a message's deliveries are one prefix.
type deliveryKey struct {
	msgKey
	Who int64
}

// deliveryRow is a delivery: unread while Read is zero. Via is the
// delegate a parent's copy is for; a copy never wakes. ReplacedAt is set
// when a replace made it unread again, or its reader saw the earlier text.
type deliveryRow struct {
	Read       time.Time `json:"read,omitzero"`
	ReplacedAt time.Time `json:"replaced_at,omitzero"`
	Seq        uint64    `json:"seq"`
	Thread     int64     `json:"thread"`
	Via        int64     `json:"via,omitempty"`
	Woken      bool      `json:"woken,omitempty"`
}

// watchRow is a post's read-receipt watch: Sender asked Who to read it
// by By.
type watchRow struct {
	By     time.Time `json:"by"`
	Who    []int64   `json:"who"`
	Sender int64     `json:"sender"`
}

func appendMsgKey(dst []byte, k msgKey) []byte {
	return ordkey.AppendInt64(ordkey.AppendString(dst, k.Table), k.ID)
}

func parseMsgKey(r *ordkey.Reader) (msgKey, error) {
	table, err := r.ReadString()
	if err != nil {
		return msgKey{}, err
	}
	id, err := r.ReadInt64()
	return msgKey{Table: table, ID: id}, err
}

func appendDeliveryKey(dst []byte, k deliveryKey) []byte {
	return ordkey.AppendInt64(appendMsgKey(dst, k.msgKey), k.Who)
}

func parseDeliveryKey(r *ordkey.Reader) (deliveryKey, error) {
	m, err := parseMsgKey(r)
	if err != nil {
		return deliveryKey{}, err
	}
	who, err := r.ReadInt64()
	return deliveryKey{msgKey: m, Who: who}, err
}

// readerEntries orders each reader's deliveries by seq.
func readerEntries(k deliveryKey, v *deliveryRow) ([]bolttable.Entry, error) {
	return []bolttable.Entry{{Key: readerKey(k.Who, v.Seq)}}, nil
}

func readerKey(who int64, seq uint64) []byte {
	return ordkey.AppendUint64(ordkey.AppendInt64(nil, who), seq)
}

// noticeKey is one removal notice of Who, its id from the notices' own
// sequence, so an ack deletes a reader's notices up to one id.
type noticeKey struct {
	Who int64
	ID  int64
}

// noticeRow tells its reader that a message it had read, or a whole
// thread, was removed: Table and Message name the message, both empty on
// a thread's notice.
type noticeRow struct {
	At      time.Time         `json:"at"`
	Kind    store.RemovalKind `json:"kind"`
	Table   string            `json:"table,omitempty"`
	Message int64             `json:"message,omitempty"`
	Poll    bool              `json:"poll,omitempty"`
	Thread  int64             `json:"thread"`
	By      int64             `json:"by"`
}

func appendNoticeKey(dst []byte, k noticeKey) []byte {
	return ordkey.AppendInt64(ordkey.AppendInt64(dst, k.Who), k.ID)
}

func parseNoticeKey(r *ordkey.Reader) (noticeKey, error) {
	who, err := r.ReadInt64()
	if err != nil {
		return noticeKey{}, err
	}
	id, err := r.ReadInt64()
	return noticeKey{Who: who, ID: id}, err
}

// ackRow is an identity's newest ack: when it was made, the page it
// acked as that page's token named it, and the commit stamp head of the
// read that served the page.
type ackRow struct {
	At      time.Time `json:"at"`
	Head    time.Time `json:"head"`
	Lo      uint64    `json:"lo,omitempty"`
	Hi      uint64    `json:"hi,omitempty"`
	Notices int64     `json:"notices,omitempty"`
}

// opensEntries keys an opening post by the task it opens, so a task's
// read finds the post while it lives.
func opensEntries(_ int64, v *postRow) ([]bolttable.Entry, error) {
	out := make([]bolttable.Entry, len(v.Opens))
	for i, t := range v.Opens {
		out[i] = bolttable.Entry{Key: ordkey.AppendInt64(nil, t)}
	}
	return out, nil
}

// taskRow is a task's durable record. Needs is the forward edge list,
// needed_by its reverse. Owner is 0 for none and always on a draft.
// Closed is set once, on done or dropped; ReadySince on each move into
// ready, cleared on leaving it. Exempt is set on a closed task while an
// open task or draft needs it. Project is the project it names, Counted
// the one it counts in, rewritten by every task save and every project
// write that moves paths. Rev is the logical revision its tag carries.
type taskRow struct {
	Created           time.Time         `json:"created"`
	Updated           time.Time         `json:"updated"`
	Closed            time.Time         `json:"closed,omitzero"`
	ReadySince        time.Time         `json:"ready_since,omitzero"`
	Revisit           time.Time         `json:"revisit,omitzero"`
	UnownedSince      time.Time         `json:"unowned_since,omitzero"`
	State             rule.State        `json:"state"`
	UnownedReason     store.FreedReason `json:"unowned_reason,omitempty"`
	Path              ids.WorkPath      `json:"path"`
	Title             string            `json:"title"`
	Body              string            `json:"body,omitempty"`
	Note              string            `json:"note,omitempty"`
	Refs              []string          `json:"refs,omitempty"`
	Needs             []int64           `json:"needs,omitempty"`
	Rev               uint64            `json:"rev"`
	Creator           int64             `json:"creator"`
	Owner             int64             `json:"owner,omitempty"`
	LastOwner         int64             `json:"last_owner,omitempty"`
	Project           int64             `json:"project,omitempty"`
	Counted           int64             `json:"counted,omitempty"`
	NeedsDone         bool              `json:"needs_done"`
	Exempt            bool              `json:"exempt,omitempty"`
	SecretWarnedTitle bool              `json:"secret_warned_title,omitempty"`
	SecretWarnedBody  bool              `json:"secret_warned_body,omitempty"`
}

// neededByEntries keys a task under each task it needs, so a task's
// dependants are one prefix.
func neededByEntries(_ int64, v *taskRow) ([]bolttable.Entry, error) {
	out := make([]bolttable.Entry, len(v.Needs))
	for i, n := range v.Needs {
		out[i] = bolttable.Entry{Key: ordkey.AppendInt64(nil, n)}
	}
	return out, nil
}

func taskOwnerEntries(_ int64, v *taskRow) ([]bolttable.Entry, error) {
	if v.Owner == 0 {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(nil, v.Owner)}}, nil
}

// countedEntries keys a task by the project it counts in, none for no
// project.
func countedEntries(_ int64, v *taskRow) ([]bolttable.Entry, error) {
	if v.Counted == 0 {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(nil, v.Counted)}}, nil
}

// readyEntries orders the ready tasks by when they became ready, then
// id: the order take-next offers them in.
func readyEntries(id int64, v *taskRow) ([]bolttable.Entry, error) {
	if v.ReadySince.IsZero() {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(ordkey.AppendTime(nil, v.ReadySince), id)}}, nil
}

// revisitEntries orders the drafts with a revisit by it, then id.
func revisitEntries(id int64, v *taskRow) ([]bolttable.Entry, error) {
	if v.State != rule.Draft || v.Revisit.IsZero() {
		return nil, nil
	}
	return []bolttable.Entry{{Key: ordkey.AppendInt64(ordkey.AppendTime(nil, v.Revisit), id)}}, nil
}

// projectRow is a project: its name, the paths whose tasks belong to it
// and its optional outcome. Rev is the logical revision its tag carries.
type projectRow struct {
	Name    string         `json:"name"`
	Outcome string         `json:"outcome,omitempty"`
	Paths   []ids.WorkPath `json:"paths"`
	Rev     uint64         `json:"rev"`
}
