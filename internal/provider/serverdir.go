package provider

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
)

// Secret is a door secret's value, kept hidden until a header renders it.
type Secret interface{ Reveal() string }

// SecretResolver answers the value of the door secret name, or the problem
// that names why it cannot be read: one line naming the variable that
// failed and why, never a value or a path. The server builds it from its
// environment.
type SecretResolver func(name string) (value Secret, problem string)

// ServerDoor is one http door the server pushes through, with the file it
// came from.
type ServerDoor struct {
	Door *Door
	File string
}

// ServerDoors are the http doors of the server's providers folder, their
// secrets resolved.
type ServerDoors struct {
	doors   []ServerDoor
	secrets []string
}

// LoadServerDir loads the server's providers folder, read as LoadSet reads a
// layer: the full schema, extends unresolved, only http doors kept, each
// secret read through resolve. A file that fails to load, whose secret
// resolve refuses, or whose door can match an identity an earlier file's
// door (by file name) matches is skipped and returned in skipped, for the
// caller's one "provider invalid" line each; no error text carries a value.
// A missing folder holds no doors; another read error is returned.
func LoadServerDir(fsys fs.FS, resolve SecretResolver) (doors *ServerDoors, skipped []*LoadError, err error) {
	files, err := readLayers([]fs.FS{fsys})
	if err != nil {
		return nil, nil, err
	}
	doors = &ServerDoors{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		p, err := loadFile(name, files[name])
		if err != nil {
			le, ok := errors.AsType[*LoadError](err)
			if !ok {
				le = &LoadError{Provider: name, Problem: err.Error()}
			}
			skipped = append(skipped, le)
			continue
		}
		if le := doors.add(p, resolve); le != nil {
			skipped = append(skipped, le)
		}
	}
	return doors, skipped, nil
}

// add keeps p's http doors when every secret resolves and no door conflicts,
// all or none of them.
func (s *ServerDoors) add(p *Provider, resolve SecretResolver) *LoadError {
	fail := func(door, problem string) *LoadError {
		return &LoadError{Provider: p.Name, Key: "doors", Problem: "door " + door + ": " + problem}
	}
	var kept []ServerDoor
	var values []string
	for i := range p.Doors {
		d := &p.Doors[i]
		if d.Transport != TransportHTTP {
			continue
		}
		for _, other := range slices.Concat(s.doors, kept) {
			if overlaps(d.Match, other.Door.Match) {
				return fail(d.Name, fmt.Sprintf("can serve the identities door %s of provider %s serves", other.Door.Name, other.File))
			}
		}
		resolved, problem := resolveSecrets(d, resolve)
		if problem != "" {
			return fail(d.Name, problem)
		}
		kept = append(kept, ServerDoor{Door: d, File: p.Name})
		values = append(values, resolved...)
	}
	s.doors = append(s.doors, kept...)
	s.secrets = append(s.secrets, values...)
	return nil
}

// resolveSecrets reads each secret d's headers name through resolve and
// binds it, returning the values in clear for the server's log redaction,
// or the problem that names the failed one.
func resolveSecrets(d *Door, resolve SecretResolver) (values []string, problem string) {
	resolved := map[string]Secret{}
	for _, name := range d.secretNames() {
		v, problem := resolve(name)
		if problem != "" {
			return nil, problem
		}
		resolved[name] = v
		values = append(values, v.Reveal())
	}
	if err := d.ResolveSecrets(func(name string) (Secret, error) { return resolved[name], nil }); err != nil {
		return nil, err.Error()
	}
	return values, ""
}

// overlaps reports whether two match rules can select one identity: the same
// provider, and the same host or either one left out.
func overlaps(a, b Match) bool {
	return a.Provider == b.Provider && (a.Host == "" || b.Host == "" || a.Host == b.Host)
}

// For returns the door that serves an identity of provider on host, if any.
func (s *ServerDoors) For(provider, host string) (ServerDoor, bool) {
	for _, d := range s.doors {
		if m := d.Door.Match; m.Provider == provider && (m.Host == "" || m.Host == host) {
			return d, true
		}
	}
	return ServerDoor{}, false
}

// All lists the loaded doors, sorted by file name, then as listed.
func (s *ServerDoors) All() []ServerDoor { return slices.Clone(s.doors) }

// Secrets lists every resolved secret value, the redaction needles for the
// server's log lines.
func (s *ServerDoors) Secrets() []string { return slices.Clone(s.secrets) }
