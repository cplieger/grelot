package rule

import "time"

// How long things last.
const (
	// MessageLasts is how long a message stays after the last word in it.
	MessageLasts = 3 * 24 * time.Hour
	// EveryoneLasts is the same for one that was sent to everybody.
	EveryoneLasts = 7 * 24 * time.Hour
	// WorkLasts is how long finished work stays after it was last opened, or the last word was said in it.
	WorkLasts = 14 * 24 * time.Hour
	// NameLasts is how long a name outlives the last sign of its agent, or of a
	// way to wake it.
	NameLasts = 24 * time.Hour
	// NameWaits is how long a name that has ended waits for its agent, with all that is for it.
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
	// FreeFor is how long work is free before who follows the place hears of it.
	FreeFor = 5 * time.Minute
	// UnkeptFor is how long unfinished work belongs to nobody before it is called out, and then
	// again before the user is asked.
	UnkeptFor = 3 * 24 * time.Hour
	// LeftFor is how long a line stays of finished work, and of a question to the user what they wrote, from when the
	// root ended.
	LeftFor = 365 * 24 * time.Hour
	// VersionLasts is how long an older version of a document or work stays after another one took its place, and EachVersionLasts how
	// long each of them does. Then the last one of each day goes on. What the user wrote stays.
	VersionLasts     = 30 * 24 * time.Hour
	EachVersionLasts = 24 * time.Hour
	// QuestionLasts is how long a question to agents is open when nobody says how long, and one to the user
	// after their last word in it.
	QuestionLasts = 3 * 24 * time.Hour
	// Regret is how much longer something stays that would end at once by a time that somebody has just shortened.
	Regret = 24 * time.Hour
	// SameMoment is how far apart two things are that somebody hears of once.
	SameMoment = time.Minute
	// ComesBack is how long after a start of the server a watcher of before can take to ask again.
	ComesBack = 90 * time.Second
	// OneByOne is how far apart the same text can be sent to one agent and to another for its author to hear of the way to
	// send it once.
	OneByOne = time.Hour
	// ChangeWithin is how long a message can be changed or taken back.
	ChangeWithin = time.Hour
	// OffAfter is the gap between two beats of a running server from which on it
	// stood still. It beats once a minute.
	OffAfter = 10 * time.Minute
	// OffAtStart is the gap between the last beat and a start from which on it was
	// off.
	OffAtStart = 2 * time.Minute
)

// NightAt is the hour of the night's backup, in which nobody misses the server for some seconds.
const NightAt = 2

// Night is the first moment after a time at which the work of a night is due, where that time is read: an hour after its backup.
func Night(after time.Time) time.Time {
	y, m, d := after.Date()
	night := time.Date(y, m, d, NightAt+1, 0, 0, 0, after.Location())
	if !night.After(after) {
		night = time.Date(y, m, d+1, NightAt+1, 0, 0, 0, after.Location())
	}
	return night
}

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
	// MaxParts is how many items one call can put into a new one.
	MaxParts = 500
	// MaxTree is the length of all their texts in bytes.
	MaxTree = 8 << 20
	// MaxNeeds is how much one piece of work can need.
	MaxNeeds = 100
	// MinChoices and MaxChoices are how many choices a vote has, MaxChoice the length of one in characters, and
	// MaxRows how many rows it has.
	MinChoices = 2
	MaxChoices = 10
	MaxChoice  = 60
	MaxRows    = 100
	// MaxPath is a path's length in bytes.
	MaxPath = 1024
)
