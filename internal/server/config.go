//go:build linux

package server

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/pathinside"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/store"
	"golang.org/x/net/http/httpguts"
)

// Config is the server's configuration, read from the environment once at
// startup.
type Config struct {
	Token masked.Secret
	// Proxy chooses the proxy of the server's outbound requests, the push
	// doors' sends; nil dials every host direct.
	Proxy     func(*http.Request) (*url.URL, error)
	PathRoot  string
	StorePath string
	// ProvidersDir is the folder of the provider files whose http doors
	// the server pushes through.
	ProvidersDir string
	// MaxBytes is the store's ceiling on the bytes in use.
	MaxBytes          int64
	ThreadTTL         time.Duration
	DormantTTL        time.Duration
	ReservationMaxTTL time.Duration
}

var (
	keyToken             = envx.K("GRELOT_TOKEN")
	keyPathRoot          = envx.K("GRELOT_PATH_ROOT")
	keyStorePath         = envx.K("STORE_PATH")
	keyMaxBytes          = envx.K("STORE_MAX_BYTES")
	keyThreadTTL         = envx.K("THREAD_TTL")
	keyDormantTTL        = envx.K("DORMANT_TTL")
	keyReservationMaxTTL = envx.K("RESERVATION_MAX_TTL")
	keyProvidersDir      = envx.K("PROVIDERS_DIR")
	keyListenAddr        = envx.K("LISTEN_ADDR")
)

// exampleToken stood in the example compose.yaml until v1.2.0, so everybody
// can read it.
const exampleToken = "change-me-to-a-long-random-string"

// usable refuses a token that everybody can read or no client can send.
func usable(token string, source envx.SecretSource) error {
	name := keyToken.String()
	if source == envx.SecretSourceFile {
		name += "_FILE"
	}
	switch {
	case token == exampleToken:
		return fmt.Errorf("the token of %s is still the one from the example, which everybody can read: replace it on the server and in each client's config with a long random string, such as the output of openssl rand -hex 32", name)
	case httpguts.ValidHeaderFieldValue(token) && textproto.TrimString(token) == token:
		return nil
	// grelot clients send the token trimmed and with no control byte, so a
	// token that differs could never match: every client would get a 401
	// telling it to fix its own token.
	case source == envx.SecretSourceFile:
		return fmt.Errorf("%s_FILE names a file whose token a client cannot send as written: write it on one line, with no spaces or tabs around it", keyToken)
	}
	return fmt.Errorf("%s holds a token a client cannot send as written: write it on one line, with no spaces or tabs around it", keyToken)
}

// defaultListenAddr is the port the image exposes.
const defaultListenAddr = ":9737"

// ListenAddr is the address serve listens on and health probes: LISTEN_ADDR
// with its edge spaces and invisible runes cut, or :9737 when nothing is
// left. It reads no other setting, so health needs no token.
func ListenAddr() string {
	return cmp.Or(strings.TrimFunc(envx.String(keyListenAddr), invisible), defaultListenAddr)
}

// invisible reports a rune a pasted value can carry that net.Listen cannot
// resolve, where strings.TrimSpace keeps zero-width runes.
func invisible(r rune) bool { return r == ' ' || !unicode.IsPrint(r) }

// The defaults of the optional keys.
const (
	defaultStorePath = "/data/grelot.db"
	// defaultProvidersDir holds no file in the image, so a server with no
	// folder mounted pushes to no host.
	defaultProvidersDir = "/providers"
)

// LoadConfig reads the configuration from the environment. Its error names
// the key to fix and never a secret's value.
func LoadConfig() (Config, error) {
	c := Config{
		PathRoot:          protopath.DefaultRoot,
		StorePath:         defaultStorePath,
		MaxBytes:          store.DefaultMaxBytes,
		ThreadTTL:         store.DefaultThreadTTL,
		DormantTTL:        store.DefaultDormantTTL,
		ReservationMaxTTL: store.DefaultReservationMaxTTL,
		ProvidersDir:      defaultProvidersDir,
	}
	var errs []error
	token, source, err := envx.SecretWithSource(keyToken)
	_, missing := errors.AsType[*envx.MissingError](err)
	switch {
	case missing:
		errs = append(errs, fmt.Errorf("%s is not set: put the bearer token every client sends in %s, or the name of a file holding it in %s_FILE", keyToken, keyToken, keyToken))
	case errors.Is(err, envx.ErrBlankSecretFilePath):
		errs = append(errs, fmt.Errorf("%s_FILE is set but blank: unset it or name the token's file", keyToken))
	case err != nil:
		// envx's message names the variable that failed and why, never the
		// value or the path, which is the token itself when pasted there by
		// mistake.
		errs = append(errs, err)
	default:
		if uerr := usable(token.Reveal(), source); uerr != nil {
			errs = append(errs, uerr)
		}
	}
	c.Token = token
	if v := envx.String(keyPathRoot); v != "" {
		c.PathRoot = v
	}
	if !protopath.IsCanonical(c.PathRoot) {
		errs = append(errs, fmt.Errorf("%s must be a clean absolute path such as /workspace", keyPathRoot))
	}
	if v := envx.String(keyStorePath); v != "" {
		c.StorePath = v
	}
	if !namesFile(c.StorePath) {
		errs = append(errs, fmt.Errorf("%s must name the database file, such as %s", keyStorePath, defaultStorePath))
	}
	if v := envx.String(keyProvidersDir); v != "" {
		c.ProvidersDir = v
	}
	if !path.IsAbs(c.ProvidersDir) || !pathinside.IsCanonical(c.ProvidersDir) {
		errs = append(errs, fmt.Errorf("%s must be a clean absolute path such as /providers", keyProvidersDir))
	}
	proxy, err := envx.Proxy(httpclient.ProxyFunc)
	if err != nil {
		errs = append(errs, err)
	}
	c.Proxy = proxy
	errs = append(errs, c.readLimits()...)
	return c, errors.Join(errs...)
}

// namesFile is bolttable's own rule for a database path, checked here so a
// bad STORE_PATH fails as a config error naming the key: a path ending in a
// separator, "." or ".." names no file.
func namesFile(p string) bool {
	base := filepath.Base(p)
	return p != "" && !os.IsPathSeparator(p[len(p)-1]) && base != "." && base != ".."
}

// readLimits reads the store's size and lifetime settings into c.
func (c *Config) readLimits() []error {
	var errs []error
	switch n, ok, err := envx.IntStrict(keyMaxBytes); {
	case err != nil || (ok && n <= 0):
		errs = append(errs, fmt.Errorf("%s must be a positive number of bytes", keyMaxBytes))
	case ok:
		c.MaxBytes = int64(n)
	}
	for _, d := range []struct {
		v   *time.Duration
		key envx.Key
	}{{&c.ThreadTTL, keyThreadTTL}, {&c.DormantTTL, keyDormantTTL}, {&c.ReservationMaxTTL, keyReservationMaxTTL}} {
		switch v, ok, err := envx.DurationStrict(d.key); {
		case err != nil || (ok && v <= 0):
			errs = append(errs, fmt.Errorf("%s must be a positive duration such as %s=72h", d.key, d.key))
		case ok:
			*d.v = v
		}
	}
	return errs
}
