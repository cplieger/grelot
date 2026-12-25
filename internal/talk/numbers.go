//go:build linux

package talk

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/go/process/measure"
)

// counts are the numbers that grow as things happen. Without them, as in a
// test, nothing is counted.
type counts struct{ sent, woken, signals, unheard *measure.Counter }

func (c *counts) message(kind Kind, wakes int) {
	if c != nil {
		c.sent.Add(1, string(kind))
		c.woken.Add(float64(wakes))
	}
}

func (c *counts) signal() {
	if c != nil {
		c.signals.Add(1)
	}
}

func (c *counts) deaf() {
	if c != nil {
		c.unheard.Add(1)
	}
}

// Numbers gives reg what Prometheus reads of the talk. Call it once, before
// the first call is served.
func (t *Talk) Numbers(reg *measure.Registry) {
	t.counts = &counts{
		sent:    reg.Counter("messages_total", "Messages stored, by kind. A note is grelot's own word.", measure.Label{Name: "kind", Values: Kind("").Values()}),
		woken:   reg.Counter("wakes_total", "Boxes a message was put into to wake its agent."),
		signals: reg.Counter("signals_total", "Signals given to watchers, reminders too."),
		unheard: reg.Counter("unheard_total", "Sessions that did nothing after a signal."),
	}
	here := reg.Gauge("agents", "Agents that have a name: a watcher wakes them, nothing does, or their name sleeps.", measure.Label{Name: "state", Values: []string{"listens", "silent", "asleep"}})
	open := reg.Gauge("tasks", "Tasks that are not closed, by state.", measure.Label{Name: "state", Values: []string{string(stateOpen), string(stateDraft)}})
	text := reg.Gauge("text_bytes", "Text of all messages the store keeps.")
	most := reg.Gauge("text_limit_bytes", "How much text it keeps at most: then new messages are refused.")
	most.Set(maxStored)
	reg.Read("talk", func(ctx context.Context) error {
		return t.DB.View(ctx, func(r *bolttable.ReadTx) error {
			states, err := t.states(r)
			if err != nil {
				return err
			}
			for state, n := range states {
				here.Set(n, state)
			}
			todo, err := unclosed(r)
			if err != nil {
				return err
			}
			for state, n := range todo {
				open.Set(n, string(state))
			}
			stored, err := textBytes.Total(r)
			text.Set(float64(stored))
			return err
		})
	})
}

// unclosed counts the open tasks and the drafts.
func unclosed(r *bolttable.ReadTx) (map[State]float64, error) {
	out := map[State]float64{stateOpen: 0, stateDraft: 0}
	err := tasks.Scan(r, bolttable.Range{}, func(_ uint64, t *task) (bool, error) {
		if !t.closed() {
			out[t.State]++
		}
		return true, nil
	})
	return out, err
}

// states counts the agents that have a box, by what wakes them.
func (t *Talk) states(r *bolttable.ReadTx) (map[string]float64, error) {
	now, out := time.Now(), map[string]float64{"listens": 0, "silent": 0, "asleep": 0}
	err := agents.Scan(r, bolttable.Range{}, func(id uint64, a *agent) (bool, error) {
		listens, _ := t.Watched(id)
		switch {
		case !a.here(now):
		case !a.awake(now):
			out["asleep"]++
		case listens:
			out["listens"]++
		default:
			out["silent"]++
		}
		return true, nil
	})
	return out, err
}
