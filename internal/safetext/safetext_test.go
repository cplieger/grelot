package safetext

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The tables port go/textsafe's tests of SanitizeSingleLine and
// RedactSingleLineCapped (with no cap), the two the client used, so the
// policy the client prints under stays the library's.

func TestLine(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"LF replaced", "a\nb", "a b"},
		{"CR replaced", "a\rb", "a b"},
		{"CRLF replaced", "line1\r\nline2", "line1  line2"},
		{"C0 escape introducer", "a\x1b[2Jb", "a [2Jb"},
		{"C1 CSI", "a\u009bb", "a b"},
		{"bidi RLO", "a\u202eb", "a b"},
		{"line separator", "a\u2028b", "a b"},
		{"forged log record", "ok\nlevel=ERROR fake", "ok level=ERROR fake"},
		{"plain unicode unchanged", "葬送のフリーレン", "葬送のフリーレン"},
		{"empty string", "", ""},
		{"lone continuation byte", "a\xffb", "a\ufffdb"},
		{"truncated multibyte", "a\xe8\x91b", "a\ufffd\ufffdb"},
		{"surrogate half encoding", "a\xed\xa0\x80b", "a\ufffd\ufffd\ufffdb"},
		{"invalid byte beside unsafe rune", "\xff\x1b", "\ufffd "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Line(tt.in)
			if got != tt.want {
				t.Errorf("Line(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("Line(%q) = %q is not valid UTF-8", tt.in, got)
			}
		})
	}
}

// Every rune is checked against the standard library's tables: the unsafe
// set is the Cc controls, Bidi_Control and the two separators, 79 runes,
// pinned so a widening is a reviewed change.
func TestUnsafeRuneMatchesUnicode(t *testing.T) {
	count := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		bidi := unicode.Is(unicode.Bidi_Control, r)
		if got := bidiControl(r); got != bidi {
			t.Fatalf("bidiControl(%U) = %v, unicode.Bidi_Control says %v", r, got, bidi)
		}
		want := unicode.IsControl(r) || bidi || r == '\u2028' || r == '\u2029'
		if got := unsafeRune(r); got != want {
			t.Fatalf("unsafeRune(%U) = %v, want %v", r, got, want)
		}
		if want {
			count++
		}
	}
	if count != 79 {
		t.Errorf("unsafeRune holds %d runes, want 79 (Cc 65, Bidi_Control 12, U+2028, U+2029)", count)
	}
}

func TestRedact(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		secrets []string
		want    string
	}{
		{"CR split secret joined by sanitizing", "auth pass\rword ok", []string{"pass word"}, "auth [redacted] ok"},
		{"invalid byte joined into a U+FFFD secret", "k=a\xffb;", []string{"a\ufffdb"}, "k=[redacted];"},
		{"invalid-UTF-8 secret inside a rune redacts the whole rune", "a\xffb", []string{"\xef"}, "a[redacted]b"},
		{"invalid-UTF-8 secret ending inside a rune redacts the whole rune", "a\xffb", []string{"\xbd"}, "a[redacted]b"},
		{"unsafe rune inside a secret", "x to\x1bken y", []string{"to\x1bken"}, "x [redacted] y"},
		{"stray continuation byte between ASCII keeps its neighbours", "A\x82B", []string{"\x82"}, "A[redacted]B"},
		{"stray continuation byte at the start", "\x82B", []string{"\x82"}, "[redacted]B"},
		{"stray continuation byte at the end", "A\x82", []string{"\x82"}, "A[redacted]"},
		{"stray continuation byte after a valid rune keeps the rune", "é\x82", []string{"\x82"}, "é[redacted]"},
		{"raw prefix overlaps a CR-joined secret", "user=bob\rpw end", []string{"bob pw", "user=b"}, "[redacted] end"},
		{"raw prefix inside a CR-joined secret", "auth pass\rword ok", []string{"pass word", "auth pas"}, "[redacted] ok"},
		{"raw occurrence overlaps sanitized ones of the same secret", "a\ra a", []string{"a a"}, "[redacted]"},
		{"empty secret dropped", "abc", []string{""}, "abc"},
		{"duplicate secrets", "a key b key", []string{"key", "key"}, "a [redacted] b [redacted]"},
		{"shorter secret listed first", "x apikey123 y", []string{"key", "apikey123"}, "x [redacted] y"},
		{"longer secret listed first", "x apikey123 y", []string{"apikey123", "key"}, "x [redacted] y"},
		{"overlapping secrets", "<abcdef>", []string{"abcd", "cdef"}, "<[redacted]>"},
		{"overlapping occurrences of one secret", "<aaaa>", []string{"aaa"}, "<[redacted]>"},
		{"adjacent occurrences", "keykey", []string{"key"}, "[redacted]"},
		{"adjacent different secrets", "<key1key2>", []string{"key2", "key1"}, "<[redacted]>"},
		{"no secrets", "a\x1bb", nil, "a b"},
		{"a long text is never cut", strings.Repeat("x", 1<<16) + "key", []string{"key"}, strings.Repeat("x", 1<<16) + "[redacted]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Redact(tt.in, tt.secrets...); got != tt.want {
				t.Errorf("Redact(%q, %q) = %q, want %q", tt.in, tt.secrets, got, tt.want)
			}
		})
	}
	t.Run("the caller's secrets are left as given", func(t *testing.T) {
		secrets := []string{"b", "a", "", "b"}
		want := slices.Clone(secrets)
		Redact("a b", secrets...)
		if !slices.Equal(secrets, want) {
			t.Errorf("secrets = %q after the call, want %q", secrets, want)
		}
	})
}

func TestHeaderValue(t *testing.T) {
	for _, c := range []struct {
		in string
		ok bool
	}{
		{"", true},
		{"Bearer abc.DEF_123-~+/=", true},
		{"tab\tinside", true},
		{"space inside and at the end ", true},
		{"é and \xff bytes above ASCII", true},
		{"line\nfeed", false},
		{"carriage\rreturn", false},
		{"nul\x00", false},
		{"del\x7f", false},
		{"\x1f unit separator", false},
	} {
		if got := HeaderValue(c.in); got != c.ok {
			t.Errorf("HeaderValue(%q) = %v, want %v", c.in, got, c.ok)
		}
	}
}

// Whatever Redact is given, its output holds no unsafe rune, is valid
// UTF-8, and holds no secret outside a mark.
func FuzzRedact(f *testing.F) {
	f.Add("auth pass\rword ok", "pass word", "auth pas")
	f.Add("a\xffb", "\xef", "")
	f.Add("<aaaa>", "aaa", "aa")
	f.Fuzz(func(t *testing.T, s, a, b string) {
		got := Redact(s, a, b)
		if !utf8.ValidString(got) {
			t.Fatalf("Redact(%q) = %q is not valid UTF-8", s, got)
		}
		if strings.ContainsFunc(got, unsafeRune) {
			t.Fatalf("Redact(%q) = %q holds an unsafe rune", s, got)
		}
		// The text between marks is Line(s)'s own, so a secret found there
		// would be an occurrence Redact missed.
		between := strings.ReplaceAll(got, redactedMark, "\x00")
		for _, secret := range []string{a, b} {
			if secret != "" && !strings.Contains(secret, "\x00") && strings.Contains(between, secret) {
				t.Fatalf("Redact(%q, %q, %q) = %q still holds %q", s, a, b, got, secret)
			}
		}
	})
}
