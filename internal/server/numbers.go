//go:build linux

package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// Why a post was refused.
const (
	refusedFull  = "store_full"
	refusedRate  = "rate_limited"
	refusedScope = "scope" // it answers what is not there for its author, or calls somebody who cannot read it
)

// numbers are what /metrics says. None of them names an agent, a path or an item.
type numbers struct {
	all      *measure.Registry
	calls    *measure.LabeledCounter
	duration *measure.LabeledHistogram
	posts    *measure.LabeledCounter
	refused  *measure.LabeledCounter
	replayed *measure.Counter
	nudges   *measure.LabeledCounter
	delay    *measure.LabeledHistogram
	silent   *measure.Counter
	pushes   *measure.LabeledCounter
	passed   *measure.Gauge
	failed   *measure.Counter
	deadline *measure.Gauge
}

func newNumbers(s *Server, version string, look func(context.Context) ([]health.Condition, map[string][]string, error), errs *measure.LabeledCounter) *numbers {
	count, seconds := measure.UnitCount, measure.UnitSeconds
	ways := measure.WithValues("via", viaWatcher, viaPush, viaHook, viaInbox)
	n := &numbers{
		all:      measure.NewRegistry("grelot"),
		calls:    measure.NewLabeledCounter("http_requests_total", "Calls, by method, route and status, and by the code of what refused them before their handler.", count, []string{"method", "route", byCode, "refusal"}, measure.WithSeed(refusedSignIns()...)),
		duration: measure.NewLabeledHistogram("http_request_duration_seconds", "How long calls took, by method and route.", seconds, []string{"method", "route"}),
		posts:    measure.NewLabeledCounter("posts_total", "Posts, by what they were then. What came inside one is not counted.", count, []string{labelKind}, measure.WithValues(labelKind, kindMessage, kindAnswer, kindQuestion, kindWork, kindDocument)),
		refused:  measure.NewLabeledCounter("posts_refused_total", "Posts that were refused, by reason.", count, []string{labelReason}, measure.WithValues(labelReason, refusedFull, refusedRate, refusedScope)),
		replayed: measure.NewCounter("writes_replayed_total", "Calls that were sent again and got their first answer, changing nothing.", count),
		nudges:   measure.NewLabeledCounter("nudges_total", "Times that an agent was woken, by the way and by whether it was the first time for the same.", count, []string{"via", "attempt"}, ways, measure.WithValues("attempt", attemptFirst, attemptRepeat)),
		delay:    measure.NewLabeledHistogram("nudge_delay_seconds", "Time from the oldest that woke an agent to its waking, by the way.", seconds, []string{"via"}, ways, measure.WithBuckets(measure.APIBuckets())),
		silent:   measure.NewCounter("nudges_unanswered_total", "Wakes to which an agent did not react.", count),
		pushes:   measure.NewLabeledCounter("push_sends_total", "Wakes that were sent to a tool by its API, each try, by what it said.", count, []string{"outcome"}, measure.WithValues("outcome", webhook.Accepted.String(), webhook.Again.String(), webhook.Never.String())),
		passed:   measure.NewGauge("clock_last_success_timestamp_seconds", "Unix time of the last round of the clock that did all that was due.", seconds),
		failed:   measure.NewCounter("clock_failures_total", "Rounds of the clock that did not do all that was due.", count),
		deadline: measure.NewGauge("clock_deadline_timestamp_seconds", "Unix time by which the next round of the clock has to be over.", seconds),
	}
	build := measure.NewInfo("build_info", "Always 1, labelled with the running version.", []string{"version"})
	n.all.MustRegister(n.calls, n.duration, n.posts, n.refused, n.replayed, n.nudges, n.delay, n.silent, n.pushes, n.passed, n.failed, n.deadline, errs, build, s.stock(), sqlitestore.Metrics(s.files), s.backups.Metrics(), troubles(look))
	build.Set(version)
	return n
}

// refusedSignIns are the series that the alarm about them reads. They are there from the start, or the first burst of them would be no
// increase.
func refusedSignIns() (all [][]string) {
	for _, step := range []string{"password", "code"} {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
			all = append(all, []string{http.MethodPost, prefix + "/auth/login/" + step, strconv.Itoa(status), ""})
		}
	}
	return all
}

// stock reads how much there is, at each look.
func (s *Server) stock() *measure.Collector {
	identities := measure.NewGaugeDesc("identities", "Agents that are there: dormant while nothing can wake them, else live.", measure.UnitCount, []string{labelState})
	online := measure.NewGaugeDesc("identities_online", "Agents for which a watcher waits, or did in the last 90 seconds, or that the server wakes by their tool.", measure.UnitCount, nil)
	items := measure.NewGaugeDesc(nameItems, "Items that are there, by what they are and how they stand.", measure.UnitCount, []string{labelKind, labelState})
	unowned := measure.NewGaugeDesc("work_unowned", "Work that is to be done and that nobody has. An idea is not.", measure.UnitCount, nil)
	asked := measure.NewGaugeDesc("questions_to_user", "Questions to the user that wait for an answer.", measure.UnitCount, nil)
	unread := measure.NewGaugeDesc("unread_backlog", "What wakes agents that are there, and is unread.", measure.UnitCount, nil)
	oldest := measure.NewGaugeDesc("unread_oldest_seconds", "Age of the oldest of that, 0 with none.", measure.UnitSeconds, nil)
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		if s.store == nil {
			return nil
		}
		all, err := s.store.Who(ctx, rule.User, store.Filter{})
		if err != nil {
			return err
		}
		c, err := s.store.Count(ctx)
		if err != nil {
			return err
		}
		dormant := 0
		for i := range all {
			if !all[i].Idle.IsZero() {
				dormant++
			}
		}
		e.Emit(identities, float64(len(all)-dormant), "live")
		e.Emit(identities, float64(dormant), "dormant")
		e.Emit(online, float64(s.sessions.online()))
		for _, i := range c.Items {
			e.Emit(items, float64(i.N), i.Kind, i.State)
		}
		e.Emit(unowned, float64(c.Unowned))
		e.Emit(asked, float64(c.Questions))
		e.Emit(unread, float64(c.Unread))
		age := 0.0
		if !c.Oldest.IsZero() {
			age = s.now().Sub(c.Oldest).Seconds()
		}
		e.Emit(oldest, age)
		return nil
	}, identities, online, items, unowned, asked, unread, oldest)
}

// troubles are the conditions that a look finds, each 1 while it lasts.
func troubles(look func(context.Context) ([]health.Condition, map[string][]string, error)) *measure.Collector {
	is := measure.NewGaugeDesc("condition", "1 while the condition with this code and id lasts, 0 otherwise.", measure.UnitNone, []string{byCode, "id"})
	return measure.NewCollector(func(ctx context.Context, e *measure.Emitter) error {
		all, ids, err := look(ctx)
		for _, c := range codes.Series(all, ids) {
			v := 0.0
			if c.Active {
				v = 1
			}
			e.Emit(is, v, c.Code, c.ID)
		}
		return err
	}, is)
}

// look has the conditions with the names of the files they can be about.
func (s *Server) look(ctx context.Context) (all []health.Condition, ids map[string][]string, err error) {
	all, _ = s.Conditions(ctx) // what could not be asked is a condition itself, and the round of the clock logs it
	ids = map[string][]string{"store_file": {store.FileName, store.PeopleName}}
	ids["settings_section"] = slices.Clone(s.ofSignIn)
	if s.store != nil {
		ids["settings_section"] = append(ids["settings_section"], s.store.Settings().All.Names()...)
		_, ids["connection"], _ = s.ofConnections(ctx)
	}
	for i := range all {
		if of := all[i].Code; of == condTemplate {
			ids["connection_file"] = append(ids["connection_file"], all[i].ID)
		}
	}
	return all, ids, nil
}

// Metrics serves the numbers.
func (s *Server) Metrics() http.Handler { return s.numbers.all.Handler() }

// called counts a call by its route.
func (n *numbers) called(m httpserver.RequestMetric) {
	n.calls.Inc(m.Method, m.Path, strconv.Itoa(m.Status), string(m.Refusal))
	n.duration.Observe(m.Latency.Seconds(), m.Method, m.Path)
}

// due notes by when the next round has to be over.
func (n *numbers) due(by time.Time) { n.deadline.Set(float64(by.Unix())) }

// round notes how a round of the clock went.
func (n *numbers) round(now time.Time, well bool) {
	if !well {
		n.failed.Inc()
		return
	}
	n.passed.Set(float64(now.Unix()))
}

// keptAnswers are those of the store, and count each that is given out again. Without a store there are none, and the handler says
// so.
type keptAnswers struct {
	httpwire.IdempotencyStore
	s *Server
}

// Load is that of the store.
func (a keptAnswers) Load(ctx context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	if a.s.store == nil {
		return httpwire.KeptAnswer{}, false, nil
	}
	kept, found, err := a.IdempotencyStore.Load(ctx, k)
	if found {
		a.s.numbers.replayed.Inc()
	}
	return kept, found, err
}

// Confirm is that of the store.
func (a keptAnswers) Confirm(ctx context.Context, k httpwire.IdempotencyKey, answer httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	if a.s.store == nil {
		return httpwire.KeptAnswer{}, false, nil
	}
	return a.IdempotencyStore.Confirm(ctx, k, answer, insert)
}
