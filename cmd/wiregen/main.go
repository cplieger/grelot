// Command wiregen writes grelot's OpenAPI document and TypeScript client
// from its API table. Run it from the module root.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/grelot/v2/internal/wirespec"
)

func main() {
	r, err := wirespec.Registry()
	if err == nil {
		err = r.Generate(context.Background(), options()...)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wiregen:", err)
		os.Exit(1)
	}
}

// options are the generator's options, the same for Generate and the
// freshness test's Check.
func options() []wiregen.Option {
	return []wiregen.Option{wiregen.WithTSDir(wirespec.TSDir), wiregen.WithOpenAPIFiles(wirespec.DocumentFile)}
}
