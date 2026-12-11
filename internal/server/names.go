package server

import "github.com/cplieger/go/errcode"

// httpwire's catalog codes a grelot handler or the guard step answers.
const (
	codeInternal    errcode.Code = "internal_error"
	codeNotFound    errcode.Code = "not_found"
	codeBadQuery    errcode.Code = "bad_query"
	codeBadHeader   errcode.Code = "bad_header"
	codeUnavailable errcode.Code = "store_unavailable"
)
