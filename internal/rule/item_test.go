package rule_test

import (
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// "Only the owner and the user change it, at any time." "The text and title of a message only
// within an hour, by its author."
func TestItem(t *testing.T) {
	byUser, byAnn, byScout := rule.Who{Agent: rule.User}, rule.Who{Agent: ann}, rule.Who{Agent: ann, Helper: "scout"}
	byEve, byJoe := rule.Who{Agent: eve}, rule.Who{Agent: eve + 100}
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	message := rule.Item{Author: byAnn, Created: now.Add(-time.Hour)}
	late := rule.Item{Author: byAnn, Created: now.Add(-time.Hour - time.Millisecond)}
	document := rule.Item{Author: byAnn, Owner: byEve.Agent, Document: true, Created: now.Add(-90 * 24 * time.Hour)}
	free := rule.Item{Author: byAnn, Document: true, Created: now.Add(-90 * 24 * time.Hour)}
	taken := rule.Item{Author: byAnn, Created: now, TakenBack: true}
	dropped := rule.Item{Author: byAnn, Dropped: true, Created: now}
	question := rule.Item{Author: byAnn, Asks: true, Created: now}
	for name, c := range map[string]struct {
		item rule.Item
		by   rule.Who
		// what becomes of changing or dropping it, moving, taking and giving
		change, move, take, give rule.No
	}{
		"one's own message":                             {message, byAnn, "", "", rule.NoDocument, rule.NoDocument},
		"what a helper wrote, for its agent":            {rule.Item{Author: byScout, Created: now}, byAnn, "", "", rule.NoDocument, rule.NoDocument},
		"what its agent wrote, for a helper":            {message, byScout, rule.NotYours, rule.NotYours, rule.NoDocument, rule.NoDocument},
		"one's own message, an hour later":              {late, byAnn, rule.HourOver, "", rule.NoDocument, rule.NoDocument},
		"somebody else's message":                       {message, byEve, rule.NotYours, rule.NotYours, rule.NoDocument, rule.NoDocument},
		"somebody else's message, for the user":         {message, byUser, rule.NotYours, rule.NotYours, rule.NoDocument, rule.NoDocument},
		"a document, for its owner":                     {document, byEve, "", "", rule.Already, ""},
		"a document, for a helper of its owner":         {document, rule.Who{Agent: byEve.Agent, Helper: "scout"}, "", "", rule.Already, ""},
		"a document, for the user":                      {document, byUser, "", "", "", ""},
		"a document, for who wrote it":                  {document, byAnn, rule.NotYours, "", rule.HasOwner, rule.NotYours},
		"a document, for anybody else":                  {document, byJoe, rule.NotYours, rule.NotYours, rule.HasOwner, rule.NotYours},
		"a document that nobody has":                    {free, byJoe, rule.NotTaken, rule.NotTaken, "", rule.NotTaken},
		"a document that nobody has, for the user":      {free, byUser, "", "", "", ""},
		"what was taken back":                           {taken, byAnn, rule.WasTakenBack, rule.WasTakenBack, rule.NoDocument, rule.NoDocument},
		"what somebody else took back":                  {taken, byEve, rule.NotYours, rule.NotYours, rule.NoDocument, rule.NoDocument},
		"one's own question, as a message":              {question, byAnn, "", "", rule.NoDocument, rule.NoDocument},
		"somebody else's question, for the user":        {question, byUser, rule.NotYours, rule.NotYours, rule.NoDocument, rule.NoDocument},
		"a document that was dropped, for who wrote it": {dropped, byAnn, rule.WasDropped, rule.WasDropped, "", rule.WasDropped},
		"a document that was dropped, for anybody":      {dropped, byJoe, rule.WasDropped, rule.WasDropped, "", rule.WasDropped},
		"a document that was dropped, for the user":     {dropped, byUser, rule.WasDropped, rule.WasDropped, "", rule.WasDropped},
	} {
		if got := c.item.Change(c.by, now); got != c.change {
			t.Errorf("%s: a change is %q, want %q", name, got, c.change)
		}
		if got := c.item.Move(c.by); got != c.move {
			t.Errorf("%s: moving is %q, want %q", name, got, c.move)
		}
		if got := c.item.Take(c.by); got != c.take {
			t.Errorf("%s: taking is %q, want %q", name, got, c.take)
		}
		if got := c.item.Give(c.by); got != c.give {
			t.Errorf("%s: giving is %q, want %q", name, got, c.give)
		}
	}
}
