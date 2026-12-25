//go:build linux

package talk

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/process/measure"
)

func TestNumbers(t *testing.T) {
	inRoom(t, func(t *testing.T, r *room) {
		ctx := t.Context()
		reg := measure.New("grelot", "v2", slog.New(slog.DiscardHandler))
		r.Numbers(reg)
		r.join("ann")
		r.join("bob", "/workspace/shop")
		if _, err := r.Register(ctx, who("eve"), &Registration{Name: "eve", About: "x", Lease: time.Minute}); err != nil {
			t.Fatal(err)
		}
		r.send("ann", Draft{Path: "/workspace/shop", Body: "red"})
		r.send("ann", Draft{To: []string{"bob", "eve"}, Body: "you"})
		one, _ := r.open("ann", "one", NewTask{})
		r.open("ann", "idea", NewTask{Draft: true})
		if _, _, err := r.Give(ctx, who("ann"), one.ID, "bob"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if s, err := r.wait("bob", time.Minute); s == nil || err != nil {
			t.Fatalf("the signal: %+v, %v", s, err)
		}
		rec := httptest.NewRecorder()
		reg.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/metrics", http.NoBody))
		for _, want := range []string{
			`grelot_messages_total{kind="post"} 3`, `grelot_messages_total{kind="direct"} 1`, `grelot_messages_total{kind="note"} 1`, `grelot_messages_total{kind="vote"} 0`,
			"grelot_wakes_total 5", "grelot_signals_total 1", "grelot_unheard_total 0",
			`grelot_agents{state="listens"} 1`, `grelot_agents{state="silent"} 1`, `grelot_agents{state="asleep"} 1`,
			`grelot_tasks{state="open"} 1`, `grelot_tasks{state="draft"} 1`, "grelot_text_limit_bytes 2.68435456e+08", `grelot_read_ok{numbers="talk"} 1`,
		} {
			if !strings.Contains(rec.Body.String(), want+"\n") {
				t.Errorf("the page misses %q", want)
			}
		}
		if t.Failed() {
			t.Log(rec.Body.String())
		}
	})
}
