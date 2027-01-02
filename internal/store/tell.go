//go:build linux

package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// people are those a text or a sender names.
type people struct {
	old     map[int64]string // the old name an agent was called by
	who     []rule.Who
	missing []string
}

func (c *people) join(o people) {
	maps.Copy(c.old, o.old)
	for _, name := range o.missing {
		if !slices.Contains(c.missing, name) {
			c.missing = append(c.missing, name)
		}
	}
}

// called finds the agents of these names, each once. A helper is one of its agent.
func (w work) called(ctx context.Context, names []string) (people, error) {
	c := people{old: map[int64]string{}}
	for _, name := range names {
		agent, helper, _ := strings.Cut(name, "/")
		who := rule.Who{Agent: rule.User, Helper: helper}
		if agent != "user" {
			a, found, err := w.byName(ctx, agent)
			if err != nil {
				return c, err
			}
			if !found {
				c.join(people{missing: []string{name}})
				continue
			}
			who.Agent = a.ID
			if a.Name != agent {
				c.old[a.ID] = agent
			}
		}
		if !slices.Contains(c.who, who) {
			c.who = append(c.who, who)
		}
	}
	return c, nil
}

// had are those who had an item, as it reached them, and can still read what is
// added to it.
func (w work) had(ctx context.Context, id int64) ([]rule.News, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (n rule.News, err error) {
		err = r.Scan(&n.Agent, &n.Wakes)
		return n, err
	}, hadIt, id, w.now)
}

// tell writes the news of an item and of all that came of it, and works out anew when its root ends. Whoever
// can no longer come back is told to the sender as missing.
func (w work) tell(ctx context.Context, v *wave, id, root int64, news []rule.News, c people) (Posted, error) {
	p, err := w.told(ctx, id, news, nil, c)
	if err == nil {
		err = w.concludes(ctx, v, &p)
	}
	if err == nil {
		err = w.reckon(ctx, root)
	}
	if err != nil {
		return p, err
	}
	p.Item, err = w.as(ctx, id)
	return p, err
}

// concludes puts into the answer what else came of a call, once all of it is done.
func (w work) concludes(ctx context.Context, v *wave, p *Posted) error {
	err := w.starts(ctx, v)
	p.also(v.posted)
	if err == nil {
		err = w.stuck(ctx, v, p)
	}
	return err
}

// as is an item as it is now, for its author.
func (w work) as(ctx context.Context, id int64) (Item, error) {
	items, err := w.items(ctx, theseItems, list([]int64{id}), whole)
	if err != nil || len(items) == 0 {
		return Item{}, err
	}
	return items[0], nil
}

func (w work) told(ctx context.Context, id int64, news []rule.News, cannot []int64, c people) (Posted, error) {
	var p Posted
	ids := slices.Clone(cannot)
	for _, n := range news {
		ids = append(ids, n.Agent)
	}
	all, err := sqlitestore.All(ctx, w, w.agent, agentFields+"where a.id in (select value from json_each(?))", list(ids))
	if err != nil {
		return p, err
	}
	byID := make(map[int64]Agent, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	var woken []string
	for _, n := range news {
		a := byID[n.Agent]
		if a.gone(w.time()) {
			c.join(people{missing: []string{a.Name}})
			continue
		}
		err = w.addNews(ctx, id, n)
		if err != nil {
			return p, err
		}
		p.add(a, n, c.old[a.ID])
		if n.Wakes {
			woken = append(woken, strconv.FormatInt(a.ID, 10))
		}
	}
	for _, agent := range cannot {
		p.Cannot = append(p.Cannot, byID[agent].Name)
	}
	p.Missing = c.missing
	if len(woken) > 0 {
		_, err = w.Changed(ctx, kindNews, woken...)
	}
	return p, err
}

func (w work) addNews(ctx context.Context, item int64, n rule.News) error {
	return w.run(ctx, "insert into news(agent, item, why, wakes, came_at) values(?, ?, ?, ?, ?)", n.Agent, item, n.Why, n.Wakes, w.now)
}

func (p *Posted) add(a Agent, n rule.News, old string) {
	t := Told{Agent: a.ID, Name: a.Name, Old: old, Why: n.Why, Idle: a.Idle, Ended: a.Ended}
	if n.Wakes {
		p.Woken = append(p.Woken, t)
	} else {
		p.Quiet = append(p.Quiet, t)
	}
}

const hadIt = `select n.agent, n.wakes from news n join agents a on a.id = n.agent
		where n.item = ? and (a.ended_at is null or a.ends_at > ?) order by a.name`
