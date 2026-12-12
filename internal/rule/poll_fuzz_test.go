package rule

import (
	"strings"
	"testing"
)

// FuzzValidOption_grammar checks ValidOption against the grammar spelled
// out byte by byte: 1 to 24 bytes, the first a letter or a digit, the rest
// letters, digits, '.', '_' or '-'.
func FuzzValidOption_grammar(f *testing.F) {
	for _, s := range []string{"A", "A2", "opt-1", "v1.2", "-a", "é", strings.Repeat("k", 25), "", "a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, key string) {
		const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		want := len(key) >= 1 && len(key) <= 24 && strings.IndexByte(alnum, key[0]) >= 0
		for i := 1; want && i < len(key); i++ {
			want = strings.IndexByte(alnum+"._-", key[i]) >= 0
		}
		if got := ValidOption(key); got != want {
			t.Fatalf("ValidOption(%q) = %v; want %v", key, got, want)
		}
	})
}
