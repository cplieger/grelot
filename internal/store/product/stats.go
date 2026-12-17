package product

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
)

// Stats is the file's statistics scans.
type Stats struct{ f *File }

// Stats answers the file's statistics scans.
func (f *File) Stats() *Stats { return &Stats{f: f} }

// DailyPosts counts the messages posted on each UTC day of days from the
// day from starts, by thread kind, in one read; a kind with none is
// absent. A direct post counts only for a reader it is visible to.
func (s *Stats) DailyPosts(ctx context.Context, from time.Time, days int, reader ids.Identity) (store.Daily[rule.ThreadKind], error) {
	out := store.Daily[rule.ThreadKind]{ByKind: map[rule.ThreadKind][]int64{}}
	for i := range days {
		out.Days = append(out.Days, from.AddDate(0, 0, i))
	}
	count := func(m *postRow) {
		if m.At.Before(from) {
			return
		}
		day := int(m.At.Sub(from) / (24 * time.Hour))
		if day >= days {
			return
		}
		if out.ByKind[m.Kind] == nil {
			out.ByKind[m.Kind] = make([]int64, days)
		}
		out.ByKind[m.Kind][day]++
	}
	err := s.f.view(ctx, func(r *bolttable.ReadTx) error {
		err := posts.Scan(r, bolttable.Range{}, func(id int64, m *postRow) (bool, error) {
			seen, err := visible(r, msgKey{Table: tablePosts, ID: id}, m, int64(reader))
			if seen {
				count(m)
			}
			return err == nil, err
		})
		if err != nil {
			return err
		}
		return announcements.Scan(r, bolttable.Range{}, func(_ int64, m *postRow) (bool, error) {
			count(m)
			return true, nil
		})
	})
	return out, err
}
