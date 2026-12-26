// Package safetext makes text from the server, other agents and the
// network safe to print on one terminal line, takes known secrets out of
// it, and checks a value an HTTP header can carry. It uses only the
// standard library, so the client links no text library.
package safetext

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// redactedMark stands in for every run of runes a secret touches.
const redactedMark = "[redacted]"

// unsafeRune reports whether r must not reach a single-line sink: the C0
// controls (CR and LF included), DEL, the C1 controls, the Unicode
// bidirectional controls and the line and paragraph separators. Each could
// move the cursor, end the line, reorder the text or start an escape
// sequence.
func unsafeRune(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || bidiControl(r) ||
		r == '\u2028' || r == '\u2029'
}

// bidiControl reports whether r is one of Unicode's Bidi_Control format
// characters, the set unicode.Bidi_Control holds.
func bidiControl(r rune) bool {
	return r == '\u061c' || r == '\u200e' || r == '\u200f' ||
		(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}

func mapLine(r rune) rune {
	if unsafeRune(r) {
		return ' '
	}
	return r
}

// Line is s safe for one terminal line: each unsafe rune becomes a space,
// and each byte that is not valid UTF-8 becomes U+FFFD.
func Line(s string) string { return strings.Map(mapLine, s) }

// JSON is the JSON text b safe to print: each unsafe rune becomes its \u
// escape, so a program reads the same values. In valid JSON a tab, LF or CR
// stands only between tokens: a tab and LF pass and a CR becomes a space.
func JSON(b []byte) string {
	var out strings.Builder
	for _, r := range strings.ReplaceAll(string(b), "\r", " ") {
		if unsafeRune(r) && r != '\t' && r != '\n' {
			fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			out.WriteRune(r)
		}
	}
	return out.String()
}

// Redact is Line(s) with "[redacted]" in place of every run of runes that
// an occurrence of a non-empty secret touches, in s or in Line(s),
// overlapping occurrences included. Every occurrence is found before any
// rune is replaced, so no mark can break a match, and no occurrence in s
// or its sanitized form survives.
func Redact(s string, secrets ...string) string {
	needles := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret != "" {
			needles = append(needles, secret)
		}
	}
	slices.Sort(needles)
	needles = slices.Compact(needles)
	t := Line(s)
	inS, inT := occurrences(s, needles), occurrences(t, needles)
	if inS == nil && inT == nil {
		return t
	}
	var b strings.Builder
	marking := false
	// Line maps each rune of s, a malformed byte included, to exactly one
	// rune of t, so i and j step through the same rune.
	for i, j := 0, 0; i < len(s); {
		_, size := utf8.DecodeRuneInString(s[i:])
		_, width := utf8.DecodeRuneInString(t[j:])
		switch {
		case !touched(inS, i, i+size) && !touched(inT, j, j+width):
			b.WriteString(t[j : j+width])
			marking = false
		case !marking:
			b.WriteString(redactedMark)
			marking = true
		}
		i, j = i+size, j+width
	}
	return b.String()
}

// occurrences flags every byte of text an occurrence of a needle covers,
// overlapping ones included, or answers nil when no needle occurs.
func occurrences(text string, needles []string) []bool {
	var hit []bool
	for _, needle := range needles {
		marked := 0
		for from := 0; ; {
			i := strings.Index(text[from:], needle)
			if i < 0 {
				break
			}
			start := from + i
			if hit == nil {
				hit = make([]bool, len(text))
			}
			// Past the bytes already flagged, each byte is written once
			// however often a self-overlapping needle matches.
			for k := max(start, marked); k < start+len(needle); k++ {
				hit[k] = true
			}
			marked, from = start+len(needle), start+1
		}
	}
	return hit
}

func touched(hit []bool, from, to int) bool {
	return hit != nil && slices.Contains(hit[from:to], true)
}

// HeaderValue reports whether v can be sent as an HTTP header field value
// (RFC 9110 field-value): no byte below 0x20 but a horizontal tab, and no
// DEL. net/http refuses to send any other value, with a transport error
// that names no field.
func HeaderValue(v string) bool {
	for i := range len(v) {
		if c := v[i]; (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}
