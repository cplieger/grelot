//go:build linux

package server

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/version"
)

// minClient is the release base of the oldest client this server speaks.
// Raise it in the release whose API an older client can no longer use.
const minClient = "v1.1.0"

// speaks reports whether this server speaks a client of version v.
func speaks(v string) bool {
	if v == version.Dev {
		return true
	}
	got, ok := version.Parse(v)
	if !ok {
		return false
	}
	floor, _ := version.Parse(minClient)
	return slices.Compare(got.Release[:], floor.Release[:]) >= 0
}

// upgradeLine is the 426's one line: the client to install for a server of
// version server. It names the server's own tag, which exists for a dev
// build whose release base is not out yet. A grelot client it refuses is
// older than minClient, so the line never asks for --downgrade.
func upgradeLine(client, server string) string {
	if client == "" {
		client = "with no Grelot-Version"
	}
	if _, ok := version.Parse(server); !ok {
		return fmt.Sprintf("this grelot server (%s) does not speak client %s; install the client built from the same source as the server", server, client)
	}
	return fmt.Sprintf("this grelot server (%s) does not speak client %s; %s", server, client, version.Install(server, false))
}

// versionResponse is GET /v1/version and GET /api/version.
type versionResponse struct {
	Version string `json:"version"`
}

// serverVersion is GET /v1/version, which any caller may make; the answer's
// Grelot-Version header names the same version.
func (s *Server) serverVersion(_ *http.Request, _ store.Caller) (status int, body any, err error) {
	return http.StatusOK, versionResponse{Version: s.version}, nil
}

// publicVersionRate bounds GET /api/version for each TCP peer: a burst of
// 10, then one answer a second. The route needs no token, so the peer's
// own address keys it, never a forwarded header the caller writes.
var publicVersionRate = httpserver.KeyedRate{Burst: 10, Interval: time.Second}

// publicVersion is GET /api/version: the version Grelot-Version names, to
// any caller with no header, so grelot update finds the client to install
// before it holds a token this server takes.
func (s *Server) publicVersion() http.Handler {
	limit, err := httpserver.NewKeyedRateLimiter(publicVersionRate)
	if err != nil {
		panic(err) // publicVersionRate is a constant inside the limiter's ranges.
	}
	peer := func(r *http.Request) (string, bool) { return httpserver.ClientIP(r), true }
	return limit.Middleware(peer, s.publicRefusal)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(headerVersion, s.version)
		httpserver.WriteJSONStatus(w, http.StatusOK, versionResponse{Version: s.version})
	}))
}

// publicRefusal writes the public route's refusal in grelot's error body
// with no path_root: a caller with no token learns only the version.
func (s *Server) publicRefusal(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
	httpserver.WriteJSONStatus(w, status, errorBody{Error: msg, Code: code, RequestID: httpserver.RequestIDFromContext(r.Context())})
}
