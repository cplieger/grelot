// Package secretwarn decides whether a post looks like it carries a
// secret, the warning a post's answer gives its author; a post is warned,
// never refused.
package secretwarn

import (
	"strings"

	"github.com/cplieger/go/secretscan"
)

// MaxBody is the longest body Match judges whole: a longer one must be
// refused before the call, since secretscan judges only its first
// MaxInput bytes.
const MaxBody = secretscan.MaxInput

// Match answers the id of the secret pattern a post matched, the subject's
// when it matches, else the body's. The two are matched in separate calls,
// so neither runs into the other. body must be at most MaxBody bytes.
func Match(subject, body string) (rule string, ok bool) {
	if r, ok := match(subject); ok {
		return r, true
	}
	return match(body)
}

// MatchText answers the id of the secret pattern one text matched, as
// Match judges each of its two; s must be at most MaxBody bytes.
func MatchText(s string) (rule string, ok bool) { return match(s) }

// match is secretscan.Match of s, then, for a multiline s that comes back
// clear, of its final line alone, since a gitleaks line allowlist can be
// silenced by an earlier line such as an import. A line ends at LF, CRLF
// or a bare CR, which secretscan does not split on.
func match(s string) (string, bool) {
	if r, ok := secretscan.Match(s); ok {
		return r, true
	}
	trimmed := strings.TrimRight(s, "\r\n")
	i := strings.LastIndexAny(trimmed, "\r\n")
	if i < 0 {
		return "", false
	}
	return secretscan.Match(trimmed[i+1:])
}
