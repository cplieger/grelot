package yamlite

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

type inner struct {
	Name string `yaml:"name"`
}

type sample struct {
	Inner   `yaml:",inline"`
	Ptr     *inner              `yaml:"ptr"`
	Map     map[string]string   `yaml:"map"`
	Lists   map[string][]string `yaml:"lists"`
	Text    string              `yaml:"text"`
	Ints    []int               `yaml:"ints"`
	Strings []string            `yaml:"strings"`
	Wait    time.Duration       `yaml:"wait"`
	N       int                 `yaml:"n"`
	On      bool                `yaml:"on"`
}

// Inner is the inline struct sample embeds.
type Inner struct {
	Kind string `yaml:"kind"`
}

// Each value decodes as go-yaml v4 decodes it into the same struct.
func TestDecode_matchesGoYAML(t *testing.T) {
	cases := []struct{ name, in string }{
		{"strings keep their spelling", "text: 1.10\nstrings: [true, 017, null, '', ~x]\n"},
		{"a null list item of a value type is left out", "ints: [404, null, 410]\n"},
		{"a null list item of a string is left out", "strings: [a, ~, b]\n"},
		{"ints in go-yaml's spellings", "ints: [0x194, 404.0, 1_000, 017, 0o17, +5, -0]\nn: 1e3\n"},
		{"a zero duration in any spelling", "wait: 00\n"},
		{"a duration", "wait: 1m30s\n"},
		{"a quoted duration", "wait: '45s'\n"},
		{"YAML 1.1 bools", "on: yes\n"},
		{"a quoted 1.1 bool", "on: 'off'\n"},
		{"a null map key is left out", "map: {~: x, a: b, c: ~}\n"},
		{"an inline struct", "kind: thing\nptr: {name: p}\n"},
		{"an empty flow mapping makes the pointer", "ptr: {}\n"},
		{"a null pointer stays nil", "ptr: ~\n"},
		{"maps of lists", "lists: {a: [x, y], b: []}\n"},
		{"a top-level flow mapping", "{text: t, n: 2}\n"},
		{"a literal line starting with a tab", "text: |\n  one\n  \ttwo\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			var lite, v4 sample
			if err := root.Decode(&lite); err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if err := yaml.Unmarshal([]byte(c.in), &v4); err != nil {
				t.Fatalf("go-yaml: %v", err)
			}
			if !reflect.DeepEqual(lite, v4) {
				t.Errorf("yamlite %+v\ngo-yaml %+v", lite, v4)
			}
		})
	}
}

// A refusal names the key path of a struct field, but only the position of
// a map entry: a map's keys are the user's text, a remote URL with a login
// for one.
func TestDecode_errorsNameNoMapKey(t *testing.T) {
	const secret = "user:sentinel-pw-41@github.com/o/r"
	for _, in := range []string{
		"map: {'https://" + secret + "': [x]}\n",
		"lists: {'https://" + secret + "': {a: b}}\n",
	} {
		root, err := Parse([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		var s sample
		err = root.Decode(&s)
		if err == nil || strings.Contains(err.Error(), "sentinel") || !strings.Contains(err.Error(), "entry 1") {
			t.Errorf("Decode = %v, want a refusal naming entry 1 and no key", err)
		}
	}
}

func TestDecode_refusesWhatGoYAMLRefuses(t *testing.T) {
	for _, in := range []string{"n: 1.5\n", "n: x\n", "wait: 5\n", "wait: 0.0\n", "wait: 0e3\n", "on: maybe\n", "on: 'true'\n", "ints: [a]\n", "unknown: 1\n"} {
		root, err := Parse([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		var lite, v4 sample
		if err := root.Decode(&lite); err == nil {
			t.Errorf("Decode(%q) succeeded, want a refusal", in)
		}
		var doc yaml.Node
		if yaml.Unmarshal([]byte(in), &doc) == nil && doc.Decode(&v4) == nil && !strings.HasPrefix(in, "unknown") {
			t.Errorf("go-yaml decodes %q, so yamlite should too", in)
		}
	}
}

// An unknown key is named only when it reads as a field name; another, a
// URL with a login for one, is refused without its text.
func TestDecode_unknownKeyNamedOnlyWhenWordLike(t *testing.T) {
	for in, want := range map[string]string{
		"surprise: 1\n":                       `unknown configuration key "surprise"`,
		"'https://me:sentinel-pw@h/o/r': 1\n": "an unknown configuration key",
	} {
		root, err := Parse([]byte(in))
		if err != nil {
			t.Fatal(err)
		}
		var s sample
		err = root.Decode(&s)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "sentinel") {
			t.Errorf("Decode = %v, want %q and no login", err, want)
		}
	}
}

// An inline map, which go-yaml fills with the keys left over, leaves its
// keys unknown instead of panicking.
func TestDecode_inlineMapIsNotRead(t *testing.T) {
	var out struct {
		Extra map[string]string `yaml:",inline"`
	}
	root, err := Parse([]byte("a: b\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Decode(&out); err == nil || !strings.Contains(err.Error(), "unknown configuration key") {
		t.Errorf("Decode = %v, want the key refused as unknown", err)
	}
}

// A long run of blank lines in a block scalar costs one pass.
func TestParse_longBlankRunIsLinear(t *testing.T) {
	in := "text: |-\n  a\n" + strings.Repeat("\n", 400000) + "  b\n"
	start := time.Now()
	root, err := Parse([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	var s sample
	if err := root.Decode(&s); err != nil || len(s.Text) != 400003 {
		t.Fatalf("Decode: %v, %d bytes", err, len(s.Text))
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Parse took %v on 400000 blank lines, want one pass", took)
	}
}
