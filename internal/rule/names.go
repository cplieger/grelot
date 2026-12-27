package rule

import (
	"regexp"
	"slices"
	"strings"
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,46}[a-z0-9]\z`)
	// taken are words of the commands that stand where a name can.
	taken = []string{"user", "all", "here", "everyone", "mine"}
	// called finds a name with its sign in front. A link comes first, so that one
	// inside it is passed over.
	called = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://\S+|(?:^|[^\pL\pN_])@([\pL\pN_-]+)(?:/([\pL\pN_-]+))?`)
)

// ValidName reports whether an agent, or a helper beside its agent, can have
// this name: 2 to 48 small letters, digits and dashes, with no dash at an end.
func ValidName(s string) bool { return namePattern.MatchString(s) && !slices.Contains(taken, s) }

// Names lists who is called with @ in a text, once each and in order, a helper
// as agent/helper. What stands in code or in a quoted line calls nobody.
func Names(text string) []string {
	var names []string
	for part := range strings.SplitSeq(ownWords(text), "\n\n") {
		for _, m := range called.FindAllStringSubmatch(withoutSpans(part), -1) {
			name, helper := nameIn(m[1]), nameIn(m[2])
			if name == "" {
				continue
			}
			if helper != "" {
				name += "/" + helper
			}
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

func nameIn(s string) string {
	s = strings.TrimRight(strings.ToLower(s), "-")
	if !namePattern.MatchString(s) {
		return ""
	}
	return s
}

// ownWords is a Markdown text without its blocks of code and its quoted lines.
// An empty line is left of each of them, and of a line of blanks.
func ownWords(text string) string {
	var own strings.Builder
	open := "" // the fence of the block of code the line lies in
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		fence := fenceOf(line)
		switch {
		case open != "":
			if fence == line && strings.HasPrefix(fence, open) {
				open = ""
			}
		case fence != "":
			open = fence
		case !strings.HasPrefix(line, ">"):
			own.WriteString(line)
		}
		own.WriteByte('\n')
	}
	return own.String()
}

// fenceOf is the fence that begins a line, three or more ticks or tildes.
func fenceOf(line string) string {
	for _, mark := range []string{"`", "~"} {
		rest := strings.TrimLeft(line, mark)
		fence := line[:len(line)-len(rest)]
		if len(fence) >= 3 && (mark == "~" || !strings.Contains(rest, mark)) {
			return fence
		}
	}
	return ""
}

// withoutSpans is a paragraph without the code in its lines: what stands between
// two equally long runs of ticks.
func withoutSpans(part string) string {
	var out strings.Builder
	for {
		start := strings.IndexByte(part, '`')
		if start < 0 {
			out.WriteString(part)
			return out.String()
		}
		out.WriteString(part[:start])
		out.WriteByte(' ')
		n := ticks(part[start:])
		part = part[start+n:]
		if end := spanEnd(part, n); end > 0 {
			part = part[end:]
		}
	}
}

// spanEnd is the place behind the next run of just n ticks, 0 without one.
func spanEnd(s string, n int) int {
	for i := 0; i < len(s); {
		next := strings.IndexByte(s[i:], '`')
		if next < 0 {
			return 0
		}
		i += next
		run := ticks(s[i:])
		i += run
		if run == n {
			return i
		}
	}
	return 0
}

func ticks(s string) int { return len(s) - len(strings.TrimLeft(s, "`")) }
