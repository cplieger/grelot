package rule

import "time"

// Read is one delivery of a post as a replace finds it: read or not, and
// whether it woke at posting.
type Read struct {
	Read  bool
	Woken bool
}

// Rearmed is what a replace does to one delivery: Rearm clears its read so
// it is unread again, and Wake wakes its reader after the commit.
type Rearmed struct {
	Rearm bool
	Wake  bool
}

// Rearm answers, per delivery in order, what a replace does to it: a read
// delivery is re-armed, and woken only when it woke at posting; an unread
// one is left as it is, so its reader sees only the replacement.
func Rearm(ds []Read) []Rearmed {
	out := make([]Rearmed, len(ds))
	for i, d := range ds {
		out[i] = Rearmed{Rearm: d.Read, Wake: d.Read && d.Woken}
	}
	return out
}

// AckMarks reports whether an ack of a page served at servedAt marks read a
// delivery of a post last replaced at replacedAt, zero for never. A post
// replaced after the page was served stays unread, and the caller stamps
// the delivery with replacedAt, since its reader saw the earlier text.
func AckMarks(replacedAt, servedAt time.Time) bool {
	return replacedAt.IsZero() || !replacedAt.After(servedAt)
}
