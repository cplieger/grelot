// Package client is the grelot command line's core: its config, the API
// client every verb and hook sends through, the provider a shell runs
// under, and the status line printed before every answer.
package client

import (
	"errors"
	"fmt"
	"io/fs"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cplieger/go/envx/v3"
	"github.com/cplieger/go/yamlenv"
	"github.com/cplieger/grelot/v2/internal/canon"
	"github.com/cplieger/grelot/v2/internal/statefile"
	"go.yaml.in/yaml/v4"
	"golang.org/x/net/http/httpguts"
)

// EnvTokenFile names a file holding the bearer token, which wins over the
// config file's token.
const EnvTokenFile = "GRELOT_TOKEN_FILE" //nolint:gosec // an environment variable name, not a credential

// tokenKey is the envx secret whose file form is EnvTokenFile.
const tokenKey envx.Key = "GRELOT_TOKEN" //nolint:gosec // an environment variable name, not a credential

// maxConfigFile bounds the config file read.
const maxConfigFile = 64 << 10

// Config is the client config file, config.yaml under <user config
// dir>/grelot. Repos maps a normalized remote to the repo name its paths
// use; every key is normalized and every value one path component.
type Config struct {
	Repos    map[string]string `yaml:"repos"`
	Server   string            `yaml:"server"`
	Token    string            `yaml:"token"`
	Host     string            `yaml:"host"`
	Provider string            `yaml:"provider"`
	// PinYAML is the pin: value as the decoder resolved it, Kind 0 when the
	// file has no pin: key; LoadConfig takes Pin from it. Pin is the PEM of
	// the only certificates the client trusts for the server, its trust
	// bundle; empty trusts the system's roots.
	PinYAML yaml.Node `yaml:"pin"`
	Pin     string    `yaml:"-"`
}

// Dir is grelot's folder under the user config dir.
func Dir(configDir string) string { return filepath.Join(configDir, "grelot") }

// ConfigFile is the client config's path under the user config dir.
func ConfigFile(configDir string) string { return filepath.Join(Dir(configDir), "config.yaml") }

// LoadConfig reads the client config under configDir, takes the token from
// the file EnvTokenFile names when lookup finds it set, and defaults Host
// to hostname's answer. Every error is one line naming the file and the fix.
// None quotes text that can hold a credential: EnvTokenFile's value, the
// server URL, an unknown key, a reference's name or a repo name that is not
// one path component.
func LoadConfig(configDir string, lookup func(string) (string, bool), hostname func() (string, error)) (*Config, error) {
	file := ConfigFile(configDir)
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("grelot has no client config: write %s with server: <url> and token: <token>; run grelot help for the keys", file)
	}
	if err != nil {
		return nil, fmt.Errorf("grelot cannot read its client config %s: %w", file, err)
	}
	data, err := statefile.Read(file, maxConfigFile)
	if err != nil {
		return nil, fmt.Errorf("grelot cannot read its client config %s: %w", file, err)
	}
	cfg := &Config{}
	// yamlenv names an unknown key by its line only, by default: a
	// credentialed remote written outside repos: is read as a key.
	unresolved, err := yamlenv.Load(data, cfg, func(string) bool { return true },
		yamlenv.WithLookupEnv(func(string) (string, bool) { return "", false }))
	if err != nil {
		return nil, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	if err := cfg.readPin(); err != nil {
		return nil, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	if len(unresolved) > 0 {
		return nil, fmt.Errorf("client config %s: environment references (${...}) are not read; write the value, or the token's file in %s; grelot help lists the keys", file, EnvTokenFile)
	}
	if err := checkMode(info, cfg.Token != ""); err != nil {
		return nil, fmt.Errorf("client config %s %w; run chmod 600 %s", file, err, file)
	}
	if err := cfg.finish(lookup, hostname); err != nil {
		return nil, fmt.Errorf("client config %s: %w; grelot help lists its keys", file, err)
	}
	return cfg, nil
}

func (c *Config) finish(lookup func(string) (string, bool), hostname func() (string, error)) error {
	server, err := checkServer(c.Server)
	if err != nil {
		return err
	}
	c.Server = server
	token, err := tokenFromFile(lookup)
	switch {
	case err == nil:
		// net/http refuses to send a value httpguts refuses, as a transport
		// error naming no channel, so load refuses it here instead.
		if !httpguts.ValidHeaderFieldValue(token) {
			return fmt.Errorf("%s names a file holding a character a header value cannot carry, such as a second line ending; write the token on one line", EnvTokenFile)
		}
		// A header drops the token's trailing spaces and tabs, and the server
		// refuses a padded token, so the token kept, and every redaction
		// needle, is the trimmed form.
		c.Token = textproto.TrimString(token)
	case errors.As(err, new(*envx.MissingError)):
		c.Token = textproto.TrimString(c.Token)
		if !httpguts.ValidHeaderFieldValue(c.Token) {
			return errors.New("token holds a character a header value cannot carry; write the token on one line")
		}
	default:
		return err
	}
	if c.Token == "" {
		return fmt.Errorf("token is missing: set token: <token>, or %s to a file holding it", EnvTokenFile)
	}
	if c.Host = strings.TrimSpace(c.Host); c.Host == "" {
		if h, err := hostname(); err == nil {
			c.Host = h
		}
	}
	c.Provider = strings.TrimSpace(c.Provider)
	if c.Pin != "" {
		if _, err := parsePin(c.Pin); err != nil {
			return err
		}
	}
	return c.normalizeRepos()
}

// tokenFromFile reads the token from the file EnvTokenFile names, as envx
// reads every secret file; lookup is shown only EnvTokenFile, so GRELOT_TOKEN
// itself is never a channel. An unset EnvTokenFile is a *envx.MissingError.
func tokenFromFile(lookup func(string) (string, bool)) (string, error) {
	src := envx.Source{Lookup: func(name string) (string, bool) {
		if name != EnvTokenFile {
			return "", false
		}
		return lookup(name)
	}}
	token, err := src.Secret(tokenKey)
	switch {
	case err == nil:
		return token.Reveal(), nil
	case errors.As(err, new(*envx.MissingError)):
		return "", err
	case errors.Is(err, envx.ErrBlankSecretFilePath):
		return "", fmt.Errorf("%s is set but blank: unset it or name the token's file", EnvTokenFile)
	default:
		return "", fmt.Errorf("%w; set %s to a readable file holding the token, or unset it", err, EnvTokenFile)
	}
}

// checkServer answers the server URL with no trailing slash: http or https,
// a host name or IP address, and no user, query or fragment.
func checkServer(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("server is missing: set server: <url of the grelot server>")
	}
	if _, err := parseServer(raw); err != nil {
		return "", err
	}
	return strings.TrimRight(raw, "/"), nil
}

// readPin sets Pin from the pin: value the decoder resolved, an alias
// followed: no key is no pin, and any present value but a non-empty string,
// null and empty included, is refused, since it would read as no pin and
// trust the system's roots.
func (c *Config) readPin() error {
	n := &c.PinYAML
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch {
	case n.Kind == 0:
		return nil
	case n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" || n.Value == "":
		return errPinNotPEM
	}
	c.Pin = n.Value
	return nil
}

// schemeHTTPS is the URL scheme of a TLS server or proxy.
const schemeHTTPS = "https"

// parseServer parses a server URL as checkServer takes it. A port alone,
// as in https://:443, names no host: it would dial this machine, and TLS
// would have no name to check the certificate against. A bare "?" or "#"
// is refused as a query or fragment is, since every route the client
// appends would land after it.
func parseServer(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != schemeHTTPS) || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || u.Opaque != "" {
		// The raw URL is never quoted: its user or query can hold a credential.
		return nil, errors.New("server is not an http or https URL with a host and no user, query or fragment: set server: https://<host>[:<port>]")
	}
	return u, nil
}

// normalizeRepos keys the alias map by normalized remote, since every
// lookup normalizes first, and refuses a value that is not one path
// component, since it becomes one in every canonical path.
func (c *Config) normalizeRepos() error {
	if len(c.Repos) == 0 {
		return nil
	}
	out := make(map[string]string, len(c.Repos))
	for remote, name := range c.Repos {
		// No refusal quotes the remote, raw or normalized, or a name not yet
		// known to be one path component: a remote's user can hold a
		// credential, which git's scp form keeps in the normalized path, and
		// a remote written as the name carries it there.
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return errors.New("repos: a remote's name must be one path component, the repo name")
		}
		norm, ok := canon.RemoteKey(remote)
		if !ok {
			return fmt.Errorf("repos: the remote named %q is not a git remote with a host, such as github.com/<owner>/<repo>", name)
		}
		if prev, dup := out[norm]; dup && prev != name {
			return fmt.Errorf("repos: the remotes named %q and %q are two spellings of one remote", prev, name)
		}
		out[norm] = name
	}
	c.Repos = out
	return nil
}

// checkMode refuses a config file others can read when it holds a token.
// Go ignores the mode bits on Windows, where the user's AppData ACL guards
// the file (https://pkg.go.dev/os#Chmod).
func checkMode(info fs.FileInfo, holdsToken bool) error {
	if runtime.GOOS == "windows" || !holdsToken || info.Mode().Perm()&0o077 == 0 {
		return nil
	}
	return fmt.Errorf("holds the token and is mode %o, readable by others", info.Mode().Perm())
}
