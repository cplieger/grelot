// Package docs holds the description of the API, which the server gives out.
package docs

import _ "embed"

// OpenAPI is the document of the API, and Reference the page that shows it.
var (
	//go:embed openapi.json
	OpenAPI []byte
	//go:embed api-reference.html
	Reference []byte
)
