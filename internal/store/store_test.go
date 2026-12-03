package store

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/wire"
)

// TestRowsStoreNoName pins the id-keyed rule: no row holds an identity's
// name, so a rename never leaves an old name behind.
func TestRowsStoreNoName(t *testing.T) {
	rows := []reflect.Type{
		reflect.TypeFor[PostWrite](), reflect.TypeFor[Message](), reflect.TypeFor[Conversation](),
		reflect.TypeFor[Receipt](), reflect.TypeFor[Follow](), reflect.TypeFor[Reservation](),
		reflect.TypeFor[Task](), reflect.TypeFor[TaskCreate](), reflect.TypeFor[TaskPatch](),
		reflect.TypeFor[TaskQuery](), reflect.TypeFor[Target](), reflect.TypeFor[HistoryQuery](),
	}
	name := reflect.TypeFor[wire.Name]()
	for _, row := range rows {
		t.Run(row.Name(), func(t *testing.T) {
			for f := range row.Fields() {
				typ := f.Type
				if typ.Kind() == reflect.Slice {
					typ = typ.Elem()
				}
				if typ == name || typ.Kind() == reflect.String && strings.Contains(strings.ToLower(f.Name), "name") {
					t.Errorf("%s.%s (%s) stores a name", row.Name(), f.Name, f.Type)
				}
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
