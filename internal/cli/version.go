package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/version"
)

// versionTimeout bounds grelot version's and grelot update's one call, so a server that is
// down costs a person a short wait for the client's own line.
const versionTimeout = 5 * time.Second

// version prints this client's build, then the server's version or why it
// is unknown, then the line naming the client to install when the status
// line's skew rule names one. It exits 0 once the client's line is out:
// the server's part is informational.
func (r *run) version(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot version takes no arguments")
	}
	fmt.Fprintln(r.Stdout, "grelot client "+safe(r.Build))
	server, err := r.serverVersion(ctx, false)
	if err != nil {
		fmt.Fprintln(r.Stdout, "grelot server unknown: "+strings.TrimPrefix(safe(err.Error()), "grelot: "))
		return nil
	}
	fmt.Fprintln(r.Stdout, "grelot server "+server)
	if line := (&client.Status{Client: r.Version, ServerVersion: server}).Line(); line != "" {
		fmt.Fprintln(r.Stdout, line)
	}
	return nil
}

// update prints the server's version, the line that installs the client
// of that version and each hook-file notice due. It reads the version as no one, so a client
// below the server's floor still gets the line.
func (r *run) update(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot update takes no arguments")
	}
	server, err := r.serverVersion(ctx, true)
	if err != nil {
		return err
	}
	if _, ok := version.Parse(server); !ok {
		return fmt.Errorf("grelot: the server names its version %s, which is no grelot release (vX.Y.Z or vX.Y.Z-dev.N), so there is no client to install", safe(server))
	}
	fmt.Fprintln(r.Stdout, "grelot server "+server)
	fmt.Fprintln(r.Stdout, version.Install(server))
	for _, line := range hookFileLines(r.ConfigDir, r.Providers) {
		fmt.Fprintln(r.Stdout, line)
	}
	return nil
}

// serverVersion is the version the server's GET /api/v1/version answers,
// asked as no one when anonymous.
func (r *run) serverVersion(ctx context.Context, anonymous bool) (string, error) {
	cfg, err := r.config()
	if err != nil {
		return "", err
	}
	a, err := client.NewOnceAPI(cfg, r.Version, r.ConfigDir, r.Lookup)
	if err != nil {
		return "", err
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = versionTimeout
	}
	var out struct {
		Version string `json:"version"`
	}
	req := &client.Request{Method: http.MethodGet, Path: "/api/v1/version", Timeout: timeout, Anonymous: anonymous}
	if _, err := a.Do(ctx, req, &out); err != nil {
		return "", err
	}
	if out.Version == "" {
		return "", errors.New("the server's answer names no version")
	}
	return safe(out.Version), nil
}
