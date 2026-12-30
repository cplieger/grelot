//go:build linux

package server

import (
	"context"
	"net/http"
	"strconv"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// What becomes of a wake.
const (
	wakeGiven  = "given"
	wakeAgain  = "again"
	wakeSilent = "silent"
)

// numbers are what /metrics says. None of them names an agent, a path or an item.
type numbers struct {
	all      *measure.Registry
	calls    *measure.LabeledCounter
	duration *measure.LabeledHistogram
	wakes    *measure.LabeledCounter
	passed   *measure.Gauge
}

func newNumbers(s *Server, version string) *numbers {
	n := &numbers{
		all:      measure.NewRegistry("grelot"),
		calls:    measure.NewLabeledCounter("http_requests_total", "Calls, by route and status.", measure.UnitCount, []string{"route", "code"}),
		duration: measure.NewLabeledHistogram("http_request_duration_seconds", "How long calls took, by route.", measure.UnitSeconds, []string{"route"}),
		wakes: measure.NewLabeledCounter("wakes_total", "Wakes that were given to a watcher, those that did not arrive and were given again, and those that brought no reaction.", measure.UnitCount,
			[]string{"outcome"}, measure.WithSeed([]string{wakeGiven}, []string{wakeAgain}, []string{wakeSilent})),
		passed: measure.NewGauge("clock_last_success_timestamp_seconds", "Unix time of the last minute in which names and messages were looked through.", measure.UnitSeconds),
	}
	build := measure.NewInfo("build_info", "Always 1, labelled with the running version.", []string{"version"})
	agents := measure.NewGaugeDesc("agents", "Agents that are there, by whether a message can wake them.", measure.UnitCount, []string{"state"})
	n.all.MustRegister(n.calls, n.duration, n.wakes, n.passed, build, measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		if s.store == nil {
			return nil
		}
		all, err := s.store.Who(ctx, rule.User, store.Filter{})
		idle := 0
		for i := range all {
			if !all[i].Idle.IsZero() {
				idle++
			}
		}
		if err == nil {
			e.Emit(agents, float64(idle), "idle")
			e.Emit(agents, float64(len(all)-idle), "awake")
		}
		return err
	}, agents))
	build.Set(version)
	return n
}

// Metrics serves the numbers.
func (s *Server) Metrics() http.Handler { return s.numbers.all.Handler() }

// called counts a call by its route.
func (n *numbers) called(m httpserver.RequestMetric) {
	n.calls.Inc(m.Path, strconv.Itoa(m.Status))
	n.duration.Observe(m.Latency.Seconds(), m.Path)
}
