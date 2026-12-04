package server

import "github.com/cplieger/go/httpserver/v2"

// The identity headers the guard step reads raw; no row declares them until
// the wiregen tag that writes row Headers is pinned.
const (
	headerSession = "Grelot-Session"
	headerAs      = "Grelot-As"
	headerSelf    = "Grelot-Self"
)

// httpwire's catalog codes a grelot handler or the guard step answers.
const (
	codeInternal    httpserver.ErrorCode = "internal_error"
	codeNotFound    httpserver.ErrorCode = "not_found"
	codeStale       httpserver.ErrorCode = "stale_version"
	codeBadBody     httpserver.ErrorCode = "bad_body"
	codeBadQuery    httpserver.ErrorCode = "bad_query"
	codeUnavailable httpserver.ErrorCode = "store_unavailable"
)
