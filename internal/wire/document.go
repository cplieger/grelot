package wire

import _ "embed"

// Document is the committed OpenAPI document wiregen writes from the
// server's table; the server serves it and the client reads its keyed rows.
//
//go:embed openapi.json
var Document []byte
