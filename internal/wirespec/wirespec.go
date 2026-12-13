// Package wirespec is the wiregen registry of grelot's API table: the
// generator writes the OpenAPI document, its reference and the TypeScript
// client from it, and the freshness test compares the committed files
// with it. Build time only: the server binary never imports it.
package wirespec

import (
	"github.com/cplieger/go/chartdata/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The generated files, relative to the module root.
const (
	DocumentFile      = "docs/openapi.json"
	ReferenceHTML     = "docs/api-reference.html"
	ReferenceMarkdown = "docs/api-reference.md"
	TSDir             = "web/src/api"
)

// Registry answers the registry of grelot's derived table.
func Registry() (*wiregen.Registry, error) {
	t, err := server.Table()
	if err != nil {
		return nil, err
	}
	d, err := httpwire.Derive(t, server.GuardCodes)
	if err != nil {
		return nil, err
	}
	return &wiregen.Registry{Table: d, Enums: enums, OpenAPI: wiregen.OpenAPIInfo{
		Title: "grelot", Version: "2",
		Description: "The coordination API coding agents and the web UI call.",
	}}, nil
}

var enums = []wiregen.EnumRef{
	wiregen.StringEnum[rule.ThreadKind](),
	wiregen.StringEnum[rule.Wake](),
	wiregen.StringEnum[rule.Level](),
	wiregen.StringEnum[rule.Status](),
	wiregen.StringEnum[rule.PollOutcome](),
	wiregen.StringEnum[server.PollState](),
	wiregen.StringEnum[rule.AboutKind](),
	wiregen.StringEnum[rule.TargetKind](),
	wiregen.StringEnum[rule.State](),
	wiregen.StringEnum[rule.Column](),
	wiregen.StringEnum[server.StateFilter](),
	wiregen.StringEnum[rule.Reason](),
	wiregen.StringEnum[store.RemovalKind](),
	wiregen.StringEnum[wire.MessageKind](),
	wiregen.StringEnum[store.LifecycleEvent](),
	wiregen.StringEnum[server.HoldFor](),
	wiregen.StringEnum[server.Presence](),
	wiregen.StringEnum[store.FreedReason](),
	wiregen.StringEnum[server.TaskField](),
	wiregen.StringEnum[server.SecretField](),
	wiregen.StringEnum[server.ProjectField](),
	{Type: wiregen.TypeRef[chartdata.FrameType]()},
	{Type: wiregen.TypeRef[measure.ReadState]()},
}
