package rule_test

import (
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

func TestNight(t *testing.T) {
	zone := time.FixedZone("east", 2*60*60)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, zone) }
	for name, c := range map[string]struct{ after, want time.Time }{
		"in the evening":  {at(29, 22, 0), at(30, 3, 0)},
		"after midnight":  {at(30, 2, 59), at(30, 3, 0)},
		"just then":       {at(30, 3, 0), at(31, 3, 0)},
		"on the last day": {at(31, 9, 0), time.Date(2027, 1, 1, 3, 0, 0, 0, zone)},
	} {
		if got := rule.Night(c.after); !got.Equal(c.want) {
			t.Errorf("%s: Night(%v) = %v, want %v", name, c.after, got, c.want)
		}
	}
}

// The four rules under "Lifetime" of the design.
func TestEnds(t *testing.T) {
	const day = 24 * time.Hour
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(days int) time.Time { return start.Add(time.Duration(days) * day) }
	never := time.Time{}
	for name, c := range map[string]struct {
		root rule.Root
		want time.Time
	}{
		"1: with something unfinished it does not end":  {rule.Root{Unfinished: true, Said: at(0)}, never},
		"1: nor when other work in it was finished":     {rule.Root{Unfinished: true, Finished: at(1), Said: at(0)}, never},
		"2: a document does not end":                    {rule.Root{Document: true, Said: at(0)}, never},
		"2: also when work in it was finished":          {rule.Root{Document: true, Finished: at(1), Said: at(0)}, never},
		"2: nor does what one lies in, with --keep":     {rule.Root{Document: true, Said: at(0), Keep: day}, never},
		"2: also when everybody has read it":            {rule.Root{Document: true, Said: at(0), Unread: []rule.Unread{{Until: at(1)}}}, never},
		"3: two weeks after the last work was finished": {rule.Root{Finished: at(2), Said: at(0)}, at(16)},
		"3: or after somebody last opened it":           {rule.Root{Finished: at(2), Opened: at(6), Said: at(0)}, at(20)},
		"3: or after the last word in it":               {rule.Root{Finished: at(2), Opened: at(3), Said: at(5)}, at(19)},
		"3: opened before the last of it was finished":  {rule.Root{Finished: at(6), Opened: at(2), Said: at(0)}, at(20)},
		"3: what --keep says is for a message":          {rule.Root{Finished: at(2), Keep: day, Said: at(0)}, at(16)},
		"4: a message, three days after the last word":  {rule.Root{Said: at(1)}, at(4)},
		"4: opening does not keep it":                   {rule.Root{Said: at(1), Opened: at(3)}, at(4)},
		"4: longer with --keep":                         {rule.Root{Said: at(1), Keep: 14 * day}, at(15)},
		"4: shorter with --keep":                        {rule.Root{Said: at(1), Keep: day}, at(2)},
		"4: to everybody, seven days":                   {rule.Root{Said: at(1), Everyone: true}, at(8)},
		"4: that too is shorter with --keep":            {rule.Root{Said: at(1), Everyone: true, Keep: day}, at(2)},
		"4: a dropped document can be brought back":     {rule.Root{Said: at(1), Keep: time.Minute, Dropped: true}, at(4)},
		"4: and longer where --keep says so":            {rule.Root{Said: at(1), Keep: 14 * day, Dropped: true}, at(15)},
		"4: it waits for one who has not read it":       {rule.Root{Said: at(1), Unread: []rule.Unread{{}}}, never},
		"4: or until that one can no longer come back":  {rule.Root{Said: at(1), Unread: []rule.Unread{{Until: at(9)}}}, at(9)},
		"4: with the longest of them":                   {rule.Root{Said: at(1), Unread: []rule.Unread{{Until: at(9)}, {Until: at(12)}, {Until: at(7)}}}, at(12)},
		"4: one who can still come back holds it":       {rule.Root{Said: at(1), Unread: []rule.Unread{{Until: at(9)}, {}}}, never},
		"4: one long gone does not shorten it":          {rule.Root{Said: at(1), Unread: []rule.Unread{{Until: at(0)}}}, at(4)},
	} {
		t.Run(name, func(t *testing.T) {
			got, ends := c.root.Ends(&rule.Default)
			if ends == c.want.IsZero() || !got.Equal(c.want) {
				t.Errorf("Ends() = %v, %t, want %v", got, ends, c.want)
			}
		})
	}
}
