//go:build linux

package push

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cplieger/go/envx/v3"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/safetext"
)

// EnvSecret is the server's provider.SecretResolver: a door secret name
// reads SECRET_<NAME>, or the file SECRET_<NAME>_FILE names, through envx,
// and a value a header cannot carry is refused. The value stays a
// masked.Secret until a header renders it; no problem text names a value
// or a path.
func EnvSecret(name string) (value provider.Secret, problem string) {
	key := secretKey(name)
	v, source, err := envx.SecretWithSource(key)
	if err != nil {
		return nil, secretProblem(name, err)
	}
	if !safetext.HeaderValue(v.Reveal()) {
		if source == envx.SecretSourceFile {
			return nil, fmt.Sprintf("secret %s: %s_FILE names a file holding a character a header value cannot carry", name, key)
		}
		return nil, fmt.Sprintf("secret %s: %s holds a character a header value cannot carry", name, key)
	}
	return v, ""
}

var _ provider.SecretResolver = EnvSecret

// secretKey is the variable a secret name reads. Load admits only
// [a-z0-9_]+ names, so the key is always a valid name and envx never panics.
func secretKey(name string) envx.Key { return envx.Key("SECRET_" + strings.ToUpper(name)) }

// secretProblem names why a secret failed: the unset key, the blank _FILE
// with its fix, or else envx's own message, which names the variable that
// failed and why but never the value or the path.
func secretProblem(name string, err error) string {
	key := string(secretKey(name))
	_, missing := errors.AsType[*envx.MissingError](err)
	switch {
	case missing:
		return fmt.Sprintf("secret %s: %s is not set", name, key)
	case errors.Is(err, envx.ErrBlankSecretFilePath):
		return fmt.Sprintf("secret %s: %s_FILE is set but blank: unset it or name the file", name, key)
	default:
		return fmt.Sprintf("secret %s: %v", name, err)
	}
}
