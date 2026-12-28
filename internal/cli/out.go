package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/safetext"
)

// printer is the one place through which everything goes that grelot prints. No text of
// another agent moves the cursor, turns the direction of a line or begins one of grelot's
// own.
type printer struct {
	w   io.Writer
	err error // of the first write that failed: nothing is written behind it
}

// say prints a line of grelot's own words. What stands in them comes from elsewhere.
func (p *printer) say(format string, args ...any) { p.write(line(format, args...) + "\n") }

func line(format string, args ...any) string {
	for i, a := range args {
		switch v := a.(type) {
		case string:
			args[i] = safetext.Line(v)
		case error:
			args[i] = safetext.Line(v.Error())
		}
	}
	return fmt.Sprintf(format, args...)
}

func (p *printer) text(s string) { p.write(strings.TrimRight(s, "\n") + "\n") }

// length is how many characters something has when it is printed.
func (r *run) length(show func(*run)) int {
	var b strings.Builder
	shadow := *r
	shadow.out = &printer{w: &b}
	show(&shadow)
	return utf8.RuneCountInString(b.String())
}

// quote prints lines that somebody else wrote, each behind a mark.
func (p *printer) quote(lines []string) {
	for _, l := range lines {
		p.write(strings.TrimRight("  | "+safetext.Line(l), " ") + "\n")
	}
}

// json prints an answer of the server. A letter that must not reach a terminal stands in it
// by its number.
func (p *printer) json(body []byte) {
	var b strings.Builder
	for _, r := range strings.TrimSpace(string(body)) {
		if safetext.Line(string(r)) != string(r) && r != '\n' {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	p.write(b.String() + "\n")
}

func (r *run) outJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	r.out.json(b)
	return r.out.lost()
}

func (p *printer) write(s string) {
	if p.err != nil {
		return
	}
	_, p.err = io.WriteString(p.w, strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		clean, _ := utf8.DecodeRuneInString(safetext.Line(string(r)))
		return clean
	}, s))
}

func (p *printer) lost() error {
	if p.err == nil {
		return nil
	}
	return fmt.Errorf("the output could not be written: %w", p.err)
}

var bare = regexp.MustCompile(`^(?:[A-Za-z/_.][A-Za-z0-9/_.:=+-]*|\d+)$`)

// unwritable stands for a value that no quotes carry through both shells.
const unwritable = "\x00"

// quoted is a value as one word of a command that bash and PowerShell read alike. PowerShell
// takes the typographic quotes for plain ones.
func quoted(v string) string {
	switch {
	case bare.MatchString(v):
		return v
	case safetext.Line(v) != v || strings.ContainsAny(v, "\"`\u201c\u201d\u201e"):
		return unwritable
	case !strings.ContainsAny(v, "'\u2018\u2019\u201a\u201b"):
		return "'" + v + "'"
	case !strings.ContainsAny(v, `$\!`):
		return `"` + v + `"`
	}
	return unwritable
}

// opt is an option of a command with its value, "" without one.
func opt(name, v string) string {
	switch q := quoted(v); {
	case v == "":
		return ""
	case q[0] == '"': // a tool's own check knows no word that is half in such quotes
		return "--" + name + " " + q
	default:
		return "--" + name + "=" + q
	}
}

// toRun is a finished command to print, of grelot's own words and of those that quoted and opt
// give. otherwise stands in its place when a value cannot be written.
func (r *run) toRun(otherwise string, words ...string) string {
	all := append([]string{"grelot", opt("provider", r.providerFlag), opt("as", r.helper)}, words...)
	line := strings.Join(slices.DeleteFunc(all, func(w string) bool { return w == "" }), " ")
	if strings.Contains(line, unwritable) {
		return otherwise
	}
	return "`" + line + "`"
}

const dayAndMinute = "2006-01-02 15:04 UTC"

func stamp(t time.Time) string { return t.UTC().Format(dayAndMinute) }

// since is a time in the past with how long that is ago.
func (r *run) since(t time.Time) string {
	d := max(r.Now().Sub(t), 0)
	n, unit := int(d.Minutes()), "minute"
	switch {
	case d < time.Minute:
		return stamp(t) + " (just now)"
	case d >= 48*time.Hour:
		n, unit = int(d.Hours()/24), "day"
	case d >= 2*time.Hour:
		n, unit = int(d.Hours()), "hour"
	}
	return stamp(t) + " (" + count(n, unit) + ")"
}

// count is a number with its word, as in "1 day" and "3 days".
func count(n int, word string) string {
	if n != 1 {
		word += "s"
	}
	return fmt.Sprintf("%d %s", n, word)
}

// names are agents as the commands take them.
func names(all []string) string {
	return strings.Join(each(all, func(n string) string { return "@" + n }), ", ")
}

func each[T any](all []T, word func(T) string) []string {
	words := make([]string, len(all))
	for i, v := range all {
		words[i] = word(v)
	}
	return words
}

// sayAll prints a line with several things in it, and none when there are none.
func (r *run) sayAll(format string, words []string) {
	if len(words) > 0 {
		r.out.say(format, strings.Join(words, ", "))
	}
}

func short(s string, most int) string {
	r := []rune(s)
	if len(r) <= most {
		return s
	}
	return string(r[:most-1]) + "…"
}

func firstLine(s string) string {
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
