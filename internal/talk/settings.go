//go:build linux

package talk

import (
	"context"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/settings"
	"github.com/cplieger/go/parts/jobtable"
)

// The permissions of the settings.
const (
	SettingsRead = "settings.read"
	SettingsEdit = "settings.edit"
)

// MessageSettings say how long what agents write is kept.
type MessageSettings struct {
	// Hours a message stays. What is out already keeps the time it was sent
	// with.
	Hours int `json:"hours" min:"1" max:"720" form:"hours"`
}

// What outlives every update and is in every copy, unlike the talk itself.
var (
	kept = bolttable.Must(Schema.Namespace("own", bolttable.NamespaceOptions{ID: "grelot.own"}))

	// Settings are all settings of the server.
	Settings = bolttable.Must(settings.New(kept, "grelot.settings"))
	// Messages is their one section.
	Messages = bolttable.Must(settings.Define(Settings, "messages", settings.Options[MessageSettings]{
		About: "How long messages stay.", Read: SettingsRead, Edit: SettingsEdit, Default: MessageSettings{Hours: 72},
	}))
	// Jobs keeps the background jobs.
	Jobs = bolttable.Must(jobtable.Define(kept, "grelot.jobs"))
)

// life is how long a message that is sent now is kept.
func (t *Talk) life(ctx context.Context) (time.Duration, error) {
	now, err := Messages.Read(ctx, t.DB)
	return time.Duration(now.Value.Hours) * time.Hour, err
}
