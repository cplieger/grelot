// Package docs holds grelot's committed OpenAPI document, which wiregen
// writes from the server's table.
package docs

import _ "embed"

// OpenAPI is the committed document: the server serves it and checks
// request bodies against it, and the client reads its keyed rows.
//
//go:embed openapi.json
var OpenAPI []byte
