//go:build fixture

package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// listRow is one List row as the paging tests read it: how to add one
// row to its list, and where an item carries its id.
type listRow struct {
	add    func(t *testing.T, h *taskHarness, n int)
	id     func(item map[string]any) float64
	target string
	as     string
}

func itemID(item map[string]any) float64 { return item["id"].(float64) }

// refID is the id of a message row's ref.
func refID(item map[string]any) float64 { return itemID(item["ref"].(map[string]any)) }

var listRows = map[string]listRow{
	"history.list": {
		target: "/api/v1/history", as: asAda, id: refID,
		add: func(_ *testing.T, h *taskHarness, n int) {
			h.msg.mu.Lock()
			defer h.msg.mu.Unlock()
			h.msg.extra = append(h.msg.extra, store.Message{
				ID: wire.MessageID(100 + n), Thread: 7, Sender: 3, Subject: "s", Body: "b", Wake: "none",
				Target: store.Target{Kind: "path", Path: "/workspace/x"}, At: time.Unix(int64(100+n), 0).UTC(),
			})
		},
	},
	"inbox.list": {
		target: "/api/v1/inbox", as: asAda, id: refID,
		add: func(_ *testing.T, h *taskHarness, n int) {
			h.msg.mu.Lock()
			defer h.msg.mu.Unlock()
			m := msgs()[0]
			m.ID = wire.MessageID(100 + n)
			h.msg.extra = append(h.msg.extra, m)
		},
	},
	"conversations.list": {
		target: "/api/v1/conversations", as: asAda,
		id: func(item map[string]any) float64 { return item["thread"].(map[string]any)["id"].(float64) },
		add: func(_ *testing.T, h *taskHarness, n int) {
			h.msg.mu.Lock()
			defer h.msg.mu.Unlock()
			m := msgs()[0]
			m.Thread = wire.ThreadID(100 + n)
			h.msg.threads = append(h.msg.threads, store.Conversation{Thread: m.Thread, Last: m, Target: m.Target})
		},
	},
	"reservations.list": {
		target: "/api/v1/reservations", as: asAda, id: itemID,
		add: func(t *testing.T, h *taskHarness, n int) {
			body := map[string]any{"path": fmt.Sprintf("/workspace/x%d", n), "reason": "r", "ttl_ms": 600_000}
			if rec := h.serve(keyed(req(t, http.MethodPost, "/api/v1/reservations", "key k1", "s-ada", body), fmt.Sprint("r", n))); rec.Code != http.StatusCreated {
				t.Fatalf("reserve: %d %s", rec.Code, rec.Body)
			}
		},
	},
	"tasks.list": {
		target: "/api/v1/tasks", as: asAda, id: itemID,
		add: func(t *testing.T, h *taskHarness, n int) { h.create(t, map[string]any{"title": fmt.Sprint("t", n)}) },
	},
	"projects.list": {
		target: "/api/v1/projects", as: asAda, id: itemID,
		add: func(t *testing.T, h *taskHarness, n int) {
			body := map[string]any{"name": fmt.Sprint("p", n), "paths": []string{"/workspace/grelot"}}
			if rec := h.call(t, asAda, http.MethodPost, "/api/v1/projects", body); rec.Code != http.StatusCreated {
				t.Fatalf("project: %d %s", rec.Code, rec.Body)
			}
		},
	},
	"identities.list": {
		target: "/api/v1/identities", as: asUser, id: itemID,
		add: func(t *testing.T, h *taskHarness, n int) {
			r := req(t, http.MethodPost, "/api/v1/register", fmt.Sprint("key n", n), fmt.Sprint("s-n", n), registerBody(fmt.Sprint("n", n), ""))
			if rec := h.serve(r); rec.Code != http.StatusCreated {
				t.Fatalf("register: %d %s", rec.Code, rec.Body)
			}
		},
	},
}

// page reads one page of row's list, from cursor when it is not empty.
func (row listRow) page(t *testing.T, h *taskHarness, cursor string) httpwire.List[map[string]any] {
	t.Helper()
	target := row.target + "?limit=2"
	if cursor != "" {
		target += "&cursor=" + cursor
	}
	rec := h.call(t, row.as, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, rec.Code, rec.Body)
	}
	return decode[httpwire.List[map[string]any]](t, rec)
}

func (row listRow) ids(l httpwire.List[map[string]any]) []float64 {
	out := make([]float64, 0, len(l.Items))
	for _, it := range l.Items {
		out = append(out, row.id(it))
	}
	return out
}

// newListHarness answers a harness whose list for name holds at least n
// rows, and the count it holds.
func newListHarness(t *testing.T, name string, n int) (*taskHarness, listRow, int) {
	t.Helper()
	h := newTaskHarness(t)
	row := listRows[name]
	if name == "conversations.list" {
		h.msg.threads = []store.Conversation{}
	}
	start := 0
	switch name {
	case "history.list":
		start = 5 // the fake holds five messages
	case "inbox.list":
		start = 2 // two of them unread
	case "identities.list":
		start = 1 // the fake holds ada
	}
	for i := start; i < n; i++ {
		row.add(t, h, i)
	}
	return h, row, max(start, n)
}

// API-F5: every List row's caller walks more than one page forward and
// back, and a row added between two pages is answered once, in order,
// with nothing repeated or skipped.
func TestListPaging(t *testing.T) {
	tb, err := Table()
	if err != nil {
		t.Fatal(err)
	}
	for i := range tb.Endpoints {
		if ep := &tb.Endpoints[i]; ep.List && listRows[ep.Name].target == "" {
			t.Errorf("List row %s has no paging test", ep.Name)
		}
	}
	for name := range listRows {
		t.Run(strings.ReplaceAll(name, ".", "_")+"_walk", func(t *testing.T) {
			h, row, _ := newListHarness(t, name, 5)
			var fwd []float64
			var l httpwire.List[map[string]any]
			pages := 0
			for cursor := ""; pages == 0 || cursor != ""; cursor = l.NextCursor {
				l = row.page(t, h, cursor)
				fwd, pages = append(fwd, row.ids(l)...), pages+1
				if l.Offset != int64(2*(pages-1)) || l.Total != 5 {
					t.Errorf("page %d: offset %d total %d, want %d and 5", pages, l.Offset, l.Total, 2*(pages-1))
				}
			}
			if pages != 3 || len(fwd) != 5 || !slices.IsSorted(fwd) || len(slices.Compact(slices.Clone(fwd))) != 5 {
				t.Fatalf("forward walk read %v over %d pages, want 5 ids in order over 3", fwd, pages)
			}
			var back []float64
			for cursor := l.PrevCursor; cursor != ""; cursor = l.PrevCursor {
				l = row.page(t, h, cursor)
				back = append(row.ids(l), back...)
			}
			if !slices.Equal(back, fwd[:4]) {
				t.Errorf("backward walk read %v, want %v", back, fwd[:4])
			}
		})
		t.Run(strings.ReplaceAll(name, ".", "_")+"_insert_between_pages", func(t *testing.T) {
			h, row, held := newListHarness(t, name, 4)
			first := row.page(t, h, "")
			row.add(t, h, 50)
			got := row.ids(first)
			last := first
			for cursor := first.NextCursor; cursor != ""; cursor = last.NextCursor {
				last = row.page(t, h, cursor)
				got = append(got, row.ids(last)...)
			}
			want := held + 1
			if len(got) != want || !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != want || last.Total != int64(want) {
				t.Errorf("read %v (total %d) across the insert, want %d ids in order, each once", got, last.Total, want)
			}
		})
	}
}
