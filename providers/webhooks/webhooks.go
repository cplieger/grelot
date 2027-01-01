// Package webhooks holds the files that say how the server wakes a tool by its own API, one for each tool. They have the form of
// github.com/cplieger/go/webhook. The field "session" is the session to wake, which the server fills in.
package webhooks

import "embed"

// FS has them at its root.
//
//go:embed *.json
var FS embed.FS
