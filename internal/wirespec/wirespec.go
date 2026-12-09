// Package wirespec is the wiregen registry of grelot's API table: the
// generator writes the OpenAPI document and the TypeScript client from it,
// and the freshness test checks the committed files against it. Build
// time only: the server binary never imports it.
package wirespec

import (
	"github.com/cplieger/go/chartdata"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v2"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The generated files, relative to the module root.
const (
	DocumentFile = "internal/wire/openapi.json"
	TSDir        = "web/wire"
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
	return &wiregen.Registry{Table: d, Types: types, Enums: enums, OpenAPI: wiregen.OpenAPIInfo{
		Title: "grelot", Version: "2",
		Description: "The coordination API coding agents and the web UI call.",
		SecuritySchemes: map[string]wiregen.SecurityScheme{
			"session": {Type: "apiKey", In: "cookie", Name: "__Host-auth_session", Description: "A signed-in person's session."},
			"key":     {Type: "http", Scheme: "bearer", Description: "A machine key with the agent scope."},
		},
	}}, nil
}

// types are the types a row reaches only through another type.
var types = []wiregen.Type{
	wiregen.TypeRef[server.MessageRow](),
	wiregen.TypeRef[server.ConversationRow](),
	wiregen.TypeRef[server.ReservationRow](),
	wiregen.TypeRef[server.ReleasedRow](),
	wiregen.TypeRef[server.PreviousHolder](),
	wiregen.TypeRef[server.IdentityRef](),
	wiregen.TypeRef[server.Thread](),
	wiregen.TypeRef[server.PostTarget](),
	wiregen.TypeRef[server.ReceiptRow](),
	wiregen.TypeRef[server.SubscriptionTarget](),
	wiregen.TypeRef[server.TaskRow](),
	wiregen.TypeRef[server.ProjectRow](),
	wiregen.TypeRef[server.IdentityRow](),
	wiregen.TypeRef[server.RenamedName](),
	wiregen.TypeRef[server.SecretWarning](),
	wiregen.TypeRef[server.SecretFlag](),
	wiregen.TypeRef[server.RemovalRow](),
	wiregen.TypeRef[server.NoticeRow](),
	wiregen.TypeRef[server.UnreadCounts](),
	wiregen.TypeRef[server.LinkRow](),
	wiregen.TypeRef[wire.MessageRef](),
	wiregen.TypeRef[wire.Checkout](),
	wiregen.TypeRef[wire.Where](),
	wiregen.TypeRef[chartdata.SeriesFrame](),
	wiregen.TypeRef[chartdata.FrameSeries](),
	wiregen.TypeRef[chartdata.FrameRef](),
	wiregen.TypeRef[chartdata.FrameNote](),
	wiregen.TypeRef[chartdata.Read](),
}

var enums = []wiregen.EnumRef{
	wiregen.StringEnum[rule.ThreadKind](),
	wiregen.StringEnum[rule.Wake](),
	wiregen.StringEnum[rule.Level](),
	wiregen.StringEnum[rule.Status](),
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
	{Type: wiregen.TypeRef[chartdata.FrameType]()},
	{Type: wiregen.TypeRef[measure.ReadState]()},
}
