//go:build linux

package server

import (
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/cplieger/go/core/secretscan"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// written is a text that somebody sends: the field it stands in, and the word of the part of a tree it belongs to.
type written struct{ field, text, part string }

// secret is the first of these texts that looks like it holds a password or a key, with an empty kind for none. What the user
// writes is not looked at.
func (c *caller) secret(all ...written) (s secret) {
	if c.as.ID == rule.User {
		return s
	}
	for _, w := range all {
		if len(w.text) > rule.MaxDocument { // it is refused, and to look at it takes a second for each MiB
			continue
		}
		if kind, line, found := looksSecret(w.text); found {
			return secret{written: w, kind: kind, line: line, by: c.who()}
		}
	}
	return s
}

type secret struct {
	written
	by   rule.Who
	kind string
	line int
}

// warning says it of what became of the call.
func (s secret) warning(p *store.Posted) *wire.Secret {
	if s.kind == "" {
		return nil
	}
	i := &p.Item
	if p.Part != nil {
		i = p.Part
	}
	out := &wire.Secret{Kind: s.kind, Field: s.field, Line: wire.Count(s.line), Item: wire.Number(i.ID), Of: kindOf(i), State: wire.State(i.State)}
	if no, blocked := errors.AsType[*store.Error](i.Can(s.by, i.Created).Take); blocked && out.State.Finished() {
		out.TakeBlocked = string(no.Code)
	}
	return out
}

func kindOf(i *store.Item) wire.Kind {
	switch {
	case i.Document:
		return wire.KindDocument
	case i.Question != nil:
		return wire.KindQuestion
	case i.State != "":
		return wire.KindWork
	}
	return wire.KindMessage
}

func deref[T ~string](text *T) string {
	if text == nil {
		return ""
	}
	return string(*text)
}

// A long text is looked at in pieces, of which each begins with the end of the one before, so that no key is cut in every one.
const (
	pieceMost = secretscan.MaxInput - 1
	pieceBoth = 16 << 10
)

// looksSecret finds the first thing in a text that looks like a password or a key: its kind, by the name of the gitleaks rule,
// and the line it begins on.
func looksSecret(text string) (kind string, line int, found bool) {
	for from := 0; ; {
		end := min(len(text), from+pieceMost)
		if i := strings.LastIndexByte(text[from:end], '\n'); end < len(text) && i > pieceBoth {
			end = from + i + 1
		}
		if kind, at, found := secretAt(text[from:end]); found {
			return kind, 1 + strings.Count(text[:from+at], "\n"), true
		}
		if end == len(text) {
			return "", 0, false
		}
		from = end - pieceBoth
		if i := strings.IndexByte(text[from:end], '\n'); i >= 0 {
			from += i + 1
		}
	}
}

// secretAt says where a secret begins in a piece of a text. The library does not say it, so this looks for the shortest
// beginning that still has one, and then for the shortest end of that.
func secretAt(piece string) (kind string, at int, found bool) {
	if kind, found = judged(piece); !found {
		return "", 0, false
	}
	starts := []int{0}
	for i := range len(piece) - 1 {
		if piece[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	ends := slices.Concat(starts[1:], []int{len(piece)})
	end := ends[sort.Search(len(ends)-1, func(i int) bool { _, has := judged(piece[:ends[i]]); return has })]
	last := sort.Search(len(starts), func(i int) bool {
		if starts[i] >= end {
			return true
		}
		_, has := judged(piece[starts[i]:end])
		return !has
	})
	at = starts[max(last-1, 0)]
	if is, has := judged(piece[at:end]); has {
		kind = is
	}
	return kind, at, true
}

// judged asks the library as if a line followed: of the last one it takes all that stands before it for a part.
func judged(text string) (kind string, found bool) {
	if ownKey.MatchString(text) {
		return "grelot-key", true
	}
	return secretscan.Match(text + "\n")
}

var ownKey = regexp.MustCompile(people.KeyPrefix + "[0-9a-f]{64}")
