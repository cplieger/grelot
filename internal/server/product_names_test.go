package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// failingNames is a product file's Identities whose every Names read
// fails, as one whose request ended after a write committed.
type failingNames struct{ Identities }

func (failingNames) Names(context.Context, []ids.Identity) (map[ids.Identity]store.Named, error) {
	return nil, errors.New("store: request ended")
}

// TestProductWritesReadNoNamesAfterTheCommit fails every Names read once
// ada and bob are registered: the task and message writes below still
// answer over the product file, under the names they read in their write.
func TestProductWritesReadNoNamesAfterTheCommit(t *testing.T) {
	ps := newProductServer(t).people(t)
	ps.stores.Identities = failingNames{ps.stores.Identities}
	ps.restart(t)
	rec := ps.call(t, asAda, http.MethodPost, "/api/tasks", map[string]any{"title": "names", "path": "/workspace/x", "own": true})
	task := decode[TaskRow](t, rec)
	if rec.Code != http.StatusCreated || task.Owner == nil || task.Owner.Name != "ada" {
		t.Fatalf("the create answered %d %s, want 201 owned by ada", rec.Code, rec.Body)
	}
	for _, w := range []struct {
		body  any
		who   string
		verb  string
		owner wire.Name
		last  wire.Name
	}{
		{who: asAda, verb: "give", body: map[string]any{"to": "bob"}, owner: "bob"},
		{who: asAda, verb: "wait", owner: "bob"},
		{who: asBob, verb: "release", last: "bob"},
		{who: asBob, verb: "take", body: map[string]any{"start": true}, owner: "bob"},
	} {
		rec := ps.call(t, w.who, http.MethodPost, taskURL(task.ID, w.verb), w.body)
		got := decode[TaskRow](t, rec)
		switch {
		case rec.Code != http.StatusOK:
			t.Errorf("%s answered %d %s, want 200", w.verb, rec.Code, rec.Body)
		case w.owner != "" && (got.Owner == nil || got.Owner.Name != w.owner):
			t.Errorf("%s answered owner %+v, want %s", w.verb, got.Owner, w.owner)
		case w.last != "" && (got.LastOwner == nil || got.LastOwner.Name != w.last):
			t.Errorf("%s answered last owner %+v, want %s", w.verb, got.LastOwner, w.last)
		}
	}
	rec = ps.call(t, asAda, http.MethodPost, "/api/posts", postBody(rule.WakeNone))
	if rec.Code != http.StatusCreated {
		t.Fatalf("the post answered %d %s", rec.Code, rec.Body)
	}
	ref := decode[PostAnswer](t, rec).Ref
	for _, w := range []struct {
		body   any
		method string
		target string
		who    string
	}{
		{method: http.MethodPost, target: "/api/posts/" + strconv.FormatInt(int64(ref.ID), 10) + "/replace", who: asAda, body: map[string]any{"subject": "s2", "body": "b2"}},
		{method: http.MethodPost, target: "/api/posts/" + strconv.FormatInt(int64(ref.ID), 10) + "/retract", who: asAda},
	} {
		rec := ps.call(t, w.who, w.method, w.target, w.body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"ada","id":2,"registered":true`) {
			t.Errorf("%s answered %d %s, want 200 naming ada", w.target, rec.Code, rec.Body)
		}
	}
}
