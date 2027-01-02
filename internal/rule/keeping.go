package rule

import (
	"cmp"
	"time"
)

// Keeping is how long things stay, as a person has set it. 0 is for ever.
type Keeping struct {
	Message  time.Duration // a message after the last word in it
	Everyone time.Duration // the same for one that was sent to everybody
	Work     time.Duration // finished work after it was last opened, or the last word was said in it
	Left     time.Duration // what is left of ended roots: the lines of finished work, and questions to the user with their words
	Version  time.Duration // an older version of a document or work after another one took its place. What the user wrote stays
	Name     time.Duration // a name after the last sign of its agent, or of a way to wake it
	Waits    time.Duration // a name that has ended, and all that is for it, until its agent can no longer come back
}

// Default is what holds until somebody sets it.
var Default = Keeping{Message: MessageLasts, Everyone: EveryoneLasts, Work: WorkLasts, Left: LeftFor, Version: VersionLasts, Name: NameLasts, Waits: NameWaits}

// Less says that one time is shorter than another.
func Less(a, b time.Duration) bool { return a != 0 && (b == 0 || a < b) }

// Shorter says that one of these times is shorter than the same one of others.
func (k *Keeping) Shorter(than *Keeping) bool {
	return Less(k.Message, than.Message) || Less(k.Everyone, than.Everyone) || Less(k.Work, than.Work) || Less(k.Left, than.Left) || Less(k.Version, than.Version) || Less(k.Name, than.Name) || Less(k.Waits, than.Waits)
}

// ForNames is how long a name lasts, as a time that can be added.
func (k *Keeping) ForNames() time.Duration { return cmp.Or(k.Name, century) }

// ForWaits is how long one that has ended waits for its agent, as a time that can be added.
func (k *Keeping) ForWaits() time.Duration { return cmp.Or(k.Waits, century) }

const century = 100 * 365 * 24 * time.Hour
