package server

import "github.com/cplieger/go/httpserver/v2"

// httpwire's catalog codes a grelot handler or the guard step answers.
const (
	codeInternal    httpserver.ErrorCode = "internal_error"
	codeNotFound    httpserver.ErrorCode = "not_found"
	codeStale       httpserver.ErrorCode = "stale_version"
	codeBadBody     httpserver.ErrorCode = "bad_body"
	codeBadQuery    httpserver.ErrorCode = "bad_query"
	codeBadHeader   httpserver.ErrorCode = "bad_header"
	codeUnavailable httpserver.ErrorCode = "store_unavailable"
)
