package rule

import (
	"regexp"
	"strings"
	"unicode"
)

// Everyone is the name that wakes, or asks a read receipt of, every
// recipient: no agent can register it.
const Everyone = "all"

// namePattern is an identity's name; a delegate's handle is two of them
// joined by a slash.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)

// ValidName reports whether s is an identity's own name, the form
// register, revive, a rename and a delegate's label take: 2 to 48
// lowercase letters, digits and dashes, starting with a letter or a digit.
func ValidName(s string) bool { return namePattern.MatchString(s) }

// ValidHandle reports whether s is a delegate's handle: two names joined by
// a slash, its parent's and its label.
func ValidHandle(s string) bool {
	parent, label, ok := strings.Cut(s, "/")
	return ok && ValidName(parent) && ValidName(label)
}

func isName(s string) bool { return ValidName(s) || ValidHandle(s) }

// maxOpeningNames is the most names a post wakes, the wire's bound on a
// post's names.
const maxOpeningNames = 100

// OpeningNames lists, once each and in order, the names of the @name or
// @parent/label tokens that open body, Everyone included. Spaces, commas
// and "and" separate them; the run ends at the first other token, after a
// name that ends in a colon, or at 100 names.
func OpeningNames(body string) []string {
	var out []string
	seen := map[string]bool{}
	sep := func(r rune) bool { return unicode.IsSpace(r) || r == ',' }
	rest := body
	for len(out) < maxOpeningNames {
		rest = strings.TrimLeftFunc(rest, sep)
		end := strings.IndexFunc(rest, sep)
		if end < 0 {
			end = len(rest)
		}
		tok := rest[:end]
		rest = rest[end:]
		if tok == "and" && len(out) > 0 {
			continue
		}
		tok, last := strings.CutSuffix(tok, ":")
		name, ok := strings.CutPrefix(tok, "@")
		if !ok || (name != Everyone && !isName(name)) {
			return out
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
		if last {
			return out
		}
	}
	return out
}
