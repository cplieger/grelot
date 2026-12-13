package server

import (
	"errors"
	"slices"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
)

// API answers grelot's API over s, admitted by g. origins answers the
// origins a browser reaches the server at, which a write carrying the
// session cookie must name when it sends Origin without Sec-Fetch-Site;
// it is called from concurrent requests, so read a live setting under a
// lock or from an atomic value. opts are the
// serving options the composition owns: the key rate, the hold, the
// client floor.
func (s *Server) API(g Admitter, origins func() []string, opts ...httpwire.Option) (*httpwire.API, error) {
	if g == nil || origins == nil {
		return nil, errors.New("server: the API needs an admitter and an origins source")
	}
	t, err := Table()
	if err != nil {
		return nil, err
	}
	all := slices.Concat(s.Options(g, t), []httpwire.Option{httpwire.WithSchema(docs.OpenAPI), httpwire.WithReference(docs.Reference), httpwire.WithOrigins(origins)}, opts)
	return httpwire.New(t, s.Bindings(t.Catalog), all...)
}
