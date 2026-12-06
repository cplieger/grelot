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
		err = r.Generate(context.Background(), wiregen.WithTSDir(wirespec.TSDir), wiregen.WithOpenAPIFiles(wirespec.DocumentFile))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "wiregen:", err)
		os.Exit(1)
	}
}
