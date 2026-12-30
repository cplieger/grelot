// Package update replaces the running grelot client with the client of
// the version its server names, for grelot update: from the release's
// binary and checksum, or, when the version has no binary for this
// system, with go install. It prints only text it writes itself, naming a
// network failure by its class, and the installed client's local lines.
package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/grelot/internal/client"
	"github.com/cplieger/grelot/internal/safetext"
	"github.com/cplieger/grelot/internal/version"
)

// The bounds of one update.
const (
	discoverTimeout = 10 * time.Second
	downloadTimeout = 5 * time.Minute
	verifyTimeout   = 30 * time.Second
	// waitDelay bounds the wait for a child's output once it has exited.
	waitDelay      = time.Second
	maxSum         = 1 << 10
	maxBinary      = 64 << 20
	maxRedirects   = 5
	maxVersionBody = 4 << 10
	maxReport      = 16 << 10
	// staleLock is when a Windows update lock is taken as left behind by
	// an update that died.
	staleLock = 10 * time.Minute
	moveTries = 10
)

// movePause is how long an update waits before it moves a file once more.
var movePause = 500 * time.Millisecond

// Release is where the client binaries of a release tag are published:
// <Release><tag>/<asset>, and <asset>.sha256 beside each.
const Release = "https://github.com/cplieger/grelot/releases/download/"

// releaseHosts are the hosts GitHub redirects a release download to.
var releaseHosts = []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"}

// errNoAsset is a version whose release has no client binary for this
// system: every dev tag.
var errNoAsset = errors.New("no client binary")

// Server is what a server says of itself.
type Server struct {
	App string `json:"app"` // its version
	API string `json:"api"`
}

// Discover asks a server which version it is. That takes no token, and follows no redirect.
func Discover(ctx context.Context, rt http.RoundTripper, server string) (says Server, err error) {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+"/api/version", http.NoBody)
	if err != nil {
		return says, err
	}
	c := &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return says, fmt.Errorf("the server %s cannot be reached: %s", server, client.Failure(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return says, fmt.Errorf("the server answered %d when it was asked for its version", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxVersionBody))
	switch {
	case err != nil:
		return says, fmt.Errorf("the server's version cannot be read: %s", client.Failure(ctx, err))
	case json.Unmarshal(data, &says) != nil || says.App == "":
		return says, errors.New("the server does not say which version it is")
	}
	return says, nil
}

// Plan is what update does. Only Decide makes one that installs.
type Plan struct {
	target  string // the server's version
	install bool
}

// Installs reports whether the plan replaces the client: false when the
// two are in step.
func (p Plan) Installs() bool { return p.install }

// Decide checks target, the server's version, against current, this
// client's, by version.SkewOf: target must be a release tag, a client in
// step with it installs nothing, and one ahead of it, or one that cannot
// be ordered, installs it only with downgrade. The refusal of a target
// that is not a tag names no part of it: the server wrote it.
func Decide(current, target string, downgrade bool) (Plan, error) {
	if _, ok := version.Parse(target); !ok {
		return Plan{}, errors.New("the server's version is not a release tag, so it names no client to install: install the client built from the same source as the server, then check both with grelot version")
	}
	p := Plan{target: target}
	switch version.SkewOf(current, target) {
	case version.InStep:
		return p, nil
	case version.Behind:
	case version.Ahead:
		if !downgrade {
			return Plan{}, fmt.Errorf("the server's %s is older than this client's %s: run grelot update --downgrade to install it", target, current)
		}
	case version.Unordered:
		if !downgrade {
			return Plan{}, fmt.Errorf("this client is %s, which grelot cannot order against the server's %s: run grelot update --downgrade to install %s anyway", current, target, target)
		}
	}
	p.install = true
	return p, nil
}

// windows is the GOOS whose running binary cannot be replaced in place.
const windows = "windows"

// Updater installs a plan's target over the binary at Exe.
type Updater struct {
	// Transport carries the release downloads, which follow redirects
	// only to releaseHosts.
	Transport http.RoundTripper
	// LookPath and Command find and run go, and run the installed client.
	LookPath func(file string) (string, error)
	Command  func(ctx context.Context, name string, args ...string) *exec.Cmd
	// Rename moves a file, os.Rename outside tests.
	Rename func(oldpath, newpath string) error
	Now    func() time.Time
	Out    io.Writer
	// Provider is the tool that somebody has chosen for this command, "" for the one that is found.
	Provider string
	// Release is the download prefix, the Release constant outside tests.
	Release string
	// Exe is the running client's resolved path; GOOS and GOARCH name its
	// system, the release binary it takes, and PID the process.
	Exe, GOOS, GOARCH string
	PID               int
}

// Install puts a plan's program in the place of the one that runs, as [Updater.Install] says.
func Install(ctx context.Context, plan Plan, rt http.RoundTripper, out io.Writer, provider string) (says []string, err error) {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return nil, fmt.Errorf("grelot cannot find its own program: %w", err)
	}
	u := Updater{
		Transport: rt, Out: out, Release: Release, LookPath: exec.LookPath, Command: exec.CommandContext, Rename: os.Rename, Now: time.Now, Provider: provider,
		Exe: exe, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, PID: os.Getpid(),
	}
	return u.Install(ctx, plan)
}

// redirectError is a redirect a download refuses. It names nothing of the
// redirect's URL, which the answering host wrote.
type redirectError string

func (e redirectError) Error() string { return string(e) }

// checkRedirect follows at most maxRedirects redirects, each to an https
// URL with no user on a host of releaseHosts.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return redirectError(fmt.Sprintf("the download was redirected more than %d times; nothing was changed", maxRedirects))
	}
	u := req.URL
	if u.Scheme != "https" || u.User != nil || !slices.ContainsFunc(releaseHosts, func(h string) bool { return strings.EqualFold(h, u.Hostname()) }) {
		return redirectError("the download was redirected off GitHub's release hosts; nothing was changed")
	}
	return nil
}

// asset is the client binary's file name for the updater's system.
func (u *Updater) asset() string { return u.program("grelot-" + u.GOOS + "-" + u.GOARCH) }

// program is the file name of a program called name on the updater's
// system.
func (u *Updater) program(name string) string {
	if u.GOOS == windows {
		return name + ".exe"
	}
	return name
}

// Install puts plan's target client in place of Exe: the release's binary when it has one for
// this system, else a go install of it when go is on PATH. The new program runs once before
// that, and what it says of its own is returned. A failure leaves Exe as it was, but for the
// Windows restore failure, which names the file to put back.
func (u *Updater) Install(ctx context.Context, plan Plan) (says []string, err error) {
	if !plan.Installs() {
		return nil, errors.New("there is nothing to install")
	}
	staged, err := u.download(ctx, plan.target)
	if errors.Is(err, errNoAsset) {
		staged, err = u.goInstall(ctx, plan.target)
	}
	if err != nil {
		return nil, err
	}
	says, err = u.try(ctx, staged, plan.target)
	switch {
	case err != nil:
		_ = os.Remove(staged)
		return nil, fmt.Errorf("the new grelot %s does not run on this machine (%w), so the old one stays", plan.target, err)
	case u.GOOS == windows:
		return says, u.replaceAside(staged)
	}
	if err := u.Rename(staged, u.Exe); err != nil {
		_ = os.Remove(staged)
		return nil, fmt.Errorf("%s cannot be replaced: %w", u.Exe, err)
	}
	syncDir(filepath.Dir(u.Exe))
	return says, nil
}

// serverLine starts the first line grelot version prints from the server's
// answer; every line before it is the client's own.
const serverLine = "grelot server "

// try runs a new program's grelot version before it takes the place of the old one. It
// returns what the program says of its own, between its first line and the one about the
// server, each line made safe.
func (u *Updater) try(ctx context.Context, program, target string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	out := &cappedBuffer{max: maxReport}
	args := []string{"version"}
	if u.Provider != "" {
		args = []string{"--provider", u.Provider, "version"}
	}
	cmd := u.Command(ctx, program, args...)
	cmd.Stdout = out
	cmd.WaitDelay = waitDelay
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	first, rest, _ := strings.Cut(string(out.data), "\n")
	if strings.TrimSpace(first) != "grelot client "+target {
		return nil, errors.New("it says that it is another version")
	}
	own, _, whole := strings.Cut("\n"+rest, "\n"+serverLine)
	if !whole {
		return nil, nil
	}
	var says []string
	for l := range strings.Lines(own) {
		if l = safetext.Line(strings.TrimSpace(l)); l != "" {
			says = append(says, l)
		}
	}
	return says, nil
}

// cappedBuffer keeps the first max bytes written to it and drops the rest. It takes every
// write whole, so the child never sees one fail.
type cappedBuffer struct {
	data []byte
	max  int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := max(b.max-len(b.data), 0)
	b.data = append(b.data, p[:min(room, len(p))]...)
	return len(p), nil
}

// download stages the release's binary for this system after checking it
// against the release's checksum file; errNoAsset when either is absent.
func (u *Updater) download(ctx context.Context, target string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	base := u.Release + target + "/" + u.asset()
	var sum bytes.Buffer
	if err := u.get(ctx, base+".sha256", maxSum, &sum); err != nil {
		return "", err
	}
	want, err := parseSum(sum.Bytes(), u.asset())
	if err != nil {
		return "", err
	}
	return u.stage(func(f io.Writer) error {
		h := sha256.New()
		if err := u.get(ctx, base, maxBinary, io.MultiWriter(f, h)); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != want {
			return fmt.Errorf("%s does not match its checksum file; nothing was changed", base)
		}
		return nil
	})
}

// get copies url's body, of at most limit bytes, into w; errNoAsset on a
// 404.
func (u *Updater) get(ctx context.Context, url string, limit int64, w io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: u.Transport, CheckRedirect: checkRedirect}).Do(req)
	if re, ok := errors.AsType[redirectError](err); ok {
		return re
	}
	if err != nil {
		return fmt.Errorf("grelot update could not download %s: %s", url, client.Failure(ctx, err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return errNoAsset
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s answered %d", url, resp.StatusCode)
	case resp.ContentLength > limit:
		return fmt.Errorf("%s is over %d bytes", url, limit)
	}
	n, err := io.Copy(w, netReader{io.LimitReader(resp.Body, limit+1)})
	if ne, ok := errors.AsType[*netError](err); ok {
		return fmt.Errorf("grelot update could not download %s: %s", url, client.Failure(ctx, ne.err))
	}
	if err == nil && n > limit {
		err = fmt.Errorf("%s is over %d bytes", url, limit)
	}
	return err
}

// netReader marks the errors of the body it reads, so get tells them from
// its writer's.
type netReader struct{ r io.Reader }

func (n netReader) Read(p []byte) (int, error) {
	k, err := n.r.Read(p)
	if err != nil && err != io.EOF {
		err = &netError{err: err}
	}
	return k, err
}

// netError is a body's read error, which get names by its class alone.
type netError struct{ err error }

func (*netError) Error() string { return "the download failed" }

// sumLine is a checksum file's one line, as sha256sum writes it.
var sumLine = regexp.MustCompile(`^([0-9a-f]{64}) {2}(\S+)\n?$`)

// parseSum reads a checksum file that names asset: its lowercase hex sum.
func parseSum(data []byte, asset string) (string, error) {
	m := sumLine.FindSubmatch(data)
	if len(m) != 3 || string(m[2]) != asset {
		return "", fmt.Errorf("the checksum file of %s is not one line of its SHA-256 and its name", asset)
	}
	return string(m[1]), nil
}

// goInstall builds target's client with go install into a fresh folder
// and stages it; with no go on PATH it answers the line to run instead.
// go builds for its own system, as the user's own go install would, and
// relays its module proxy's words, so its output is never printed.
func (u *Updater) goInstall(ctx context.Context, target string) (string, error) {
	pkg := version.Package(target)
	what := fmt.Sprintf("grelot %s has no client binary for %s/%s", target, u.GOOS, u.GOARCH)
	goPath, err := u.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("%s and go is not on PATH; with Go installed, run: go install %s", what, pkg)
	}
	fmt.Fprintf(u.Out, "%s; building it with go install %s\n", what, pkg)
	bin, err := os.MkdirTemp("", "grelot-update-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(bin)
	cmd := u.Command(ctx, goPath, "install", pkg)
	cmd.Env = append(os.Environ(), "GOBIN="+bin)
	cmd.WaitDelay = waitDelay
	if rerr := cmd.Run(); rerr != nil {
		return "", fmt.Errorf("go install %s failed (%w); nothing was changed: run go install %s yourself to see why", pkg, rerr, pkg)
	}
	name := u.program("grelot")
	src, err := os.Open(filepath.Join(bin, name))
	if err != nil {
		return "", fmt.Errorf("go install %s left no %s: %w", pkg, name, err)
	}
	defer src.Close()
	return u.stage(func(f io.Writer) error {
		_, err := io.Copy(f, src)
		return err
	})
}

// stage writes what fill writes into the new file .update-<pid>-<exe>
// beside Exe, whose name still ends as a program's does, then gives it the running binary's mode and syncs it; the
// file is removed when any step fails.
func (u *Updater) stage(fill func(io.Writer) error) (string, error) {
	info, err := os.Stat(u.Exe)
	if err != nil {
		return "", err
	}
	staged := filepath.Join(filepath.Dir(u.Exe), ".update-"+strconv.Itoa(u.PID)+"-"+filepath.Base(u.Exe))
	f, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("grelot update could not write beside %s: %w", u.Exe, err)
	}
	err = fill(f)
	if err == nil {
		err = f.Chmod(info.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(staged)
		return "", err
	}
	return staged, nil
}

// replaceAside is Windows' replace, where the running binary cannot be
// written over but can be renamed: under the update lock it moves Exe
// aside, moves staged in, and puts Exe back when that fails.
func (u *Updater) replaceAside(staged string) error {
	dir, name := filepath.Dir(u.Exe), filepath.Base(u.Exe)
	release, err := u.lock(filepath.Join(dir, "."+name+".update.lock"))
	if err != nil {
		_ = os.Remove(staged)
		return err
	}
	defer release()
	removeAsides(dir, name)
	aside := filepath.Join(dir, name+".old-"+strconv.Itoa(u.PID)+"-"+strconv.FormatInt(u.Now().UnixNano(), 10))
	if aerr := u.move(u.Exe, aside); aerr != nil {
		_ = os.Remove(staged)
		return fmt.Errorf("grelot update could not move %s aside: %w", u.Exe, aerr)
	}
	err = u.move(staged, u.Exe)
	if err == nil {
		return nil
	}
	_ = os.Remove(staged)
	if rerr := u.move(aside, u.Exe); rerr != nil {
		return fmt.Errorf("grelot update could not put the new client in place (%w) nor the old one back (%w): the old client is %s; restore it with Move-Item -LiteralPath %s -Destination %s", err, rerr, aside, psQuote(aside), psQuote(u.Exe))
	}
	return fmt.Errorf("grelot update could not put the new client in place: %w; the old one is back", err)
}

// move renames a file, and tries for some seconds: a scanner can still hold a program that
// has just run.
func (u *Updater) move(from, to string) (err error) {
	for n := range moveTries {
		if n > 0 {
			time.Sleep(movePause)
		}
		if err = u.Rename(from, to); err == nil {
			return nil
		}
	}
	return err
}

// psQuote is s as a PowerShell literal string: each of PowerShell's
// single-quote characters is doubled.
func psQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		if strings.ContainsRune("'\u2018\u2019\u201a\u201b", r) {
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// lock takes the update lock file, removing one older than staleLock.
// Only a file that exists names another update; any other failure is its
// own.
func (u *Updater) lock(file string) (release func(), err error) {
	for range 2 {
		f, oerr := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if oerr == nil {
			if cerr := f.Close(); cerr != nil {
				_ = os.Remove(file)
				return nil, fmt.Errorf("grelot update could not take its lock %s: %w", file, cerr)
			}
			return func() { _ = os.Remove(file) }, nil
		}
		if !errors.Is(oerr, os.ErrExist) {
			return nil, fmt.Errorf("grelot update could not take its lock %s: %w", file, oerr)
		}
		info, serr := os.Stat(file)
		if serr != nil || u.Now().Sub(info.ModTime()) < staleLock {
			break
		}
		_ = os.Remove(file)
	}
	return nil, fmt.Errorf("another grelot update holds %s: wait for it, or delete the file if none runs", file)
}

// removeAsides removes the files earlier updates moved aside; one still
// running stays until a later update.
func removeAsides(dir, name string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	aside := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `\.old-[0-9]+-[0-9]+$`)
	for _, e := range entries {
		if e.Type().IsRegular() && aside.MatchString(e.Name()) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// syncDir makes a rename in dir durable where the system can; a failure
// leaves the rename in place.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}
