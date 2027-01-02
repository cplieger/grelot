package rule

import (
	"cmp"
	"time"
)

// Root is what the end of a root hangs on. All that lies in it counts.
type Root struct {
	Finished time.Time // the last of its work was finished, zero without any
	Opened   time.Time // somebody last opened it
	Said     time.Time // the last word in it. Posting, moving, answering, closing and dropping are words
	Unread   []Unread  // those it is private to who have not read all of it
	Keep     time.Duration
	Everyone bool // it was sent to everybody
	Document bool // it is one that was not dropped, or such a one lies in it and in no work
	Dropped  bool // a document lies in it that was dropped
	// Unfinished: open work or an open question lies in it.
	Unfinished bool
}

// Unread is one a root waits for.
type Unread struct {
	Until time.Time // when the agent can no longer come back, zero while it is there
}

// Wait has the names that have ended wait so much longer for their agents.
func (r *Root) Wait(by time.Duration) {
	for i := range r.Unread {
		if u := &r.Unread[i]; !u.Until.IsZero() {
			u.Until = u.Until.Add(by)
		}
	}
}

// From is when the time of a root began that runs until its end.
func (r Root) From() time.Time {
	if r.Finished.IsZero() {
		return r.Said
	}
	return later(later(r.Finished, r.Opened), r.Said)
}

// Ends is when a root ends. It is false while nothing says so.
func (r Root) Ends(k *Keeping) (end time.Time, ends bool) {
	switch {
	case r.Unfinished, r.Document:
		return time.Time{}, false
	case !r.Finished.IsZero():
		return r.From().Add(k.Work), k.Work != 0
	}
	lasts := k.Message
	if r.Everyone {
		lasts = k.Everyone
	}
	lasts = cmp.Or(r.Keep, lasts)
	if lasts == 0 || r.Dropped && k.Message == 0 {
		return time.Time{}, false
	}
	end = r.Said.Add(lasts)
	if r.Dropped { // until then it can be brought back
		end = later(end, r.Said.Add(k.Message))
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
