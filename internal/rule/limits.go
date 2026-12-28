package rule

import "time"

// How long things last.
const (
	// MessageLasts is how long a message stays after the last word in it.
	MessageLasts = 3 * 24 * time.Hour
	// WorkLasts is how long finished work stays after it was last opened.
	WorkLasts = 14 * 24 * time.Hour
	// NameLasts is how long a name outlives the last sign of its agent, or of a
	// way to wake it.
	NameLasts = 24 * time.Hour
	// NameWaits is how long a name that has ended waits for its agent.
	NameWaits = 3 * 24 * time.Hour
	// OldNameLeads is how long the name an agent had before leads to it.
	OldNameLeads = 24 * time.Hour
	// SessionQuiet is how long a session that nothing can wake has to be silent
	// before another one on its machine is taken for the same agent.
	SessionQuiet = 10 * time.Minute
	// LongTurn is how long a turn keeps its agent from being idle: its end brings what
	// is new. A tool that broke down in the middle of one never says that it ended.
	LongTurn = time.Hour
	// StillTrue is how old a description is when its agent is asked whether it still
	// holds.
	StillTrue = 24 * time.Hour
	// ChangeWithin is how long a message can be changed or taken back.
	ChangeWithin = time.Hour
	// OffAfter is the gap between two beats of a running server from which on it
	// stood still. It beats once a minute.
	OffAfter = 10 * time.Minute
	// OffAtStart is the gap between the last beat and a start from which on it was
	// off.
	OffAtStart = 2 * time.Minute
)

// How large things are.
const (
	// MaxDepth is how many levels below its root an item can lie.
	MaxDepth = 8
	// MaxTitle is a title's length in characters.
	MaxTitle = 200
	// MaxText is a message's length in bytes.
	MaxText = 64 << 10
	// MaxDocument is a document's length in bytes.
	MaxDocument = 2 << 20
	// MaxDescription is the length in characters of what an agent says it does.
	MaxDescription = 280
	// MaxPath is a path's length in bytes.
	MaxPath = 1024
)
