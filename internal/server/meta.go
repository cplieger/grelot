package server

import (
	"context"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/grelot/v2/internal/store"
)

// StatsDays is how many days a statistics read covers, ending today.
type StatsDays int64

// Range is the spans the server takes.
func (StatsDays) Range() (lo, hi int64) { return 1, 90 }

// StatsQuery names the span; absent is 30 days.
type StatsQuery struct {
	Days *StatsDays `json:"days,omitempty"`
}

// StatsAnswer is the statistics screen's frames: posts by thread kind.
type StatsAnswer struct {
	Posts chartdata.SeriesFrame `json:"posts"`
}

// VersionAnswer is the server's build version.
type VersionAnswer struct {
	Version string `json:"version"`
}

// defaultStatsDays is a statistics read's span when the query names none.
const defaultStatsDays = 30

// postsDaily is the posts frame's name and unit.
var postsDaily = measure.NewGaugeDesc("grelot_posts_daily", "Posts per day, by thread kind.", measure.UnitCount, []string{"kind"})

func metaRows() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{
			Name: "stats.get", Method: http.MethodGet, Path: "/stats", Summary: "Read statistics",
			Description: "Answers the statistics screen's chart frames from store scans.",
			Query:       reflect.TypeFor[StatsQuery](), Response: reflect.TypeFor[StatsAnswer](),
			Access: accessAgentOrOwner, Owners: []*httpwire.Owner{store.RowOwner},
		},
		{
			Name: "version.get", Method: http.MethodGet, Path: "/version", Summary: "Read the server version",
			Description: "Answers the server's build version, the client release grelot update names. It takes no credential, so a client below the floor reads it.",
			Response:    reflect.TypeFor[VersionAnswer](), Access: httpwire.Access{Class: httpwire.Public},
		},
		httpwire.DocumentEndpoint("document.get"),
		httpwire.ReferenceEndpoint("document.reference"),
		httpwire.APICatalogEndpoint("document.catalog"),
	}
}

func (s *Server) metaBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("stats.get", s.stats),
		bind("version.get", s.serverVersion),
		httpwire.DocumentBinding("document.get"),
		httpwire.ReferenceBinding("document.reference"),
		httpwire.APICatalogBinding("document.catalog"),
	}
}

func (s *Server) serverVersion(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (VersionAnswer, error) {
	return VersionAnswer{Version: s.version}, nil
}

func (s *Server) stats(ctx context.Context, c httpwire.Call[httpwire.None, StatsQuery, httpwire.None, httpwire.None]) (StatsAnswer, error) {
	days := defaultStatsDays
	if c.Query.Days != nil {
		days = int(*c.Query.Days)
	}
	y, m, d := s.now().UTC().Date()
	from := time.Date(y, m, d-days+1, 0, 0, 0, 0, time.UTC)
	dp, err := s.stores.Stats.DailyPosts(ctx, from, days, callerOf(ctx).ID)
	if err != nil {
		return StatsAnswer{}, err
	}
	posts, err := dailyFrame(postsDaily, dp)
	if err != nil {
		return StatsAnswer{}, err
	}
	return StatsAnswer{Posts: posts}, nil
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
