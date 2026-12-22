package server

import "github.com/cplieger/go/errcode"

// httpwire's catalog codes a grelot handler or the guard step answers.
const (
	codeNotFound    errcode.Code = "not_found"
	codeBadQuery    errcode.Code = "bad_query"
	codeUnavailable errcode.Code = "store_unavailable"
	codeInvalidBody errcode.Code = "invalid_body"
)
