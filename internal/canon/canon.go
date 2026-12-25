// Package canon maps local paths to grelot's canonical form and back. A path
// inside a git clone with a remote is <root>/<repo>/<rel>, named by the
// remote and never by where the clone sits, so every host names one file the
// same way; any other path stays local, cleaned, in slash form.
package canon

import (
	"context"
	"errors"
	"iter"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// workTree is what git reports for a directory inside a working tree.
type workTree struct {
	Toplevel string // in git's slash form
	GitDir   string // this working tree's own git dir
	Prefix   string // the directory relative to Toplevel: "" or ending in "/"
	Remote   string // origin's URL, else the only remote's, else ""
}

// gitReader reads working trees; execGit runs the git binary.
type gitReader interface {
	// WorkTree describes the working tree holding dir, answering false when
	// dir is in none.
	WorkTree(ctx context.Context, dir string) (workTree, bool, error)
}

// Clone is the working tree a path lies in.
type Clone struct {
	Toplevel string
	GitDir   string
	Remote   string // normalized; "" when the clone has no usable remote
	Repo     string // the canonical <repo>; "" when Remote is
}

// Location is a local path's canonical form.
type Location struct {
	Clone     *Clone // nil outside any working tree
	Canonical string
}

// Resolver canonicalizes paths under one path root.
type Resolver struct {
	git    gitReader
	isDir  func(string) bool
	exists func(string) bool
	clones *Clones
	repos  map[string]string
	root   string
	system string
	msys   string // MSYSTEM: set in an MSYS shell such as Git Bash
	home   string
	temp   string
}

// New is the Resolver for this host under the server's path root, with the
// client config's repos aliases (normalized remote to <repo>). It records
// each clone it meets in clones, which may be nil.
func New(root string, repos map[string]string, clones *Clones) *Resolver {
	home, _ := os.UserHomeDir()
	return &Resolver{
		git:    execGit{},
		isDir:  func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() },
		exists: func(p string) bool { _, err := os.Stat(p); return err == nil },
		clones: clones,
		repos:  repos,
		root:   path.Clean(root),
		system: runtime.GOOS,
		msys:   os.Getenv("MSYSTEM"),
		home:   home,
		temp:   os.TempDir(),
	}
}

// Path is the canonical form of local, a path on this host, relative ones
// against the working directory. It fails when git or the working directory
// does.
func (r *Resolver) Path(ctx context.Context, local string) (Location, error) {
	if p, ok := r.unconverted(local); ok {
		return Location{Canonical: p}, nil
	}
	if p, ok := r.grelotForm(local); ok {
		return Location{Canonical: p}, nil
	}
	p, err := r.absolute(local)
	if err != nil {
		return Location{}, err
	}
	dir, tail := r.nearestDir(p)
	if dir == "" {
		return Location{Canonical: r.outside(p)}, nil
	}
	wt, ok, err := r.git.WorkTree(ctx, dir)
	if err != nil {
		return Location{}, err
	}
	if !ok {
		return Location{Canonical: r.outside(p)}, nil
	}
	c := r.clone(wt)
	if c.Remote == "" {
		return Location{Canonical: r.outside(p), Clone: &c}, nil
	}
	r.clones.record(c.Remote, c.Toplevel)
	return Location{Canonical: path.Join(r.root, c.Repo, wt.Prefix, tail), Clone: &c}, nil
}

// ErrStray answers Target for an empty path, or a relative one that names no
// existing file or folder in a clone with a remote.
var ErrStray = errors.New("a relative path that names nothing in a clone")

// Target is Path for a path that names a thread or a reservation. An empty
// local, or a relative one naming no existing file or folder in a clone with
// a remote, answers ErrStray: the working directory alone would pick the
// path.
func (r *Resolver) Target(ctx context.Context, local string) (Location, error) {
	if local == "" {
		return Location{}, ErrStray
	}
	if p := r.slash(local); r.isAbs(p) || strings.HasPrefix(p, "/") {
		return r.Path(ctx, local)
	}
	abs, err := r.absolute(local)
	if err != nil {
		return Location{}, err
	}
	if !r.exists(abs) {
		return Location{}, ErrStray
	}
	loc, err := r.Path(ctx, local)
	if err == nil && (loc.Clone == nil || loc.Clone.Repo == "") {
		return Location{}, ErrStray
	}
	return loc, err
}

// Paths yields Path of each local in order, a failing one's error in its
// place, asking git about each directory once.
func (r *Resolver) Paths(ctx context.Context, locals []string) iter.Seq2[Location, error] {
	return func(yield func(Location, error) bool) {
		once := *r
		once.git = &onceGit{git: r.git, seen: map[string]onceAnswer{}}
		for _, local := range locals {
			if !yield(once.Path(ctx, local)) {
				return
			}
		}
	}
}

// onceGit answers each directory's WorkTree from git's first answer there.
type onceGit struct {
	git  gitReader
	seen map[string]onceAnswer
}

var _ gitReader = (*onceGit)(nil)

type onceAnswer struct {
	wt workTree
	ok bool
}

func (g *onceGit) WorkTree(ctx context.Context, dir string) (workTree, bool, error) {
	if a, ok := g.seen[dir]; ok {
		return a.wt, a.ok, nil
	}
	wt, ok, err := g.git.WorkTree(ctx, dir)
	if err != nil {
		return workTree{}, false, err
	}
	g.seen[dir] = onceAnswer{wt: wt, ok: ok}
	return wt, ok, nil
}

func (r *Resolver) clone(wt workTree) Clone {
	c := Clone{Toplevel: wt.Toplevel, GitDir: wt.GitDir}
	if norm, ok := NormalizeRemote(wt.Remote); ok {
		c.Remote, c.Repo = norm, repoName(norm, r.repos)
	}
	return c
}

// From is file as a tool on this host resolves it from the folder dir: file
// itself when absolute or, on Windows, drive-relative (C:x); on dir's volume
// (see volume) when rooted with no drive (\x, which Windows reads on the
// current volume); else under dir. ok is false when file is not absolute and
// dir is "", or holds no volume for a rooted file.
func (r *Resolver) From(file, dir string) (string, bool) {
	p, d := r.slash(file), r.slash(dir)
	switch {
	case r.isAbs(p), r.windows() && hasDrive(p):
		return file, true
	case d == "":
		return "", false
	case strings.HasPrefix(p, "/"):
		v := r.volume(d)
		if v == "" {
			return "", false
		}
		return r.clean(v + p), true
	}
	return r.clean(d + "/" + p), true
}

// absolute is local made absolute and cleaned, in slash form; a Windows path
// keeps its drive, C:/x.
func (r *Resolver) absolute(local string) (string, error) {
	p := r.slash(local)
	if !r.isAbs(p) {
		a, err := filepath.Abs(local)
		if err != nil {
			return "", err
		}
		p = r.slash(a)
	}
	return r.clean(p), nil
}

// grelotForm is local cleaned when, on Windows, it is a rooted path with no
// drive (/workspace/x): the form the manual tells agents to write repository
// paths in. Resolving it would join it to the current drive and give
// /<drive>/workspace/x.
func (r *Resolver) grelotForm(local string) (string, bool) {
	p := r.slash(local)
	if !r.windows() || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return "", false
	}
	return path.Clean(p), true
}

// msysMarker is the file that marks a folder as an MSYS install's root, the
// folder an MSYS shell calls /: Git for Windows and MSYS2 both ship it.
const msysMarker = "/usr/bin/msys-2.0.dll"

// AsTyped is arg as the agent typed it: a grelot path under the root that an
// MSYS shell rewrote is given back as that path (see unconverted), and any
// other argument is returned unchanged.
func (r *Resolver) AsTyped(arg string) string {
	if p, ok := r.unconverted(arg); ok {
		return p
	}
	return arg
}

// unconverted is the grelot form a path under the root had before an MSYS
// shell rewrote it. Such a shell hands a native program the argument
// /workspace/x as <install>/workspace/x (C:/Program Files/Git/workspace/x in
// Git Bash), so a path is taken back when MSYSTEM is set, it is a drive path
// holding the root, the part before the root is an MSYS install, and that
// install holds no folder of the root's name, which would make the path a
// real local one.
func (r *Resolver) unconverted(local string) (string, bool) {
	if !r.windows() || r.msys == "" || r.root == "/" {
		return "", false
	}
	p := r.slash(local)
	if !hasDrive(p) {
		return "", false
	}
	for i := 0; ; {
		j := strings.Index(p[i:], r.root)
		if j < 0 {
			return "", false
		}
		i += j
		install, rest := p[:i], p[i:]
		if (len(rest) == len(r.root) || rest[len(r.root)] == '/') &&
			r.exists(install+msysMarker) && !r.isDir(install+r.root) {
			return path.Clean(rest), true
		}
		i += len(r.root)
	}
}

func (r *Resolver) slash(p string) string {
	if r.windows() {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return p
}

func (r *Resolver) isAbs(p string) bool {
	if r.windows() {
		return hasDrive(p) && len(p) > 2 && p[2] == '/' || strings.HasPrefix(p, "//")
	}
	return strings.HasPrefix(p, "/")
}

func hasDrive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ('a' <= p[0] && p[0] <= 'z' || 'A' <= p[0] && p[0] <= 'Z')
}

// clean is path.Clean keeping a Windows volume whole: a drive root stays C:/,
// not the drive-relative C:, and a share or verbatim prefix keeps its
// leading //.
func (r *Resolver) clean(p string) string {
	if v := r.volume(p); strings.HasPrefix(v, "//") {
		return v + path.Clean("/"+p[len(v):])
	}
	c := path.Clean(p)
	if r.windows() && len(c) == 2 && hasDrive(c) {
		c += "/"
	}
	return c
}

// volume is the prefix of a Windows path in slash form that a rooted path
// joined onto it keeps, as filepath.VolumeName finds it on Windows: C:,
// //server/share, //?/C: or //?/UNC/server/share (//./ alike); "" for none,
// and always on another OS.
func (r *Resolver) volume(p string) string {
	if !r.windows() {
		return ""
	}
	if hasDrive(p) {
		return p[:2]
	}
	if !strings.HasPrefix(p, "//") {
		return ""
	}
	if strings.HasPrefix(p, "//?/") || strings.HasPrefix(p, "//./") {
		rest := p[4:]
		switch {
		case hasDrive(rest):
			return p[:6]
		case len(rest) >= 4 && strings.EqualFold(rest[:4], "UNC/"):
			return prefixTo(p, 8, 2)
		}
		return prefixTo(p, 4, 1)
	}
	return prefixTo(p, 2, 2)
}

// prefixTo is p up to the end of its n non-empty components from i, "" when
// p holds fewer.
func prefixTo(p string, i, n int) string {
	for range n {
		j := strings.IndexByte(p[i:], '/')
		if j == 0 {
			return ""
		}
		if j < 0 {
			if i == len(p) {
				return ""
			}
			i = len(p)
			continue
		}
		i += j + 1
	}
	return strings.TrimSuffix(p[:i], "/")
}

// nearestDir splits p into its nearest existing directory at or above it and
// the rest, so a file not written yet still canonicalizes. dir is "" when no
// directory on p's way to the root exists.
func (r *Resolver) nearestDir(p string) (dir, tail string) {
	for {
		if r.isDir(p) {
			return p, tail
		}
		v := r.volume(p)
		parent := r.clean(v + path.Dir(p[len(v):]))
		if parent == p {
			return "", ""
		}
		tail = path.Join(path.Base(p), tail)
		p = parent
	}
}

// outside is the canonical form of a path in no clone with a remote: the path
// itself, with a Windows drive as a first component, C:/x/y as /c/x/y, since
// a canonical path is a slash path with no drive on every OS.
func (r *Resolver) outside(p string) string {
	if r.windows() && hasDrive(p) {
		return path.Join("/", strings.ToLower(p[:1]), p[2:])
	}
	return path.Clean("/" + strings.TrimLeft(p, "/"))
}

func (r *Resolver) windows() bool { return r.system == "windows" }

// fold is p as compared on this system: Windows paths ignore case.
func (r *Resolver) fold(p string) string {
	if r.windows() {
		return strings.ToLower(p)
	}
	return p
}
