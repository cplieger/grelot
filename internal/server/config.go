//go:build !windows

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

	"github.com/cplieger/go/envx/v3"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/masked"
	"github.com/cplieger/go/pathinside"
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

// The environment keys LoadConfig reads.
const (
	keyToken             envx.Key = "GRELOT_TOKEN" //nolint:gosec // an environment variable name, not a credential
	keyPathRoot          envx.Key = "GRELOT_PATH_ROOT"
	keyStorePath         envx.Key = "STORE_PATH"
	keyMaxBytes          envx.Key = "STORE_MAX_BYTES"
	keyThreadTTL         envx.Key = "THREAD_TTL"
	keyDormantTTL        envx.Key = "DORMANT_TTL"
	keyReservationMaxTTL envx.Key = "RESERVATION_MAX_TTL"
	keyProvidersDir      envx.Key = "PROVIDERS_DIR"
	keyListenAddr        envx.Key = "LISTEN_ADDR"
)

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
	case !httpguts.ValidHeaderFieldValue(token.Reveal()) || textproto.TrimString(token.Reveal()) != token.Reveal():
		// grelot clients send the token trimmed and with no control byte, so a
		// token that differs could never match: every client would get a 401
		// telling it to fix its own token.
		if source == envx.SecretSourceFile {
			errs = append(errs, fmt.Errorf("%s_FILE names a file whose token a client cannot send as written: write it on one line, with no spaces or tabs around it", keyToken))
		} else {
			errs = append(errs, fmt.Errorf("%s holds a token a client cannot send as written: write it on one line, with no spaces or tabs around it", keyToken))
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
