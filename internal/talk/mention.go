//go:build linux

package talk

import (
	"regexp"
	"slices"
	"strings"
)

// mention is an @name that stands alone: not inside an address such as
// ann@home, and not a package such as @scope/name.
var mention = regexp.MustCompile(`(^|[^\w@/.\-])@([a-z0-9][a-z0-9-]*)(/?)`)

// mentions lists the names text speaks to, once each and in order. A name in
// code or in a quoted line speaks to nobody.
func mentions(text string) []string {
	var out []string
	fence := ""
	for l := range strings.Lines(text) {
		trimmed := strings.TrimSpace(l)
		open, marks := turnFence(fence, trimmed)
		fence = open
		if marks || fence != "" || strings.HasPrefix(trimmed, ">") {
			continue
		}
		for _, m := range mention.FindAllStringSubmatch(withoutCode(l), -1) {
			name := strings.TrimRight(m[2], "-")
			if m[3] == "" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// turnFence reports whether line opens or ends a block of code, given the
// fence that is open, "" for none, and which fence is open after the line.
func turnFence(open, line string) (after string, marks bool) {
	mark := fenceOf(line)
	switch {
	case mark == "":
		return open, false
	case open == "":
		return mark, true
	case strings.HasPrefix(mark, open) && line == mark:
		return "", true
	}
	return open, false
}

// fenceOf is the run of three or more ` or ~ that begins l, "" for none.
func fenceOf(l string) string {
	for _, c := range []string{"`", "~"} {
		if rest := strings.TrimLeft(l, c); len(l)-len(rest) >= 3 && (c == "~" || !strings.Contains(rest, "`")) {
			return l[:len(l)-len(rest)]
		}
	}
	return ""
}

// withoutCode is l with a blank for each piece of code between equal runs
// of backticks.
func withoutCode(l string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(l, '`')
		if i < 0 {
			return b.String() + l
		}
		rest := strings.TrimLeft(l[i:], "`")
		run := l[i : len(l)-len(rest)]
		end := closing(rest, run)
		if end < 0 { // no code: the backticks stand for themselves
			b.WriteString(l[:i+len(run)])
			l = rest
			continue
		}
		b.WriteString(l[:i] + " ")
		l = rest[end+len(run):]
	}
}

// closing is where a run of exactly run's length begins in s, or -1.
func closing(s, run string) int {
	for at := 0; ; {
		i := strings.IndexByte(s[at:], '`')
		if i < 0 {
			return -1
		}
		i += at
		n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		if n == len(run) {
			return i
		}
		at = i + n
	}
}
