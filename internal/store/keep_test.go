//go:build linux

package store_test

import (
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) keep(by string, id int64, d time.Duration) (store.Posted, error) {
	return c.Change(c.t.Context(), store.Edit{By: c.by(by), Item: id, Keep: d})
}

// "`--keep` for a message that lies in no other one, by its author, at any time."
func TestKeep(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
	said := c.now()
	c.forward(2 * time.Hour)
	p, err := c.keep("ann", id, 14*day)
	ok(t, err)
	if want := said.Add(14 * day); !c.ends(id).Equal(want) || len(p.Woken)+len(p.Quiet) != 0 {
		t.Errorf("it ends at %v and is heard by %+v, want %v and nobody: how long it stays is no word", c.ends(id), p, want)
	}
	inside, document := c.post("ann", store.Where{Inside: id}, "").Item.ID, c.document("ann", atX, "").ID
	unknown := store.Facts{Field: "keep_ms", Problem: errcode.FieldUnknown}
	for name, b := range map[string]struct {
		by   string
		item int64
		code errcode.Code
		says store.Facts
	}{
		"what lies in another one": {"ann", inside, store.Invalid, unknown},
		"a document":               {"ann", document, store.Invalid, unknown},
		"what somebody else wrote": {"eve", id, store.NotYours, store.Facts{Name: "ann"}},
	} {
		_, err := c.keep(b.by, b.item, day)
		t.Log(name)
		says(t, err, b.code, b.says)
	}
	_, err = c.keep("ann", id, -day)
	says(t, err, store.Invalid, store.Facts{Field: "keep_ms", Problem: errcode.FieldMalformed})

	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: inside, Keep: 5 * day, To: store.Spot{Path: "/workspace/y"}})
	ok(t, err)
	if want := c.now().Add(5 * day); !c.ends(inside).Equal(want) {
		t.Errorf("moved to a path with a time of its own, it ends at %v, want %v", c.ends(inside), want)
	}
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: inside, Keep: 5 * day, To: store.Spot{Item: id}})
	says(t, err, store.Invalid, unknown)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Keep: day, Document: true})
	says(t, err, store.Invalid, unknown)
}

// "What is sent to everybody stays seven days, or --keep."
func TestEnds_everyone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", store.Where{Everyone: true}, "").Item.ID
	if got := c.ends(id); !got.Equal(c.now().Add(7 * day)) {
		t.Errorf("it ends %v, want a week later", got)
	}
	if _, err := c.keep("ann", id, day); err != nil || !c.ends(id).Equal(c.now().Add(day)) {
		t.Errorf("it ends %v, %v, want a day later", c.ends(id), err)
	}
}
