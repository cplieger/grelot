package rule

import "time"

// Rearm is what a replace does to one delivery of the post: a read
// delivery is made unread again, and woken again when it woke at posting;
// an unread one is left as it is, so its reader reads only the
// replacement.
func Rearm(read, woken bool) (rearm, wake bool) {
	return read, read && woken
}

// AckMarks reports whether an ack of a page whose read saw every commit
// stamped up to head marks the post's delivery read: a post whose latest
// replace was committed with a stamp after head, which that read could not
// see, stays unread.
func AckMarks(replacedStamp, head time.Time) bool {
	return !replacedStamp.After(head)
}
