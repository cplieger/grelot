package server

import (
	"context"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cplieger/go/chartdata"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v2"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// IncarnationAnswer is the replay incarnation every keyed product write
// and every write naming an existing object by id sends in
// Grelot-Incarnation.
type IncarnationAnswer struct {
	Incarnation wire.Incarnation `json:"incarnation"`
}

// StatsDays is how many days a statistics read covers, ending today.
type StatsDays int64

// Range is the spans the server takes.
func (StatsDays) Range() (lo, hi int64) { return 1, 90 }

// StatsQuery names the span; absent is 30 days.
type StatsQuery struct {
	Days *StatsDays `json:"days,omitempty"`
}

// StatsAnswer is the statistics screen's frames: posts by thread kind,
// and removals by removal kind.
type StatsAnswer struct {
	Posts    chartdata.SeriesFrame `json:"posts"`
	Removals chartdata.SeriesFrame `json:"removals"`
}

// defaultStatsDays is a statistics read's span when the query names none.
const defaultStatsDays = 30

// The frames' names and units.
var (
	postsDaily    = measure.NewGaugeDesc("grelot_posts_daily", "Posts per day, by thread kind.", measure.UnitCount, []string{"kind"})
	removalsDaily = measure.NewGaugeDesc("grelot_removals_daily", "Messages removed per day, by removal kind.", measure.UnitCount, []string{"kind"})
)

func metaRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "incarnation.get", Method: http.MethodGet, Path: "/incarnation", Summary: "Read the replay incarnation",
			Description: "Answers the value every keyed write and every write naming an object by id sends in Grelot-Incarnation; never cached, and changes nothing.",
			Response:    reflect.TypeFor[IncarnationAnswer](), Access: accessAgentOrOwner,
		},
		{
			Name: "stats.get", Method: http.MethodGet, Path: "/stats", Summary: "Read statistics",
			Description: "Answers the statistics screen's chart frames from store scans.",
			Query:       reflect.TypeFor[StatsQuery](), Response: reflect.TypeFor[StatsAnswer](),
			Access: accessAgentOrOwner, Owners: []*httpwire.Owner{storeOwner},
		},
	}
}

func (s *Server) metaBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("incarnation.get", s.incarnationOf),
		httpwire.Bind("stats.get", s.stats),
	}
}

func (s *Server) incarnationOf(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (IncarnationAnswer, error) {
	return IncarnationAnswer{Incarnation: s.incarnation()}, nil
}

func (s *Server) stats(ctx context.Context, c httpwire.Call[httpwire.None, StatsQuery, httpwire.None, httpwire.None]) (StatsAnswer, error) {
	days := defaultStatsDays
	if c.Query.Days != nil {
		days = int(*c.Query.Days)
	}
	y, m, d := s.now().UTC().Date()
	from := time.Date(y, m, d-days+1, 0, 0, 0, 0, time.UTC)
	dp, err := s.stores.Stats.DailyPosts(ctx, from, days)
	if err != nil {
		return StatsAnswer{}, err
	}
	dr, err := s.stores.Stats.DailyRemovals(ctx, from, days)
	if err != nil {
		return StatsAnswer{}, err
	}
	posts, err := dailyFrame(postsDaily, dp)
	if err != nil {
		return StatsAnswer{}, err
	}
	removals, err := dailyFrame(removalsDaily, dr)
	if err != nil {
		return StatsAnswer{}, err
	}
	return StatsAnswer{Posts: posts, Removals: removals}, nil
}

// dailyFrame answers d as desc's frame, one series per key in key order;
// a day past a series' counts is NaN, chartdata's gap.
func dailyFrame[K ~string](desc measure.Declared, d store.Daily[K]) (chartdata.SeriesFrame, error) {
	x := make([]float64, len(d.Days))
	for i, day := range d.Days {
		x[i] = float64(day.UnixMilli())
	}
	keys := slices.Sorted(maps.Keys(d.ByKind))
	series := make([]chartdata.Series, len(keys))
	for i, k := range keys {
		vs := make([]float64, len(x))
		for j := range vs {
			vs[j] = math.NaN()
			if j < len(d.ByKind[k]) {
				vs[j] = float64(d.ByKind[k][j])
			}
		}
		series[i] = chartdata.Series{Key: string(k), Values: vs}
	}
	return chartdata.NewSeriesFrame(desc, x, series)
}
