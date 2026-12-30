//go:build linux

// Command wiregen writes the description of the API from its table. Run it from the
// root of the module.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/wire"
)

// files are what it writes, below the root of the module.
var files = []string{"docs/openapi.json", "docs/api-reference.html", "docs/api-reference.md"}

func main() {
	if err := generate(context.Background(), "."); err != nil {
		fmt.Fprintln(os.Stderr, "wiregen:", err)
		os.Exit(1)
	}
}

func generate(ctx context.Context, root string) error {
	table, err := server.Table()
	if err != nil {
		return err
	}
	derived, err := httpwire.Derive(table, server.GuardCodes)
	if err != nil {
		return err
	}
	r := wiregen.Registry{
		Table:   derived,
		Enums:   []wiregen.EnumRef{wiregen.StringEnum[wire.Ask](), wiregen.StringEnum[wire.Event](), wiregen.StringEnum[wire.Why](), wiregen.StringEnum[wire.State](), wiregen.StringEnum[wire.PartState](), wiregen.StringEnum[wire.Kind](), wiregen.StringEnum[settingsapi.SecretState](), wiregen.StringEnum[server.ItemSort]()},
		OpenAPI: wiregen.OpenAPIInfo{Title: "grelot", Description: server.About},
	}
	return r.Generate(ctx, wiregen.WithOpenAPIFiles(filepath.Join(root, files[0])), wiregen.WithReferenceFiles(filepath.Join(root, files[1]), filepath.Join(root, files[2])))
}
