//go:build linux

package serve

import (
	"fmt"
	"strings"

	"github.com/cplieger/go/secretscan"
)

// secretWarning is the line for a sender whose message looks as if it held a
// secret, "" for any other. The message is out all the same: refusing it
// would stop work over a wrong guess.
func secretWarning(id uint64, texts ...string) string {
	for _, t := range texts {
		if rule, ok := looksSecret(t); ok {
			return fmt.Sprintf("this looks as if it held a secret (%s): if it does, run grelot retract %d now, and have the secret changed", rule, id)
		}
	}
	return ""
}

// looksSecret names the pattern s matches. The last line is looked at alone
// too, since an earlier line, such as an import, can silence it.
func looksSecret(s string) (rule string, ok bool) {
	if rule, ok = secretscan.Match(s); ok {
		return rule, true
	}
	s = strings.TrimRight(s, "\r\n")
	if i := strings.LastIndexAny(s, "\r\n"); i >= 0 {
		return secretscan.Match(s[i+1:])
	}
	return "", false
}
