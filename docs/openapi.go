// Package docs holds grelot's committed OpenAPI document and API
// reference, which wiregen writes from the server's table.
package docs

import _ "embed"

// OpenAPI is the committed document: the server serves it through
// document.get and hashes it into the wire version its writes carry.
//
//go:embed openapi.json
var OpenAPI []byte

// Reference is the committed API reference page, rendered from OpenAPI
// in the same wiregen run; the server serves it through
// document.reference.
//
//go:embed api-reference.html
var Reference []byte
