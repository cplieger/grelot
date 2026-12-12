package store

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// TestRowsStoreNoName pins the id-keyed rule: no row holds an identity's
// name, so a rename never leaves an old name behind. A request names an
// identity only in the fields its store resolves inside its transaction.
func TestRowsStoreNoName(t *testing.T) {
	rows := []reflect.Type{
		reflect.TypeFor[PostWrite](), reflect.TypeFor[Message](), reflect.TypeFor[Conversation](),
		reflect.TypeFor[Receipt](), reflect.TypeFor[Follow](), reflect.TypeFor[Reservation](),
		reflect.TypeFor[Task](), reflect.TypeFor[TaskCreate](), reflect.TypeFor[TaskUpdate](),
		reflect.TypeFor[TaskQuery](), reflect.TypeFor[Target](), reflect.TypeFor[HistoryQuery](),
		reflect.TypeFor[Notice](), reflect.TypeFor[Posted](), reflect.TypeFor[Renamed](),
	}
	resolved := map[string]bool{
		"PostWrite.To": true, "PostWrite.Names": true, "PostWrite.NotifyRead": true,
		"TaskUpdate.Owner": true, "TaskQuery.Blocking": true,
		"Posted.Unmatched": true, "Renamed.Name": true,
	}
	name := reflect.TypeFor[wire.Name]()
	for _, row := range rows {
		t.Run(row.Name(), func(t *testing.T) {
			for f := range row.Fields() {
				typ := f.Type
				if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Pointer {
					typ = typ.Elem()
				}
				holds := typ == name || typ.Kind() == reflect.String && strings.Contains(strings.ToLower(f.Name), "name")
				if holds != resolved[row.Name()+"."+f.Name] {
					t.Errorf("%s.%s (%s): holds a name %v, want %v", row.Name(), f.Name, f.Type, holds, !holds)
				}
			}
		})
	}
}

// TestMessageRef pins how a stored message is referenced: a poll is a
// poll wherever it is posted, a root in announce an announcement, and a
// ballot or status post on a poll in announce a post.
func TestMessageRef(t *testing.T) {
	announce := Target{Kind: rule.ThreadAnnounce}
	none := About{Kind: rule.AboutNone}
	poll := About{Kind: rule.AboutPoll, ID: 10560}
	cases := map[string]struct {
		m    Message
		want wire.MessageKind
	}{
		"poll in announce":       {Message{Target: announce, About: none, Poll: &Poll{}}, wire.MessagePoll},
		"poll in a path":         {Message{Target: Target{Kind: rule.ThreadPath, Path: "/workspace/a"}, About: none, Poll: &Poll{}}, wire.MessagePoll},
		"announcement":           {Message{Target: announce, About: none}, wire.MessageAnnouncement},
		"ballot in announce":     {Message{Target: announce, About: poll, Choice: "A"}, wire.MessagePost},
		"poll_reached":           {Message{Target: announce, About: poll, Status: rule.StatusPollReached}, wire.MessagePost},
		"poll_closed":            {Message{Target: announce, About: poll, Status: rule.StatusPollClosed}, wire.MessagePost},
		"path post":              {Message{Target: Target{Kind: rule.ThreadPath, Path: "/workspace/a"}, About: none}, wire.MessagePost},
		"comment on a path post": {Message{Target: Target{Kind: rule.ThreadPath, Path: "/workspace/a"}, About: About{Kind: rule.AboutPost, ID: 7}}, wire.MessagePost},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			c.m.ID = 11
			if got := c.m.Ref(); got != (wire.MessageRef{Kind: c.want, ID: 11}) {
				t.Errorf("Ref() = %v, want %s:11", got, c.want)
			}
		})
	}
}

func TestTaskRule(t *testing.T) {
	task := Task{State: "open", Owner: 7, Current: true, NeedsDone: true}
	r := task.Rule()
	if r.State != task.State || r.Owner != 7 || !r.Current || !r.NeedsDone {
		t.Errorf("Rule() = %+v, want the row's state, owner, current and needs-done", r)
	}
}
