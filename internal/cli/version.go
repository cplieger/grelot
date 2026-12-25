package cli

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
)

// versionTimeout bounds grelot version's one call, so a server that is
// down costs a person a short wait for the client's own line.
const versionTimeout = 5 * time.Second

// version prints this client's build, then the hook-file notes of the
// detected host, then the server's version or why it is unknown, then the
// line naming the client to install when the status line's skew rule
// names one. Every line before the server's is the client's own, which is
// all grelot update relays of an installed client's. It exits 0 once the
// client's line is out: the rest is informational.
func (r *run) version(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot version takes no arguments")
	}
	fmt.Fprintln(r.Stdout, "grelot client "+safe(r.Build))
	r.printHookFileNotes()
	server, err := r.serverVersion(ctx)
	if err != nil {
		fmt.Fprintln(r.Stdout, "grelot server unknown: "+strings.TrimPrefix(safe(err.Error()), "grelot: "))
		return nil
	}
	fmt.Fprintln(r.Stdout, "grelot server "+safe(server))
	if line := (&client.Status{Client: r.Version, ServerVersion: server}).Line(); line != "" {
		fmt.Fprintln(r.Stdout, line)
	}
	return nil
}

// serverVersion asks the server for its version, as nobody.
func (r *run) serverVersion(ctx context.Context) (string, error) {
	cfg, err := r.config()
	if err != nil {
		return "", err
	}
	a, err := client.NewOnceAPI(cfg, r.Lookup, r.Version, r.ConfigDir)
	if err != nil {
		return "", err
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = versionTimeout
	}
	var got struct {
		Version string `json:"version"`
	}
	if _, err := a.Do(ctx, &client.Request{Method: http.MethodGet, Path: "/api/version", Timeout: timeout}, &got); err != nil {
		return "", err
	}
	if got.Version == "" {
		return "", errNoServer
	}
	return got.Version, nil
}
