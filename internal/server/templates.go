//go:build linux

package server

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/providers/webhooks"
)

const condTemplate = "connection_file_invalid"

// templates are the tools that the server knows how to reach: the files that come with it, and those that whoever runs it has put into
// a folder, where a file of the same name counts instead.
type templates struct {
	now atomic.Pointer[loaded]
	dir string
}

type loaded struct {
	*webhook.Templates
	broken []webhook.Problem
}

// load reads them again, so that a new file needs no start.
func (t *templates) load(ctx context.Context) *webhook.Templates {
	all, broken := webhook.Load(ctx, t.dir, webhook.WithShipped(), webhook.WithTemplates(webhooks.FS))
	t.now.Store(&loaded{all, broken})
	return all
}

// conditions are the files that cannot be used.
func (t *templates) conditions() (all []health.Condition) {
	for _, p := range t.now.Load().broken {
		c := condition(condTemplate)
		if c.ID = strings.TrimSuffix(p.File, ".json"); !health.ValidID(c.ID) {
			c.ID = "folder"
		}
		c.Facts.SetText(labelReason, health.Text(p.Reason.String()))
		c.Facts.SetText("place", health.Text(p.Place))
		all = append(all, c)
	}
	return all
}
