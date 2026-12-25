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
	You          You    `json:"you"`
	Server       string `json:"server"`
	Posts        []int  `json:"posts"`
	Agent        Agent  `json:"agent"`
	LeaseSeconds int    `json:"lease_seconds"`
	Back         bool   `json:"back"`
	Stale        bool   `json:"stale"`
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
	First   int       `json:"first"`
	Answers int       `json:"answers"`
	Newer   int       `json:"newer"`
	Replies int       `json:"replies"`
	Taken   bool      `json:"taken"`
	Wakes   bool      `json:"wakes"`
}

// Vote is how a vote stands.
type Vote struct {
	Until   time.Time `json:"until"`
	Options []struct {
		Text string   `json:"text"`
		By   []string `json:"by"`
	} `json:"options"`
	Wanted int  `json:"wanted"`
	Closed bool `json:"closed"`
}

// Messages is a list of messages.
type Messages struct {
	Messages []Message `json:"messages"`
	You      You       `json:"you"`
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
	Woken []struct {
		Seen        *time.Time `json:"seen"`
		Name        string     `json:"name"`
		Listens     bool       `json:"listens"`
		SameMachine bool       `json:"same_machine"`
	} `json:"woken"`
	Notes []string `json:"notes"`
	ID    int      `json:"id"`
	Quiet int      `json:"quiet"`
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
