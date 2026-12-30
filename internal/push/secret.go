//go:build linux

package push

import (
	"errors"
	"fmt"
	"strings"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/grelot/internal/provider"
	"github.com/cplieger/grelot/internal/safetext"
)

// EnvSecret is the server's provider.SecretResolver: a door secret name
// reads SECRET_<NAME>, or the file SECRET_<NAME>_FILE names, through envx,
// and a value a header cannot carry is refused. The value stays a
// masked.Secret until a header renders it; no problem text names a value
// or a path.
func EnvSecret(name string) (value provider.Secret, problem string) {
	key, err := envx.KeyOf("SECRET_", strings.ToUpper(name))
	if err != nil {
		return nil, "secret: " + err.Error()
	}
	v, source, err := envx.SecretWithSource(key)
	if err != nil {
		return nil, secretProblem(name, key, err)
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

func secretProblem(name string, key envx.Key, err error) string {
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
