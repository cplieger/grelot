package server

import (
	_ "embed"
	"slices"

	"github.com/cplieger/go/httpwire"
)

// Document is the committed OpenAPI document wiregen writes from Table.
//
//go:embed openapi.json
var Document []byte

// API answers grelot's API over s, admitted by g. opts are the serving
// options the composition owns: the key rate, the hold, the client floor.
func (s *Server) API(g httpwire.Guard, opts ...httpwire.Option) (*httpwire.API, error) {
	t, err := Table()
	if err != nil {
		return nil, err
	}
	all := slices.Concat(s.Options(g, t.Catalog), []httpwire.Option{httpwire.WithSchema(Document)}, opts)
	return httpwire.New(t, s.Bindings(t.Catalog), all...)
}
