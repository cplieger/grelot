package client

import (
	"strings"

	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/safetext"
	"github.com/cplieger/grelot/v2/internal/version"
)

// wakeShown is in the server's status line only when it names an
// identity, and wakeDown when no wake reaches that identity.
const (
	wakeShown = " · wake: "
	wakeDown  = wakeShown + "down"
)

// Status is the line every command prints first: the server's
// Grelot-Status and what only the client knows.
type Status struct {
	// Server is the server's line, empty when the answer carried none.
	Server string
	// Start is the start line of the provider's first layer-2 door,
	// appended when the server says the wake is down.
	Start string
	// Client and ServerVersion are compared by version.SkewOf.
	Client        string
	ServerVersion string
	// HooksLost is the provider's fix for hooks that did not run in this
	// session, appended when the server's line names an identity.
	HooksLost string
	// Invalid lists the provider files that failed to load.
	Invalid []string
}

// Line is the status line, or "" when there is nothing to say.
func (s *Status) Line() string {
	var extra []string
	if s.Start != "" && strings.Contains(s.Server, wakeDown) {
		extra = append(extra, safetext.Line(s.Start))
	}
	if s.HooksLost != "" && strings.Contains(s.Server, wakeShown) {
		extra = append(extra, "grelot's hooks did not run in this session; ask the user to "+safetext.Line(s.HooksLost))
	}
	if line := upgradeLine(s.Client, s.ServerVersion); line != "" {
		extra = append(extra, line)
	}
	for _, name := range s.Invalid {
		extra = append(extra, "provider "+name+" invalid: run grelot provider check on its file")
	}
	switch {
	case s.Server == "" && len(extra) == 0:
		return ""
	case s.Server == "":
		return "grelot: " + strings.Join(extra, " · ")
	}
	return strings.Join(append([]string{safetext.Line(s.Server)}, extra...), " · ")
}

// upgradeLine is the line naming the server's exact version for a client
// version.SkewOf puts behind or ahead of it, with --downgrade when the
// server is older, and "" otherwise.
func upgradeLine(client, server string) string {
	skew := version.SkewOf(client, server)
	if skew != version.Behind && skew != version.Ahead {
		return ""
	}
	return "this client is " + client + " and the server " + server + ": " + version.Install(server, skew == version.Ahead)
}

// FirstWatcher is p's first layer-2 door, nil when it has none.
func FirstWatcher(p *provider.Provider) *provider.Door {
	if p == nil {
		return nil
	}
	for i := range p.Doors {
		if p.Doors[i].Layer == 2 {
			return &p.Doors[i]
		}
	}
	return nil
}

// FirstStart is the start line of p's first layer-2 door, "" when it has
// none.
func FirstStart(p *provider.Provider) string {
	if d := FirstWatcher(p); d != nil {
		return d.Start
	}
	return ""
}

// Invalid lists the providers in set whose file failed to load.
func Invalid(set *provider.Set) []string {
	var out []string
	for _, name := range set.Names() {
		if _, err := set.Get(name); err != nil {
			out = append(out, name)
		}
	}
	return out
}
