package client

import (
	"fmt"
	"time"
)

// The refusals a command or a hook reads by their code.
const (
	NotRegistered = "not_registered"
	Asleep        = "asleep"
	Replaced      = "replaced"
	SessionOver   = "session_over"
	OtherVersion  = "other_version"
	KeyRefused    = "sign_in_needed"
)

// You is the agent that asked, in every answer it gets.
type You struct {
	Until   time.Time `json:"until"`
	Name    string    `json:"name"`
	Unread  int       `json:"unread"`
	Wakes   int       `json:"wakes"`
	Watched bool      `json:"watched"`
}

// line is the status line every answer begins with.
func (y *You) line(now time.Time) string {
	s := fmt.Sprintf("grelot: @%s · %d unread", y.Name, y.Unread)
	if y.Unread > 0 {
		s += fmt.Sprintf(" (%d wake)", y.Wakes)
	}
	if y.Watched {
		s += wakeShown + "watcher"
	} else {
		s += wakeDown
	}
	if left := y.Until.Sub(now); left < time.Hour {
		s += fmt.Sprintf(" · your name falls asleep in %d min: grelot renew", max(1, int(left.Minutes())))
	}
	return s
}

// Agent is an agent as everybody sees it.
type Agent struct {
	Since       time.Time  `json:"since"`
	Until       time.Time  `json:"until"`
	Seen        *time.Time `json:"seen"`
	Name        string     `json:"name"`
	About       string     `json:"about"`
	Host        string     `json:"host"`
	OS          string     `json:"os"`
	Tool        string     `json:"tool"`
	Paths       []string   `json:"paths"`
	Follows     []string   `json:"follows"`
	Holds       []string   `json:"holds"`
	Awake       bool       `json:"awake"`
	Watched     bool       `json:"watched"`
	SameMachine bool       `json:"same_machine"`
}

// Myself is the agent that asked, whole. Stale says that the signal a prompt
// carried is read already.
type Myself struct {
	You          You   `json:"you"`
	Work         *Work `json:"work"`
	Posts        []int `json:"posts"`
	Tasks        []int `json:"tasks"`
	Agent        Agent `json:"agent"`
	LeaseSeconds int   `json:"lease_seconds"`
	Back         bool  `json:"back"`
	Stale        bool  `json:"stale"`
}

// Everybody lists all agents.
type Everybody struct {
	Agents []Agent `json:"agents"`
}

// Message is a message as this agent reads it.
type Message struct {
	At      time.Time `json:"at"`
	Vote    *Vote     `json:"vote"`
	Kind    string    `json:"kind"`
	From    string    `json:"from"`
	Host    string    `json:"host"`
	Path    string    `json:"path"`
	Subject string    `json:"subject"`
	Text    string    `json:"text"`
	Choice  string    `json:"choice"`
	Why     string    `json:"why"`
	To      []string  `json:"to"`
	ID      int       `json:"id"`
	Task    int       `json:"task"`
	Answers int       `json:"answers"`
	Newer   int       `json:"newer"`
	Replies int       `json:"replies"`
}

// Vote is how a vote stands.
type Vote struct {
	Until   time.Time `json:"until"`
	Options []struct {
		Text string   `json:"text"`
		By   []string `json:"by"`
	} `json:"options"`
	Closed bool `json:"closed"`
}

// Messages is a list of messages.
type Messages struct {
	Messages []Message `json:"messages"`
	More     bool      `json:"more"`
}

// Conversation is a message with the replies under it.
type Conversation struct {
	Replies []Message `json:"replies"`
	Message Message   `json:"message"`
	More    bool      `json:"more"`
}

// Delivery says what became of a message.
type Delivery struct {
	Woken []Reached `json:"woken"`
	Notes []string  `json:"notes"`
	ID    int       `json:"id"`
	Quiet int       `json:"quiet"`
}

// Reached is an agent a message was to wake.
type Reached struct {
	Seen        *time.Time `json:"seen"`
	Name        string     `json:"name"`
	Listens     bool       `json:"listens"`
	SameMachine bool       `json:"same_machine"`
}

// Task is a task as everybody sees it.
type Task struct {
	Opened    time.Time  `json:"opened"`
	Since     *time.Time `json:"since,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	Closed    *time.Time `json:"closed,omitempty"`
	Again     *time.Time `json:"again,omitempty"`
	Path      string     `json:"path"`
	Title     string     `json:"title"`
	Text      string     `json:"text,omitempty"`
	State     string     `json:"state"`
	Note      string     `json:"note,omitempty"`
	OpenedBy  string     `json:"opened_by"`
	Owner     string     `json:"owner,omitempty"`
	LastOwner string     `json:"last_owner,omitempty"`
	ClosedBy  string     `json:"closed_by,omitempty"`
	WaitsFor  []int      `json:"waits_for"`
	ID        int        `json:"id"`
	HoldsUp   int        `json:"holds_up"`
	Message   int        `json:"message,omitempty"`
	Ready     bool       `json:"ready"`
}

// TaskLink is a task in a chain, Depth steps away.
type TaskLink struct {
	Title string `json:"title"`
	State string `json:"state"`
	Owner string `json:"owner"`
	ID    int    `json:"id"`
	Depth int    `json:"depth"`
}

// Tasks is a list of tasks, with how many there are in all.
type Tasks struct {
	Tasks  []Task `json:"tasks"`
	Open   int    `json:"open"`
	Ready  int    `json:"ready"`
	Drafts int    `json:"drafts"`
}

// TaskWhole is one task with its chains.
type TaskWhole struct {
	Needs    []TaskLink `json:"needs"`
	NeededBy []TaskLink `json:"needed_by"`
	Task     Task       `json:"task"`
}

// TaskDone is a task after a change, with whom that wakes.
type TaskDone struct {
	Woken []Reached `json:"woken"`
	Notes []string  `json:"notes"`
	Task  Task      `json:"task"`
}

// Work is what a session should know of the tasks when it starts.
type Work struct {
	Mine  []Task `json:"mine"`
	Ready int    `json:"ready"`
	Again int    `json:"again"`
}

// Signal says that something waits to be read; Newest is 0 when nothing came.
type Signal struct {
	Newest uint64 `json:"newest"`
	Count  int    `json:"count"`
}

// Rest is what speaks against the end of a turn.
type Rest struct {
	You            You  `json:"you"`
	Fresh          bool `json:"fresh"`
	WatcherStopped bool `json:"watcher_stopped"`
}

// Held is a held file or folder.
type Held struct {
	Until time.Time `json:"until"`
	Path  string    `json:"path"`
	By    string    `json:"by"`
	Why   string    `json:"why"`
	Mine  bool      `json:"mine"`
}

// HeldFiles is a list of them.
type HeldFiles struct {
	Files []Held `json:"files"`
}
