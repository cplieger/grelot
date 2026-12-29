package rule

import (
	"cmp"
	"time"
)

// Root is what the end of a root hangs on. All that lies in it counts.
type Root struct {
	Finished time.Time // the last of its work was finished, zero without any
	Opened   time.Time // somebody last opened it
	Said     time.Time // the last word in it, the end of a question to agents too
	Unread   []Unread  // those it is private to who have not read all of it
	Keep     time.Duration
	Document bool // it is one that was not dropped
	Holds    bool // such a document lies in it
	Dropped  bool // a document lies in it that was dropped
	// Unfinished: open work or an open question lies in it.
	Unfinished bool
}

// Unread is one a root waits for.
type Unread struct {
	Until time.Time // when the agent can no longer come back, zero while it is there
}

// Ends is when a root ends. It is false while nothing says so.
func (r Root) Ends() (end time.Time, ends bool) {
	switch {
	case r.Unfinished, r.Document:
		return time.Time{}, false
	case !r.Finished.IsZero():
		return later(r.Finished, r.Opened).Add(WorkLasts), true
	case r.Holds:
		return time.Time{}, false
	}
	end = r.Said.Add(cmp.Or(r.Keep, MessageLasts))
	if r.Dropped { // until then it can be brought back
		end = later(end, r.Said.Add(MessageLasts))
	}
	for _, u := range r.Unread {
		if u.Until.IsZero() {
			return time.Time{}, false
		}
		end = later(end, u.Until)
	}
	return end, true
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
