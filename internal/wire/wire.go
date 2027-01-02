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
	HeaderSession = "Grelot-Session"
	HeaderAs      = "Grelot-As"
	HeaderBuild   = "Grelot-Build" // of the server, in each answer
	HeaderPaths   = "Grelot-Paths" // where all repositories lie, in each answer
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

// Number is the number of an item.
type Number int64

// Range is what a number can be.
func (Number) Range() (lo, hi int64) { return 1, 1<<53 - 1 }

// Asked are those who are asked: agents by name, or user alone, or just all.
type Asked = Names

// Choice is one of the things that can be chosen in a vote, in one line without a comma, of at most 60 characters.
type Choice string

// Bytes is the length of a choice.
func (Choice) Bytes() (lo, hi int) { return 1, 240 }

// Choices are all of them.
type Choices []Choice

// Count is how many they can be.
func (Choices) Count() (lo, hi int) { return 2, 10 }

// Chosen is what somebody chooses in a vote: one choice for all its rows, or as "1 yes, 2 no" one for each row that they
// name.
type Chosen string

// Bytes is the length of that.
func (Chosen) Bytes() (lo, hi int) { return 1, 32 << 10 }

// Rows is how many rows a vote has.
type Rows int

// Range is how many they can be.
func (Rows) Range() (lo, hi int64) { return 1, 100 }

// Enough is how many answers somebody waits for.
type Enough int

// Range is how many they can be.
func (Enough) Range() (lo, hi int64) { return 1, 10_000 }

// Count counts something.
type Count int

// Range is what a count can be.
func (Count) Range() (lo, hi int64) { return 0, 1<<53 - 1 }

// HoldMS is how long a call may stay open, in milliseconds.
type HoldMS int64

// Range is what can be asked for.
func (HoldMS) Range() (lo, hi int64) { return 1, 55_000 }

// KeepMS is how long a message stays after the last word in it, or a question is open, in milliseconds.
type KeepMS int64

// Range goes from a minute to a year.
func (KeepMS) Range() (lo, hi int64) { return 60_000, 366 * 24 * 60 * 60_000 }

// PageBytes is how much of an inbox is given out at once.
type PageBytes int

// Range is what can be asked for.
func (PageBytes) Range() (lo, hi int64) { return 1_000, 1 << 20 }

// NewsLimit is how many items of an inbox are given out at once.
type NewsLimit int

// Range is what can be asked for.
func (NewsLimit) Range() (lo, hi int64) { return 1, 100 }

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
	// Agent is its number, which stays when it takes another name.
	Agent Number `json:"agent"`
	// Asks is what it is asked about itself.
	Asks []Ask `json:"asks,omitempty"`
	// New counts what it has not read, Waking those of them that wake.
	New    Count `json:"new"`
	Waking Count `json:"waking"`
	// Questions is how many wait for its answer.
	Questions Count `json:"questions,omitempty"`
}

// Ask is something an agent is asked: does it still hold?
type Ask string

// What it can be asked for: what it says about itself, and the open work it has had for a day or longer.
const (
	AskDescription Ask = "description"
	AskWork        Ask = "work"
)

// Values lists them.
func (Ask) Values() []string { return []string{string(AskDescription), string(AskWork)} }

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
	Environment Mark `json:"environment,omitempty"`
	// System is the operating system there, as linux.
	System Mark   `json:"system,omitempty"`
	Paths  Places `json:"paths,omitzero"`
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
	System      string     `json:"system,omitempty"`
	Paths       []string   `json:"paths,omitempty"`
	Follows     []Spot     `json:"follows,omitempty"`
	// SameCopy are the paths where both have the same working copy.
	SameCopy []string `json:"same_copy,omitempty"`
	// OtherCopy are the repositories of which both have a working copy on this machine, each its own.
	OtherCopy []string `json:"other_copy,omitempty"`
	// Here says that it is on the same machine, and SameEnvironment that it is in the
	// same container there, or in none as well.
	Here            bool `json:"here,omitempty"`
	SameEnvironment bool `json:"same_environment,omitempty"`
	// Work is what it has and has not finished, as far as the one who asks can read it.
	Work []Work `json:"work,omitempty"`
}

// Work is a piece of work that somebody has.
type Work struct {
	Since *time.Time `json:"since,omitempty"`
	Title string     `json:"title"`
	State State      `json:"state"`
	ID    Number     `json:"id"`
}

// State is how an item stands. All but dropped are of work alone.
type State string

// The states.
const (
	StateIdea    State = "idea"
	StateWaiting State = "waiting"
	StateFree    State = "free"
	StateGiven   State = "given"
	StateTaken   State = "taken"
	StateDone    State = "done"
	StateDropped State = "dropped"
)

// Values lists them.
func (State) Values() []string {
	return []string{string(StateIdea), string(StateWaiting), string(StateFree), string(StateGiven), string(StateTaken), string(StateDone), string(StateDropped)}
}

// Bytes is the length of one.
func (State) Bytes() (lo, hi int) { return 1, 32 }

// Finished says that nothing has to be done any more.
func (s State) Finished() bool { return s == StateDone || s == StateDropped }

// States are some of them.
type States []State

// Count is how many they can be.
func (States) Count() (lo, hi int) { return 1, 7 }

// Need is something that has to come before work can start. Just one is given.
type Need struct {
	// Day is a moment: the beginning of that day where the one who asks is.
	Day time.Time `json:"day,omitzero"`
	// Words hold it up until somebody takes them out, in one line of at most 280 characters.
	Words Line `json:"words,omitempty"`
	// Part is other work of the same new tree, by its word.
	Part Mark `json:"part,omitempty"`
	// Item is other work, which has to be done, or a question, which has to be closed.
	Item Number `json:"item,omitempty"`
}

// Needs are all that work needs. None at all is not the same as leaving them out.
type Needs []Need

// Count is how many they can be.
func (Needs) Count() (lo, hi int) { return 0, 100 }

// Needed is a need with what became of it.
type Needed struct {
	Day *time.Time `json:"day,omitempty"`
	// MetAt is since when it does not stand in the way any more, and DroppedAt when the work was dropped.
	MetAt     *time.Time `json:"met_at,omitempty"`
	DroppedAt *time.Time `json:"dropped_at,omitempty"`
	Words     string     `json:"words,omitempty"`
	Title     string     `json:"title,omitempty"`
	State     State      `json:"state,omitempty"`
	Item      Number     `json:"item,omitempty"`
	// Question says that it is one. It has no state while it is open.
	Question bool `json:"question,omitempty"`
}

// Question is what a question has beside its words.
type Question struct {
	// ClosesAt is when it closes by itself, left out while nothing says so, and ClosedAt when it did.
	ClosesAt *time.Time `json:"closes_at,omitempty"`
	ClosedAt *time.Time `json:"closed_at,omitempty"`
	// ClosesAfter is how many answers the one who asked waits for before they hear of them.
	ClosesAfter Count `json:"closes_after,omitempty"`
	// Choices are what can be chosen, for each of the Rows.
	Choices []string  `json:"choices,omitempty"`
	Rows    Count     `json:"rows,omitempty"`
	Asked   []Answers `json:"asked"`
}

// Answers is one who was asked.
type Answers struct {
	// AnsweredAt is when their newest answer came, left out without any.
	AnsweredAt *time.Time `json:"answered_at,omitempty"`
	// Waits is true while the question waits for them. For the user it does again when somebody has said something to
	// them since.
	Waits bool   `json:"waits,omitempty"`
	Name  string `json:"name"`
	// Chosen is their choice for each row, empty where they have made none.
	Chosen []string `json:"chosen,omitempty"`
}

// PartState is how work stands that comes with a new item.
type PartState string

// PartOpen is work that somebody can take, or that its owner has not begun.
const PartOpen PartState = "open"

// Values lists them.
func (PartState) Values() []string {
	return []string{string(StateIdea), string(PartOpen), string(StateTaken), string(StateDone), string(StateDropped)}
}

// Part is an item that comes with a new one and lies in it, or in another part.
type Part struct {
	// At is when it was begun, done or dropped, now when it is left out.
	At time.Time `json:"at,omitzero"`
	// Word names it among the others, and In is the word of the part it lies in, which comes before it.
	Word Mark `json:"word"`
	In   Mark `json:"in,omitempty"`
	// Title is one line of at most 200 characters.
	Title Line `json:"title"`
	Text  Text `json:"text,omitempty"`
	// State makes work of it, and Owner has it.
	State PartState `json:"state,omitempty"`
	Owner Name      `json:"owner,omitempty"`
	// Result is what came of it, or why it was dropped, in one line of at most 280 characters.
	Result   Line  `json:"result,omitempty"`
	Needs    Needs `json:"needs,omitzero"`
	Document bool  `json:"document,omitempty"`
	First    bool  `json:"first,omitempty"`
}

// Parts are all that comes with a new item.
type Parts []Part

// Count is how many they can be.
func (Parts) Count() (lo, hi int) { return 1, 500 }

// Stuck is work that waits for other work which was dropped, or is an idea.
type Stuck struct {
	State State  `json:"state"`
	Item  Number `json:"item"`
	Needs Number `json:"needs"`
}

// Planted is a part that is there now.
type Planted struct {
	Word string `json:"word"`
	ID   Number `json:"id"`
}

// Worker is one who has begun work.
type Worker struct {
	Name string `json:"name"`
	Item Number `json:"item"`
}

// Me is the agent that asked.
type Me struct {
	Answer
	Agent Agent `json:"agent"`
	// Beside are who else is at work at a path of an agent that has registered, above it or below, and BesideAt is one of its
	// paths where that is so.
	BesideAt string   `json:"beside_at,omitempty"`
	Beside   []string `json:"beside,omitempty"`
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
	// Task makes work of it that somebody can take, and Idea work that nobody should take yet.
	Task bool `json:"task,omitempty"`
	Idea bool `json:"idea,omitempty"`
	// First has it given out before other work, with all that lies in it.
	First bool `json:"first,omitempty"`
	// Needs is what has to come before it can start.
	Needs Needs `json:"needs,omitzero"`
	// Inside comes with it in the same save, all of it or nothing.
	Inside Parts `json:"inside,omitzero"`
	Asking
	// Choice is for an answer to a vote. It stands before the text then.
	Choice Chosen `json:"choice,omitempty"`
}

// Asking makes a question of an item.
type Asking struct {
	Ask Asked `json:"ask,omitempty"`
	// Choices make a vote of it, with one row or as many as Rows says.
	Choices Choices `json:"choices,omitempty"`
	Rows    Rows    `json:"rows,omitempty"`
	// ClosesMS is how long it is open, three days when it is left out, and ClosesAfter after how many answers the
	// one who asked wants to hear of them. Both are for agents: a question to the user stays until they answer.
	ClosesMS    KeepMS `json:"closes_ms,omitempty"`
	ClosesAfter Enough `json:"closes_after,omitempty"`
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
	// ForgetOlder deletes the older versions of a document or work. What the user wrote goes only by their own word.
	ForgetOlder bool `json:"forget_older,omitempty"`
	// Task makes work of a message or an idea, and Idea an idea of a message or of work.
	Task bool `json:"task,omitempty"`
	Idea bool `json:"idea,omitempty"`
	// First and Needs are for work. The needs given take the place of all it had.
	First *bool `json:"first,omitempty"`
	Needs Needs `json:"needs,omitzero"`
	// Asking makes a question of a message, or of an open question to agents says anew when it closes.
	Asking
}

// DropItem says why something is dropped, in one line of at most 280 characters.
type DropItem struct {
	Why Line `json:"why,omitempty"`
}

// GiveItem says who gets work or a document. Without a name it is left to nobody.
type GiveItem struct {
	To Name `json:"to,omitempty"`
}

// DoneItem says what came of work or a question, in one line of at most 280 characters.
type DoneItem struct {
	Result Line `json:"result"`
}

// TakeFree says where to look for the next free task: at a path and below it, or everywhere.
type TakeFree struct {
	Below Path `json:"below,omitempty"`
}

// Taken is the task that the one who asked has now, without its words, as in Posted.
type Taken struct {
	Answer
	// Item is left out when nothing was free.
	Item *Item `json:"item,omitempty"`
	// AtWork are others who have begun something there.
	AtWork []Worker `json:"at_work,omitempty"`
	// Waiting is what waits there, or was given to the one who asked, when nothing was free.
	Waiting []Item `json:"waiting,omitempty"`
}

// ItemRef names an item.
type ItemRef struct {
	ID Number `json:"id"`
}

// ItemsQuery says which items one asks for: those at a path and below it, those that
// were sent to an agent or to everyone, those an agent wrote or has, or one's own. Just one
// of these is given.
type ItemsQuery struct {
	At   Path `json:"at,omitempty"`
	With Name `json:"with,omitempty"`
	By   Name `json:"by,omitempty"`
	// Has gives the unfinished work and the documents that an agent has.
	Has      Name `json:"has,omitempty"`
	Everyone bool `json:"everyone,omitempty"`
	// Mine gives the questions that wait for one's answer, the work and the documents that one has, and then what
	// one has written.
	Mine bool `json:"mine,omitempty"`
	// SaidFrom gives only what was said, or was said something to, from then on.
	SaidFrom time.Time `json:"said_from,omitzero"`
	// CreatedTo gives only what was written until then.
	CreatedTo time.Time `json:"created_to,omitzero"`
	// State gives only work that stands so, also what lies in others.
	State States `json:"state,omitempty"`
	// Left gives only what is left of work that has ended, and of questions to the user.
	Left bool `json:"left,omitempty"`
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
	// Elsewhere is where the author sat when it wrote this, when that was not where its reader does: another machine, or the
	// path of a repository of which both had another working copy. Lists leave it out.
	Elsewhere string `json:"elsewhere,omitempty"`
	// Owner is the agent that has work or a document, or user, and OwnedSince since when.
	// Left out while nobody has it.
	Owner      string     `json:"owner,omitempty"`
	OwnedSince *time.Time `json:"owned_since,omitempty"`
	// State is how work stands, and dropped also for a document. Result says what came of
	// it, or why it was dropped, FinishedBy and FinishedAt who did it and when. Whoever
	// takes it opens it again.
	State      State      `json:"state,omitempty"`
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
	// Count is how many items lie in it, at any depth, and Open how many of them are
	// unfinished work. That is not counted for a message in another item.
	Count Count `json:"count,omitempty"`
	Open  Count `json:"open,omitempty"`
	// HeldBy is what it lies in that keeps it from starting, when all it needs is there.
	HeldBy Number `json:"held_by,omitempty"`
	// Needs is what has to come before it can start, with what became of each.
	Needs     []Needed  `json:"needs,omitempty"`
	Question  *Question `json:"question,omitempty"`
	First     bool      `json:"first,omitempty"`
	Everyone  bool      `json:"everyone,omitempty"`
	Document  bool      `json:"document,omitempty"`
	TakenBack bool      `json:"taken_back,omitempty"`
	// Left says that all else that it lay in has gone. EndsAt is its own end then.
	Left bool `json:"left,omitempty"`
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

// Posted is an item that is new or changed, without title, text, result and the line of its last word, and who
// hears of it.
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
	// Parts are the numbers of what came with a new item.
	Parts []Planted `json:"parts,omitempty"`
	// Versions is how many older versions there are still, after some were deleted.
	Versions Count `json:"versions,omitempty"`
	// Finished is work that was finished with the last work in it, and Starts work of the
	// one who did this that can start now.
	Finished []Number `json:"finished,omitempty"`
	Starts   []Number `json:"starts,omitempty"`
	// Stuck is work that waits since this call for what was dropped with it, or is an idea now: a hundred at
	// most, of StuckCount.
	Stuck      []Stuck `json:"stuck,omitempty"`
	StuckCount Count   `json:"stuck_count,omitempty"`
	// AtWork are others who have begun something at the place of what was taken.
	AtWork []Worker `json:"at_work,omitempty"`
	// Unheard says that it is the first thing the agent has put at a path that it neither follows nor has among its
	// own, so that what others put there does not reach it.
	Unheard bool `json:"unheard,omitempty"`
	// Elsewhere counts those who hear of it and sit on another machine or in another working copy.
	Elsewhere Count `json:"elsewhere,omitempty"`
	// Outside counts those who hear of it and cannot read the files of its author: the user, and who runs on another machine or in
	// another container.
	Outside Count `json:"outside,omitempty"`
	// SameText is the only other agent that got just this text before, within an hour.
	SameText string `json:"same_text,omitempty"`
	// Secret says that something in it looks like a password or a key. It went out all the same.
	Secret *Secret `json:"secret,omitempty"`
}

// Secret is where something looks like a password or a key.
type Secret struct {
	// Kind is the name of the gitleaks rule that found it.
	Kind string `json:"kind"`
	// Field is the text it stands in, and Line which line of that, from 1.
	Field string `json:"field"`
	Line  Count  `json:"line"`
	// Item is what has that text now, and Of what that is: how to take the words back hangs on it.
	Item Number `json:"item"`
	Of   Kind   `json:"of"`
	// State is how work or a document stands: what is finished has to be taken again before its words can be changed.
	State State `json:"state,omitempty"`
	// TakeBlocked is the code that taking what is finished would answer, left out when it opens it again.
	TakeBlocked string `json:"take_blocked,omitempty"`
}

// Kind is what an item is.
type Kind string

// The kinds.
const (
	KindMessage  Kind = "message"
	KindDocument Kind = "document"
	KindQuestion Kind = "question"
	KindWork     Kind = "work"
)

// Values lists them.
func (Kind) Values() []string {
	return []string{string(KindMessage), string(KindDocument), string(KindQuestion), string(KindWork)}
}

// Bytes is the length of one.
func (Kind) Bytes() (lo, hi int) { return 1, 32 }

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
	// At asks of a document or work what it said at that time.
	At time.Time `json:"at,omitzero"`
	// Inside asks for what is unfinished or finished alone.
	Inside Inside `json:"inside,omitempty"`
}

// Inside says which of the items in an item one asks for.
type Inside string

// What it can be.
const (
	InsideUnfinished Inside = "unfinished"
	InsideFinished   Inside = "finished"
)

// Values lists them.
func (Inside) Values() []string { return []string{string(InsideUnfinished), string(InsideFinished)} }

// Bytes is the length of one.
func (Inside) Bytes() (lo, hi int) { return 1, 16 }

// SavedVersion is a document or work as somebody has saved it.
type SavedVersion struct {
	SavedAt time.Time `json:"saved_at"`
	// SavedBy is an agent, or user.
	SavedBy   string `json:"saved_by"`
	Title     string `json:"title"`
	TextBytes Count  `json:"text_bytes,omitempty"`
	// Current says that it is what the item says today.
	Current bool `json:"current,omitempty"`
}

// Shown is an item with what lies in it, the oldest first.
type Shown struct {
	Answer
	Item OfferedItem `json:"item"`
	// Tag names the state it is in. A change says from which one it was made.
	Tag    string `json:"tag"`
	Inside []Item `json:"inside,omitempty"`
	// Next is what to ask for After to go on, left out at the end.
	Next Number `json:"next,omitempty"`
	// Finished is how much finished and dropped work Inside leaves out, when only the unfinished was asked for.
	Finished Count    `json:"finished,omitempty"`
	Readers  []Reader `json:"readers,omitempty"`
	// NeededBy is the unfinished work that needs it.
	NeededBy []Number `json:"needed_by,omitempty"`
	// Version is what was asked for with At. Its title and text stand in Item.
	Version *SavedVersion `json:"version,omitempty"`
	// UserTitleAt and UserTextAt are when the user last had a title and a text of theirs in it, left out when those of now
	// are theirs, and UserSaid each sentence that they finished or dropped it with, but for the one that is its result.
	UserTitleAt *time.Time `json:"user_title_at,omitempty"`
	UserTextAt  *time.Time `json:"user_text_at,omitempty"`
	UserSaid    []Word     `json:"user_said,omitempty"`
	// Unheard says that others have said something in it, and that what they say next does not reach the agent.
	Unheard bool `json:"unheard,omitempty"`
}

// Reader is an agent that has an item in its inbox, or had.
type Reader struct {
	// ReadAt is left out while it has not read it.
	ReadAt *time.Time `json:"read_at,omitempty"`
	Name   string     `json:"name"`
	Why    Why        `json:"why"`
	Woken  bool       `json:"woken,omitempty"`
	// Gone says that nobody can come back to its name.
	Gone bool `json:"gone,omitempty"`
}

// Why says what an item is to one who hears of it.
type Why string

// Values lists the reasons.
func (Why) Values() []string {
	return []string{"sent", "answered", "named", "keeps", "follows", "added", "path", "changed", "takenback", "given", "givenon", "moved", "dropped", "owns", "starts", "needdone", "needdropped", "finishes", "opened", "made", "frees", "unkept", "asks", "counted", "allanswered", "enoughanswered", "ended", "closed"}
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
	// Limit is how many items to give at most. The bytes count as well.
	Limit NewsLimit `json:"limit,omitempty"`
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
	// Paths are where it works: what is new there comes without waking it.
	Paths []string `json:"paths,omitempty"`
	// Nothing says that no item lies at the path or below it.
	Nothing bool `json:"nothing,omitempty"`
}

// Gone is a name that has ended. Free are the open work and the documents that nobody has now, and
// Until is when its agent can no longer come back to it.
type Gone struct {
	Answer
	Until *time.Time `json:"until,omitempty"`
	Name  string     `json:"name,omitempty"`
	Free  []Number   `json:"free,omitempty"`
}

// Deleted is how many items are gone.
type Deleted struct {
	Answer
	Deleted Count `json:"deleted"`
}

// MoveAgent gives a name to the machine with a key.
type MoveAgent struct {
	Name Name   `json:"name"`
	Key  Number `json:"key"`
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
	// Since is since when Name has the item, and IdleSince since when no message can wake it.
	Since     *time.Time `json:"since,omitempty"`
	IdleSince *time.Time `json:"idle_since,omitempty"`
	Name      string     `json:"name,omitempty"`
	// Items are the numbers that the refusal is about.
	Items []Number `json:"items,omitempty"`
	// Parts are the words of a new tree along which its work would wait for itself, empty for the
	// new item itself, and a number for what was there before.
	Parts []string `json:"parts,omitempty"`
	// Had are the names on this machine whose sessions are gone.
	Had []Had `json:"had,omitempty"`
	// Choices are what can be chosen in a vote, for each of the Rows.
	Choices []string `json:"choices,omitempty"`
	Rows    Count    `json:"rows,omitempty"`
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
