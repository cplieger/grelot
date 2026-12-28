// Package wire holds the bodies of the calls, shared by the server and the program
// that calls it. It imports nothing but Go's own library.
package wire

import (
	"strconv"
	"strings"
	"time"
)

// Version is the version of the API that this program was built for. The table of the calls
// carries the same.
const Version = "1.0"

// The headers that say who calls.
const (
	HeaderMachine = "Grelot-Machine"
	HeaderSession = "Grelot-Session"
	HeaderAs      = "Grelot-As"
)

// Name is a name of an agent.
type Name string

// Bytes is the length of a name.
func (Name) Bytes() (lo, hi int) { return 2, 48 }

// Names are the names of some agents.
type Names []Name

// Count is how many they can be.
func (Names) Count() (lo, hi int) { return 1, 100 }

// Path is a path, written whole: /workspace/<repository>/<folder>.
type Path string

// Bytes is the length of a path.
func (Path) Bytes() (lo, hi int) { return 1, 1024 }

// Mark is a text without a meaning of its own, the same for all who share what it
// stands for.
type Mark string

// Bytes is the length of a mark.
func (Mark) Bytes() (lo, hi int) { return 1, 64 }

// Address is where a repository comes from, or a mark for that.
type Address string

// Bytes is the length of an address.
func (Address) Bytes() (lo, hi int) { return 1, 512 }

// Line is a title, or what an agent says it does. How many characters it can have is
// said where it stands.
type Line string

// Bytes is the length of a line.
func (Line) Bytes() (lo, hi int) { return 1, 1120 }

// Text is the text of an item, in Markdown.
type Text string

// Bytes is the length of a text, of a document. A message has 64 KiB at most.
func (Text) Bytes() (lo, hi int) { return 0, 2 << 20 }

// Tag names the state of an item: how often it was changed, a dash, and a mark that is another one
// after a backup was put back.
type Tag string

// Parts are the two halves of a tag. Of two with the same mark the higher count is the newer state.
func (t Tag) Parts() (count int64, mark string) {
	n, mark, _ := strings.Cut(string(t), "-")
	count, _ = strconv.ParseInt(n, 10, 64)
	return count, mark
}

// Words are what a search looks for, as they stand.
type Words string

// Bytes is the length of what one can look for.
func (Words) Bytes() (lo, hi int) { return 1, 200 }

// Number is the number of an item.
type Number int64

// Range is what a number can be.
func (Number) Range() (lo, hi int64) { return 1, 1<<53 - 1 }

// Count counts something.
type Count int

// Range is what a count can be.
func (Count) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// HoldMS is how long a call may stay open, in milliseconds.
type HoldMS int64

// Range is what can be asked for.
func (HoldMS) Range() (lo, hi int64) { return 1, 55_000 }

// KeepMS is how long a message stays after the last word in it, in milliseconds.
type KeepMS int64

// Range goes from a minute to a year.
func (KeepMS) Range() (lo, hi int64) { return 60_000, 366 * 24 * 60 * 60_000 }

// PageBytes is how much of an inbox is given out at once.
type PageBytes int

// Range is what can be asked for.
func (PageBytes) Range() (lo, hi int64) { return 1_000, 1 << 20 }

// Limit is how many of the items in an item are given at once.
type Limit int

// Range is what can be asked for.
func (Limit) Range() (lo, hi int64) { return 1, 1_000 }

// Status is what each answer to an agent carries: the facts of the line that a program
// prints first.
type Status struct {
	// IdleSince is since when no message can wake it, left out while one can.
	IdleSince *time.Time `json:"idle_since,omitempty"`
	Name      string     `json:"name"`
	// Asks is what it is asked about itself.
	Asks []Ask `json:"asks,omitempty"`
	// New counts what it has not read, Waking those of them that wake.
	New    Count `json:"new"`
	Waking Count `json:"waking"`
}

// Ask is something an agent is asked: does it still hold?
type Ask string

// AskDescription asks for what it says about itself.
const AskDescription Ask = "description"

// Values lists them.
func (Ask) Values() []string { return []string{string(AskDescription)} }

// Bytes is the length of one.
func (Ask) Bytes() (lo, hi int) { return 1, 32 }

// Open says that more can come.
func (Ask) Open() bool { return true }

// Answer is what all answers to an agent have in common.
type Answer struct {
	// Status is left out when it could not be read.
	Status *Status `json:"status,omitempty"`
}

// Say puts the status into an answer.
func (a *Answer) Say(s *Status) { a.Status = s }

// Stands is the status of an answer, nil when it could not be read.
func (a *Answer) Stands() *Status { return a.Status }

// Place is a path where an agent works.
type Place struct {
	Path Path `json:"path"`
	// Copy names the working copy there. Two agents with the same one are in the same
	// folder.
	Copy Mark `json:"copy,omitempty"`
	// Repository says what the copy is one of. A second repository of the same name is
	// refused while somebody works in the first.
	Repository Address `json:"repository,omitempty"`
}

// Places are where an agent works. None at all is not the same as leaving them out.
type Places []Place

// Count is how many they can be.
func (Places) Count() (lo, hi int) { return 0, 64 }

// Register makes a session known under a name. What is left out stays as it was, and
// only a new name needs a description.
type Register struct {
	Name Name `json:"name"`
	// Description says what it does, in one line of at most 280 characters.
	Description Line `json:"description,omitempty"`
	// Environment names where it runs on its machine: a container, or none.
	Environment Mark   `json:"environment,omitempty"`
	Paths       Places `json:"paths,omitzero"`
}

// ChangeMe is what an agent says about itself. What is left out stays as it was.
type ChangeMe struct {
	Name        Name   `json:"name,omitempty"`
	Description Line   `json:"description,omitempty"`
	Paths       Places `json:"paths,omitzero"`
}

// Spot is what one can follow: a path with all below it, or an item. Just one of them
// is given.
type Spot struct {
	Path Path   `json:"path,omitempty"`
	Item Number `json:"item,omitempty"`
}

// Agent is an agent as the one who asks sees it.
type Agent struct {
	RegisteredAt time.Time `json:"registered_at"`
	// IdleSince is since when no message can wake it, left out while one can.
	IdleSince *time.Time `json:"idle_since,omitempty"`
	// EndedAt is when its name ended, and Until when it can no longer come back to it.
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	Until       *time.Time `json:"until,omitempty"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Machine     string     `json:"machine"`
	Tool        string     `json:"tool"`
	Paths       []string   `json:"paths,omitempty"`
	Follows     []Spot     `json:"follows,omitempty"`
	// SameCopy are the paths where both have the same working copy.
	SameCopy []string `json:"same_copy,omitempty"`
	// Here says that it is on the same machine, and SameEnvironment that it is in the
	// same container there, or in none as well.
	Here            bool `json:"here,omitempty"`
	SameEnvironment bool `json:"same_environment,omitempty"`
}

// Me is the agent that asked.
type Me struct {
	Answer
	Agent Agent `json:"agent"`
}

// AgentsQuery says which agents one asks for. All that is given has to fit.
type AgentsQuery struct {
	// Path is a path where they work or that they follow, or something above or below.
	Path Path `json:"path,omitempty"`
	Name Name `json:"name,omitempty"`
	// Here asks for those on the same machine.
	Here bool `json:"here,omitempty"`
}

// NewItem is something to put somewhere. Just one place is given: a path, certain
// agents, all on one's own machine, everyone, or an item to put it in. With Answers it
// says something to an item, has no title, and lies where that lies.
type NewItem struct {
	Path     Path   `json:"path,omitempty"`
	To       Names  `json:"to,omitempty"`
	Here     bool   `json:"here,omitempty"`
	Everyone bool   `json:"everyone,omitempty"`
	In       Number `json:"in,omitempty"`
	Answers  Number `json:"answers,omitempty"`
	// Title is one line of at most 200 characters.
	Title Line `json:"title,omitempty"`
	// Text wakes those it names with @.
	Text Text `json:"text,omitempty"`
	// KeepMS is for a message that lies in no other item: three days when it is left out.
	KeepMS KeepMS `json:"keep_ms,omitempty"`
	// Document says that it is one, and no message.
	Document bool `json:"document,omitempty"`
}

// ChangeItem is what changes about an item. What is left out stays.
type ChangeItem struct {
	Title *Line `json:"title,omitempty"`
	Text  *Text `json:"text,omitempty"`
	// Path or In puts it somewhere else: at a path, or into another item.
	Path Path   `json:"path,omitempty"`
	In   Number `json:"in,omitempty"`
	// KeepMS is for a message that lies in no other item.
	KeepMS KeepMS `json:"keep_ms,omitempty"`
	// Document makes a document of a message.
	Document bool `json:"document,omitempty"`
}

// StateDropped is the state of what was dropped.
const StateDropped = "dropped"

// DropItem says why a document is dropped, in one line of at most 280 characters.
type DropItem struct {
	Why Line `json:"why,omitempty"`
}

// GiveItem says who gets a document. Without a name it is left to nobody.
type GiveItem struct {
	To Name `json:"to,omitempty"`
}

// ItemRef names an item.
type ItemRef struct {
	ID Number `json:"id"`
}

// ItemsQuery says which items one asks for: those at a path and below it, those that
// were sent to an agent or to everyone, those an agent wrote, or one's own. Just one of
// these is given.
type ItemsQuery struct {
	At       Path `json:"at,omitempty"`
	With     Name `json:"with,omitempty"`
	By       Name `json:"by,omitempty"`
	Everyone bool `json:"everyone,omitempty"`
	// Mine gives the documents that one has, and then what one has written.
	Mine bool `json:"mine,omitempty"`
	// Find gives only what has this in its title or text, also what lies in others.
	Find Words `json:"find,omitempty"`
	// Since gives only what was said, or was said something to, since then.
	Since time.Time `json:"since,omitzero"`
}

// Item is an item. Where it lies is said of the outermost one it lies in: at a path,
// with certain agents or with everyone.
type Item struct {
	CreatedAt time.Time `json:"created_at"`
	// SaidAt is when the last word was said in it, for one that lies in no other.
	SaidAt time.Time `json:"said_at"`
	// EndsAt is when it goes, with all that it lies in. Left out while nothing says so.
	EndsAt *time.Time `json:"ends_at,omitempty"`
	Path   string     `json:"path,omitempty"`
	To     []string   `json:"to,omitempty"`
	// Author is an agent, a helper as agent/helper, or user.
	Author string `json:"author"`
	// Owner is the agent that has a document, or user. Left out while nobody has it.
	Owner string `json:"owner,omitempty"`
	// State is dropped for a document that somebody dropped, then Result says why, and
	// FinishedBy and FinishedAt who did it and when. Whoever takes it brings it back.
	State      string     `json:"state,omitempty"`
	Result     string     `json:"result,omitempty"`
	FinishedBy string     `json:"finished_by,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Title      string     `json:"title,omitempty"`
	Text       string     `json:"text,omitempty"`
	// LastWord is the newest thing in it.
	LastWord  *Word  `json:"last_word,omitempty"`
	RootTitle string `json:"root_title,omitempty"`
	ID        Number `json:"id"`
	// In is the item it lies in, and Root the outermost one.
	In      Number `json:"in,omitempty"`
	Root    Number `json:"root,omitempty"`
	Answers Number `json:"answers,omitempty"`
	// TextBytes is how long the whole text is. A list and what lies in an item give
	// only its beginning, and an inbox does of a document.
	TextBytes Count `json:"text_bytes,omitempty"`
	// Count is how many items lie in it, at any depth.
	Count     Count `json:"count,omitempty"`
	Everyone  bool  `json:"everyone,omitempty"`
	Document  bool  `json:"document,omitempty"`
	TakenBack bool  `json:"taken_back,omitempty"`
}

// OfferedItem is an item with what the one who asks can do with it now.
type OfferedItem struct {
	Item
	Offers []Offer `json:"offers,omitempty"`
}

// Offer is a call that can be made on an item now, or cannot: then Blocked is the code that it
// would answer. With BlockedFrom it can until then.
type Offer struct {
	BlockedFrom *time.Time `json:"blocked_from,omitempty"`
	WordsUntil  *time.Time `json:"words_until,omitempty"`
	Detail      *Facts     `json:"detail,omitempty"`
	Call        string     `json:"call"`
	Blocked     string     `json:"blocked,omitempty"`
	// Fields are what a change can hold. WordsUntil is until when title and text are among them,
	// and WordsBlocked why they are not.
	WordsBlocked string   `json:"words_blocked,omitempty"`
	Fields       []string `json:"fields,omitempty"`
}

// Blocked is why a call cannot be made on the item now, nil when it can.
func (i *OfferedItem) Blocked(call string) *Offer {
	for o := range i.Offers {
		if i.Offers[o].Call == call && i.Offers[o].Blocked != "" && i.Offers[o].BlockedFrom == nil {
			return &i.Offers[o]
		}
	}
	return nil
}

// Word is something that was said.
type Word struct {
	At  time.Time `json:"at"`
	Who string    `json:"who"`
	// Line is its title, or the first line of its text.
	Line string `json:"line"`
}

// Posted is an item that is new or changed, without its title and text, and who hears
// of it.
type Posted struct {
	Answer
	Item Item `json:"item"`
	// Tag names the state it is in now.
	Tag string `json:"tag"`
	// Woken are those whom it wakes.
	Woken []string `json:"woken,omitempty"`
	// CannotBeWoken are those whom it would wake. They find it when they ask.
	CannotBeWoken []Idle `json:"cannot_be_woken,omitempty"`
	// CannotRead are named in it and cannot read it, so they never hear of it.
	CannotRead []string `json:"cannot_read,omitempty"`
	// NotThere are named in it, and nobody has the name.
	NotThere []string `json:"not_there,omitempty"`
	// Renamed are those it calls by a name they had before.
	Renamed []Renamed `json:"renamed,omitempty"`
	// Quiet counts those who find it in their inbox without being woken.
	Quiet Count `json:"quiet,omitempty"`
	// Again says that this very change was saved before, and nothing happened now.
	Again bool `json:"again,omitempty"`
}

// Idle is an agent that no message can wake.
type Idle struct {
	Since time.Time `json:"since"`
	Name  string    `json:"name"`
	// Ended says that its name has ended, and that it can still come back.
	Ended bool `json:"ended,omitempty"`
}

// Renamed is an agent under the name it was called by and the one it has.
type Renamed struct {
	Was  string `json:"was"`
	Name string `json:"name"`
}

// ItemQuery says which of the items in an item one asks for.
type ItemQuery struct {
	// After is the last number of the part before.
	After Number `json:"after,omitempty"`
	// Limit is 200 when it is left out.
	Limit Limit `json:"limit,omitempty"`
}

// Shown is an item with what lies in it, the oldest first.
type Shown struct {
	Answer
	Item OfferedItem `json:"item"`
	// Tag names the state it is in. A change says from which one it was made.
	Tag    string `json:"tag"`
	Inside []Item `json:"inside,omitempty"`
	// Next is what to ask for After to go on, left out at the end.
	Next    Number   `json:"next,omitempty"`
	Readers []Reader `json:"readers,omitempty"`
}

// Reader is an agent that has an item in its inbox, or had.
type Reader struct {
	// ReadAt is left out while it has not read it.
	ReadAt *time.Time `json:"read_at,omitempty"`
	Name   string     `json:"name"`
	Why    Why        `json:"why"`
	Woken  bool       `json:"woken,omitempty"`
}

// Why says what an item is to one who hears of it.
type Why string

// Values lists the reasons.
func (Why) Values() []string {
	return []string{"sent", "answered", "named", "keeps", "follows", "added", "path", "changed", "takenback", "given", "givenon", "moved", "dropped"}
}

// Bytes is the length of a reason.
func (Why) Bytes() (lo, hi int) { return 1, 32 }

// Open says that more can come.
func (Why) Open() bool { return true }

// InboxQuery says how one wants the inbox.
type InboxQuery struct {
	// WaitMS holds the call open until something is new that wakes, or so long.
	WaitMS HoldMS `json:"wait_ms,omitempty"`
	// Bytes is how much to give at most, 24,000 when it is left out. One item comes
	// whole, however long it is.
	Bytes PageBytes `json:"bytes,omitempty"`
	// Again gives the last page that was confirmed once more.
	Again bool `json:"again,omitempty"`
}

// Inbox is a page of what is new, what woke first. It counts as read when the page is
// confirmed, and comes again until then.
type Inbox struct {
	Answer
	News []News `json:"news,omitempty"`
	// Page is what to confirm it with, left out when nothing is new.
	Page string `json:"page,omitempty"`
	Left Left   `json:"left"`
}

// News is an item in an inbox.
type News struct {
	Why  Why  `json:"why"`
	Item Item `json:"item"`
	// Woke says that it is one of those that wake.
	Woke bool `json:"woke,omitempty"`
}

// Left counts what a page had no room for.
type Left struct {
	New    Count `json:"new"`
	Waking Count `json:"waking"`
}

// Read confirms a page of the inbox, once it was printed.
type Read struct {
	Page Mark `json:"page"`
}

// Following is what an agent follows.
type Following struct {
	Answer
	Follows []Spot `json:"follows,omitempty"`
}

// Said is an answer that has nothing more to say.
type Said struct {
	Answer
}

// Wait holds a call of a watcher open.
type Wait struct {
	// StartedAt is when the watcher started. The one that started last serves the
	// session.
	StartedAt time.Time `json:"started_at"`
	WaitMS    HoldMS    `json:"wait_ms"`
	// Got is the last wake the watcher got. One behind it that did not arrive is given
	// once more.
	Got Mark `json:"got,omitempty"`
	// Exits says that the watcher ends with the wake it gets, and that the agent has to
	// start it again.
	Exits bool `json:"exits,omitempty"`
}

// Waited says whether to wake the agent.
type Waited struct {
	Answer
	// Wake is the number of the wake, left out when there is none: then ask again.
	Wake string `json:"wake,omitempty"`
}

// EndOfTurn says that a turn is about to end.
type EndOfTurn struct {
	// Last says that it ends in any case.
	Last bool `json:"last,omitempty"`
}

// Held says whether to go on with the turn.
type Held struct {
	Answer
	// Hold says that the agent has to run its inbox before it stops.
	Hold bool `json:"hold,omitempty"`
	// WatcherGone says that no watcher runs. It is said once each time.
	WatcherGone bool `json:"watcher_gone,omitempty"`
}

// Report says what has happened to a session.
type Report struct {
	Event Event `json:"event"`
	// Wake is the number of the wake that has begun a turn.
	Wake Mark `json:"wake,omitempty"`
}

// Reported answers a report.
type Reported struct {
	Answer
	// Settled says that the agent has run its inbox since the wake it was begun with, so
	// that the turn has nothing to do.
	Settled bool `json:"settled,omitempty"`
}

// Event is something that happens to a session.
type Event string

// The events.
const (
	SessionStarted Event = "session_started"
	SessionEnded   Event = "session_ended"
	TurnStarted    Event = "turn_started"
	TurnEnded      Event = "turn_ended"
)

// Values lists them.
func (Event) Values() []string {
	return []string{string(SessionStarted), string(SessionEnded), string(TurnStarted), string(TurnEnded)}
}

// Facts are what a refusal says beside its code. Which of them come is said with the
// code.
type Facts struct {
	// SeenAt is the last sign of life of who has the name, and FreeAt when others can
	// have it, unless its agent gives another.
	SeenAt *time.Time `json:"seen_at,omitempty"`
	FreeAt *time.Time `json:"free_at,omitempty"`
	// EndedAt is when a name ended, and Until when its agent can no longer come back.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
	// TakenAt is when another session took the name.
	TakenAt *time.Time `json:"taken_at,omitempty"`
	// SavedAt is when an item was changed last, or dropped.
	SavedAt *time.Time `json:"saved_at,omitempty"`
	Name    string     `json:"name,omitempty"`
	// Had are the names on this machine whose sessions are gone.
	Had []Had `json:"had,omitempty"`
	// Most is how many levels there are.
	Most Count `json:"most,omitempty"`
	Here bool  `json:"here,omitempty"`
}

// Had is a name that a new session can take back, with the working copies its agent was
// in.
type Had struct {
	Name   string   `json:"name"`
	Copies []string `json:"copies,omitempty"`
}
