//go:build linux

// Package talk holds what agents say to each other, who gets it and who is
// woken by it. One rule decides: a message wakes those who follow the place
// it is put in, and everybody it names with an @.
package talk

import (
	"context"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

// Kind is what a message is.
type Kind string

// The kinds of message.
const (
	kindPost         Kind = "post"         // on a path
	kindReply        Kind = "reply"        // to any message
	kindDirect       Kind = "direct"       // into the boxes of its receivers
	kindAnnouncement Kind = "announcement" // to everybody
	kindVote         Kind = "vote"         // a question on a path, answered with replies
	kindNote         Kind = "note"         // grelot's own word to one agent
)

// Values lists the kinds.
func (Kind) Values() []string {
	return []string{string(kindPost), string(kindReply), string(kindDirect), string(kindAnnouncement), string(kindVote), string(kindNote)}
}

// Why says why a message is in a box.
type Why string

// The reasons, the first that holds counts.
const (
	whyNamed     Why = "named"     // the text says @name
	whyReceived  Why = "received"  // it was sent to this agent
	whyAnswered  Why = "answered"  // it answers this agent's message
	whyStarted   Why = "started"   // it stands under this agent's post
	whyFollows   Why = "follows"   // the agent follows the path or the post
	whyEverybody Why = "everybody" // an announcement, or @all
	whyWorksHere Why = "works"     // the agent works there or holds a file there: quiet
	whyTask      Why = "task"      // it is about a task of this agent, or one it follows
)

// Values lists the reasons.
func (Why) Values() []string {
	return []string{string(whyNamed), string(whyReceived), string(whyAnswered), string(whyStarted), string(whyFollows), string(whyEverybody), string(whyWorksHere), string(whyTask)}
}

// agent is one agent as stored. It is awake until Until, then asleep for
// sleepFor: its box still fills and it can come back. Then only its name is
// kept, until the last message it wrote has ended.
type agent struct {
	Name    string        `json:"name"`
	About   string        `json:"about"`
	Paths   []string      `json:"paths"`
	Follows []string      `json:"follows,omitempty"`
	Posts   []uint64      `json:"posts,omitempty"` // followed one by one
	Tasks   []uint64      `json:"tasks,omitempty"` // followed one by one
	Key     string        `json:"key"`             // whose key it came with
	Session string        `json:"session"`         // "<tool>:<session>"
	Host    string        `json:"host"`
	OS      string        `json:"os"`
	Since   time.Time     `json:"since"`
	Until   time.Time     `json:"until"`
	Woke    time.Time     `json:"woke,omitzero"` // awake without a break since then
	Lease   time.Duration `json:"lease"`
	Read    uint64        `json:"read"`           // the newest message read
	Wrote   time.Time     `json:"wrote,omitzero"` // when its last message ends
	Left    bool          `json:"left,omitempty"`
}

// message is one message as stored. Its number is also its place in every
// box.
type message struct {
	Kind     Kind      `json:"kind"`
	From     uint64    `json:"from,omitempty"` // 0 is grelot itself
	Path     string    `json:"path,omitempty"`
	Task     uint64    `json:"task,omitempty"`    // the task it opens, or grelot speaks of
	First    uint64    `json:"first,omitempty"`   // of a reply: the message all of them stand under
	Answers  uint64    `json:"answers,omitempty"` // of a reply: the one it answers
	To       []uint64  `json:"to,omitempty"`
	Subject  string    `json:"subject"`
	Body     string    `json:"body"`
	At       time.Time `json:"at"`
	Ends     time.Time `json:"ends"`
	Newer    uint64    `json:"newer,omitempty"` // the message that replaced it
	Taken    bool      `json:"taken,omitempty"` // taken back
	Question *question `json:"question,omitempty"`
	Choice   string    `json:"choice,omitempty"`
}

type question struct {
	Options []string  `json:"options"`
	Wanted  int       `json:"wanted,omitempty"`
	Until   time.Time `json:"until"`
	Reached bool      `json:"reached,omitempty"` // the asker was told of the wanted number
	Closed  bool      `json:"closed,omitempty"`
}

// slot is one message in one box.
type slot struct {
	Wakes bool `json:"wakes,omitempty"`
	Why   Why  `json:"why"`
}

type slotKey struct{ agent, message uint64 }

// held is one held file or folder.
type held struct {
	By    uint64    `json:"by"`
	Why   string    `json:"why"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
}

// sleepFor is how long an agent stays asleep before it is gone.
const sleepFor = 72 * time.Hour

func (a *agent) awake(now time.Time) bool { return !a.Left && now.Before(a.Until) }

// here reports an agent that still has a box.
func (a *agent) here(now time.Time) bool { return !a.Left && now.Before(a.Until.Add(sleepFor)) }

func (a *agent) ends() time.Time {
	end := a.Until
	if !a.Left {
		end = end.Add(sleepFor)
	}
	if a.Wrote.After(end) {
		return a.Wrote
	}
	return end
}

func pair(a, b uint64) []byte { return ordkey.AppendUint64(ordkey.AppendUint64(nil, a), b) }

func one(key []byte) []bolttable.Entry { return []bolttable.Entry{{Key: key}} }

// Schema is the store's layout. All of it is Clearable: an update may empty
// it, since agents write anew what still counts.
var (
	Schema = bolttable.Must(bolttable.NewSchema("grelot"))

	space = bolttable.Must(Schema.Namespace("talk", bolttable.NamespaceOptions{ID: "grelot.talk", Clearable: true, NotCopied: true}))

	agents    = bolttable.Must(bolttable.DefineTable(space, "agents", bolttable.Uint64Key{}, bolttable.JSON[agent](), bolttable.TableOptions{ID: "grelot.agents"}))
	byName    = bolttable.Must(bolttable.DefineIndex(agents, "name", bolttable.IndexOptions{Unique: true}, func(_ uint64, a *agent) ([]bolttable.Entry, error) { return one([]byte(a.Name)), nil }))
	bySession = bolttable.Must(bolttable.DefineIndex(agents, "session", bolttable.IndexOptions{Unique: true}, func(_ uint64, a *agent) ([]bolttable.Entry, error) {
		if a.Left || a.Session == "" {
			return nil, nil
		}
		return one(sessionKey(a.Key, a.Session)), nil
	}))

	messages = bolttable.Must(bolttable.DefineTable(space, "messages", bolttable.Uint64Key{}, bolttable.JSON[message](), bolttable.TableOptions{ID: "grelot.messages"}))
	// textBytes counts the text the store keeps.
	textBytes = bolttable.Must(bolttable.DefineCounter(messages, "text", bolttable.CounterOptions{}, func(_ uint64, m *message) (int64, error) {
		return int64(len(m.Subject) + len(m.Body)), nil
	}))
	byFirst = bolttable.Must(bolttable.DefineIndex(messages, "first", bolttable.IndexOptions{}, func(id uint64, m *message) ([]bolttable.Entry, error) {
		if m.First == 0 {
			return nil, nil
		}
		return one(pair(m.First, id)), nil
	}))
	open = bolttable.Must(bolttable.DefineIndex(messages, "open", bolttable.IndexOptions{}, func(id uint64, m *message) ([]bolttable.Entry, error) {
		if m.Question == nil || m.Question.Closed {
			return nil, nil
		}
		return one(ordkey.AppendUint64(ordkey.AppendTime(nil, m.Question.Until), id)), nil
	}))

	boxes = bolttable.Must(bolttable.DefineTable(space, "boxes", bolttable.OrderedKey("grelot.slot",
		func(dst []byte, k slotKey) []byte {
			return ordkey.AppendUint64(ordkey.AppendUint64(dst, k.agent), k.message)
		},
		func(r *ordkey.Reader) (k slotKey, err error) {
			if k.agent, err = r.ReadUint64(); err == nil {
				k.message, err = r.ReadUint64()
			}
			return k, err
		}), bolttable.JSON[slot](), bolttable.TableOptions{ID: "grelot.boxes"}))
	byMessage = bolttable.Must(bolttable.DefineIndex(boxes, "message", bolttable.IndexOptions{}, func(k slotKey, _ *slot) ([]bolttable.Entry, error) {
		return one(pair(k.message, k.agent)), nil
	}))

	files = bolttable.Must(bolttable.DefineTable(space, "files", bolttable.StringKey{}, bolttable.JSON[held](), bolttable.TableOptions{ID: "grelot.files"}))
	byBy  = bolttable.Must(bolttable.DefineIndex(files, "by", bolttable.IndexOptions{}, func(path string, h *held) ([]bolttable.Entry, error) {
		return one(ordkey.AppendString(ordkey.AppendUint64(nil, h.By), path)), nil
	}))
)

func sessionKey(key, session string) []byte {
	return ordkey.AppendString(ordkey.AppendString(nil, key), session)
}

func init() {
	number := func(id uint64) []byte { return ordkey.AppendUint64(nil, id) }
	for _, err := range []error{
		bolttable.DefineEnd(agents, bolttable.EndOptions[uint64, agent]{At: func(_ uint64, a *agent) time.Time { return a.ends() }}),
		bolttable.DefineEnd(messages, bolttable.EndOptions[uint64, message]{At: func(_ uint64, m *message) time.Time { return m.Ends }}),
		bolttable.DefineEnd(files, bolttable.EndOptions[string, held]{At: func(_ string, h *held) time.Time { return h.Until }}),
		bolttable.DefineCascadePrefix(agents, boxes, "box", number),
		bolttable.DefineCascadeIndex(agents, byBy, "files", number),
		bolttable.DefineCascadeIndex(messages, byMessage, "slots", number),
	} {
		if err != nil {
			panic(err)
		}
	}
}

// Talk is the store with what is kept in memory beside it.
type Talk struct {
	DB *bolttable.DB
	*wakes
	counts *counts
}

// Open opens the store at path.
func Open(ctx context.Context, path string) (*Talk, error) {
	t := &Talk{wakes: newWakes()}
	db, err := bolttable.Open(ctx, path, Schema, bolttable.Options{Name: "grelot", OnCommit: t.committed})
	if err != nil {
		return nil, err
	}
	t.DB = db
	return t, nil
}

// committed wakes the waits of every agent whose box or row a save changed.
func (t *Talk) committed(_ context.Context, changes []bolttable.Change) {
	seen := map[uint64]bool{}
	for _, c := range changes {
		switch c.Table {
		case boxes.ID():
			if k, err := boxes.ParseKey(c.Key); err == nil {
				seen[k.agent] = true
			}
		case agents.ID():
			if id, err := agents.ParseKey(c.Key); err == nil {
				seen[id] = true
			}
		}
	}
	for id := range seen {
		t.look(id)
	}
}

// under reports whether path is root or lies below it.
func under(path, root string) bool {
	return path == root || root == "/" || strings.HasPrefix(path, root+"/")
}
