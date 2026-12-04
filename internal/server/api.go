package server

import (
	_ "embed"
	"net/http"
	"slices"

	"github.com/cplieger/go/httpserver/v2"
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

// noStore are the rows whose every answer carries Cache-Control: no-store.
var noStore = map[string]bool{"incarnation.get": true}

// Handler serves api, setting Cache-Control: no-store on a noStore row's
// path before httpwire's checks run, so its refusals carry it too; the
// binder keeps a header set before it (httpwire respond.go restoreHeader).
func Handler(api *httpwire.API) http.Handler {
	t := api.Table()
	paths := map[string]bool{}
	for i := range t.Endpoints {
		if noStore[t.Endpoints[i].Name] {
			paths[t.Prefix+t.Endpoints[i].Path] = true
		}
	}
	uncached := httpserver.NoStore()(api)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if paths[r.URL.Path] {
			uncached.ServeHTTP(w, r)
			return
		}
		api.ServeHTTP(w, r)
	})
}
