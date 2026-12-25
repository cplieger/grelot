package yamlite

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"

	"go.yaml.in/yaml/v4"
)

// shape is a document tree in the form both parsers can give: a scalar's
// text, whether it is a string and whether it is null, and a collection's
// kind and children.
type shape struct {
	Value   string
	Content []shape
	Kind    byte
	Str     bool
	Null    bool
}

func liteShape(n *Node) shape {
	switch n.kind {
	case mappingNode, sequenceNode:
		s := shape{Kind: map[kind]byte{mappingNode: 'm', sequenceNode: 's'}[n.kind]}
		for _, c := range n.Content {
			s.Content = append(s.Content, liteShape(c))
		}
		return s
	}
	return shape{Kind: 'v', Value: n.Value, Str: n.str(), Null: n.null()}
}

func v4Shape(n *yaml.Node) shape {
	switch n.Kind {
	case yaml.DocumentNode:
		return v4Shape(n.Content[0])
	case yaml.MappingNode, yaml.SequenceNode:
		s := shape{Kind: map[yaml.Kind]byte{yaml.MappingNode: 'm', yaml.SequenceNode: 's'}[n.Kind]}
		for _, c := range n.Content {
			s.Content = append(s.Content, v4Shape(c))
		}
		return s
	case yaml.ScalarNode:
		return shape{Kind: 'v', Value: n.Value, Str: n.Tag == "!!str" || n.Tag == "!!timestamp", Null: n.Tag == "!!null"}
	}
	return shape{Kind: 'a'}
}

// differ answers how yamlite and go-yaml v4 read data apart, "" when they
// agree. A document yamlite refuses agrees with anything.
func differ(data []byte) string {
	lite, err := Parse(data)
	if err != nil {
		return ""
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "yamlite accepted a document go-yaml refuses: " + err.Error()
	}
	v4Empty := len(doc.Content) == 0 || (doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].Tag == "!!null")
	if lite == nil || v4Empty {
		if lite == nil && v4Empty {
			return ""
		}
		return "one parser read an empty document"
	}
	if a, b := liteShape(lite), v4Shape(&doc); !reflect.DeepEqual(a, b) {
		return "the trees differ"
	}
	return ""
}

// fences are the YAML blocks of a Markdown file.
var fences = regexp.MustCompile("(?s)```ya?ml\n(.*?)```")

// corpus is every shipped provider file and every YAML block of the docs.
func corpus(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	files, err := filepath.Glob("../../providers/*.yaml")
	if err != nil || len(files) < 7 {
		t.Fatalf("found %d shipped provider files (%v), want 7", len(files), err)
	}
	docs, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := filepath.Glob("../../docs/hosts/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = data
	}
	for _, f := range append(docs, hosts...) {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, m := range fences.FindAllSubmatch(data, -1) {
			out[f+"#"+string(rune('a'+i))] = m[1]
		}
	}
	return out
}

// Every shipped provider file and docs example reads the same under both
// parsers, and yamlite accepts each shipped file.
func TestParse_matchesGoYAML(t *testing.T) {
	for name, data := range corpus(t) {
		t.Run(filepath.Base(name), func(t *testing.T) {
			if _, err := Parse(data); err != nil && strings.HasSuffix(name, ".yaml") {
				t.Fatalf("Parse refused a shipped file: %v", err)
			}
			if d := differ(data); d != "" {
				t.Error(d)
			}
		})
	}
}

func TestParse_readsTheSubset(t *testing.T) {
	cases := []struct {
		name, in string
	}{
		{"block mapping and sequence", "a: 1\nb:\n  - x\n  - y\nc:\n  d: e\n"},
		{"compact mapping in a sequence", "doors:\n  - name: one\n    layer: 2\n  - name: two\n"},
		{"indentless sequence", "a:\n- x\n- y\nb: z\n"},
		{"nested flow", "hooks: {source: {path: source, take_over: [clear]}, n: [1, [2, 3], {}]}\n"},
		{"plain with braces, quotes and #", "url: http://h/{{path .Session}}/n#x\nauth: Bearer {{secret \"t\"}}\n"},
		{"quotes and escapes", "a: 'it''s'\nb: \"tab\\there \\u00e9 \\x41 \\e[1m\"\nc: \"\"\n"},
		{"folded and literal", "a: >-\n  one\n  two\n\n  three\n    more\n  end\nb: |\n  keep\n   this\nc: |-\n  x\n\nd: >\n  y\n"},
		{"comments and a leading ---", "# head\n---\na: 1 # one\n# mid\nb: 'q' # two\n"},
		{"null forms", "a:\nb: ~\nc: null\nd: ''\n"},
		{"numbers and bools stay text", "a: 1.10\nb: 0x1F\nc: true\nd: 017\ne: 1_000\n"},
		{"a multi-line plain value", "a: one\n  two\n\n  three\nb: x\n"},
		{"CRLF line ends", "a: 1\r\nb:\r\n  - x\r\n"},
		{"an empty document", ""},
		{"a comment-only document", "# nothing\n"},
		{"a document end", "a: 1\n...\n"},
		{"an empty document with its markers", "# c\n---\n...\n"},
		{"quoted keys", "'a b': 1\n\"c: d\": 2\n"},
		{"flow mapping with a null value", "a: {b, c: d}\n"},
		{"an indented top-level mapping", "  a: 1\n  b: [x]\n"},
		{"a flow mapping on the '---' line", "--- {a: 1, b: [x]} # c\n"},
		{"a plain value continued by a dash", "a: one\n  - two\nb: x\n"},
		{"a sequence item continued by a dash", "a:\n- one\n  - two\n"},
		{"a ':' starting a flow mapping's first key", "a: {:x}\nb: [c, :d]\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Parse([]byte(c.in)); err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if d := differ([]byte(c.in)); d != "" {
				t.Error(d)
			}
		})
	}
}

// Each refused construct is named with its line, never with the value
// around it.
func TestParse_refuses(t *testing.T) {
	const secret = "sentinel-value-3f"
	cases := []struct {
		name, in, want string
		line           int
	}{
		{"an anchor", "a: &x " + secret + "\n", "anchor", 1},
		{"an alias", "a: 1\nb: *x\n", "alias", 2},
		{"a tag", "a: !!str " + secret + "\n", "tag", 1},
		{"a tag in flow", "a: [!x " + secret + "]\n", "tag", 1},
		{"a merge key", "a: 1\n<<: {b: 2}\n", "merge key", 2},
		{"keep chomping", "a: |+\n  " + secret + "\n", "keep chomping", 1},
		{"a merge key in flow", "a: {<<: {b: 2}}\n", "merge key", 1},
		{"a complex key", "a:\n  ? b\n  : c\n", "complex key", 2},
		{"a sequence as the document", "- a\n", "must be a mapping", 1},
		{"a second document", "a: 1\n---\nb: 2\n", "more than one YAML document", 2},
		{"a second document after an end marker", "--- {a: 1}\n...\n--- {b: 2}\n", "more than one YAML document", 3},
		{"a second document after an empty one", "---\n...\n--- {b: " + secret + "}\n", "more than one YAML document", 3},
		{"a ':' key after a ','", "a: {b: 1, :" + secret + "}\n", "key cannot start", 1},
		{"a tab as indentation", "a:\n\tb: " + secret + "\n", "tab", 2},
		{"a duplicate key", "a: 1\nb: 2\na: " + secret + "\n", "given twice", 3},
		{"a duplicate key in flow", "a: {b: 1, b: 2}\n", "given twice", 1},
		{"a directive", "%YAML 1.2\n---\na: 1\n", "directive", 1},
		{"a quoted value over two lines", "a: '" + secret + "\n  more'\n", "end on its line", 1},
		{"a flow collection over two lines", "a: [1,\n  2]\n", "end on its line", 1},
		{"deep nesting", "a: " + strings.Repeat("[", 70) + strings.Repeat("]", 70) + "\n", "nesting", 1},
		{"a sequence on its key's line", "a: - x\n", "next line", 1},
		{"a key inside a value", "a: b: " + secret + "\n", "quote it", 1},
		{"a control character", "a: \x01" + secret + "\n", "control character", 1},
		{"text after a quoted value", "a: 'x' " + secret + "\n", "after a value", 1},
		{"bad indentation", "a:\n    b: 1\n  c: " + secret + "\n", "indentation", 3},
		{"a block mapping on the '---' line", "--- a: " + secret + "\n", "'---'", 1},
		{"a byte that is not UTF-8", "a: 1\nb: \xff" + secret + "\n", "not valid UTF-8", 2},
		{"a byte order mark past the start", "a: 1\nb: \ufeff" + secret + "\n", "control character", 2},
		{"a lone UTF-16 surrogate", string(utf16Text("a: 1\nb: "+secret, binary.LittleEndian)) + "\x00\xd8\n\x00", "not valid UTF-16", 2},
		{"a UTF-16 low surrogate first", string(utf16Text("a: 1\n\nb: ", binary.BigEndian)) + "\xdc\x00\x00x", "not valid UTF-16", 3},
		{"an odd UTF-16 byte count", string(utf16Text("a: 1\nb: "+secret, binary.LittleEndian)) + "x", "not valid UTF-16", 2},
		{"a UTF-16 byte order mark past the start", string(utf16Text("a: 1\nb: \ufeff"+secret, binary.BigEndian)), "control character", 2},
		{"UTF-16 with no byte order mark", string(utf16Text("a: "+secret, binary.LittleEndian)[2:]), "control character", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.in))
			if err == nil {
				t.Fatal("Parse succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), secret) {
				t.Errorf("err = %q, want %q and no value", err, c.want)
			}
			if e, ok := errors.AsType[*syntaxError](err); !ok || e.Line != c.line {
				t.Errorf("err = %#v, want line %d", err, c.line)
			}
		})
	}
}

// utf16Text is s in UTF-16 of byte order order, its byte order mark first.
func utf16Text(s string, order binary.AppendByteOrder) []byte {
	b := order.AppendUint16(nil, 0xfeff)
	for _, u := range utf16.Encode([]rune(s)) {
		b = order.AppendUint16(b, u)
	}
	return b
}

// A UTF-16 file with its byte order mark reads as its UTF-8 text, as
// go-yaml reads it: Windows PowerShell 5.1 writes UTF-16 by default.
func TestParse_readsUTF16(t *testing.T) {
	const text = "a: caf\u00e9\r\nb:\r\n  - '\U0001f600'\r\n"
	want, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	for name, order := range map[string]binary.AppendByteOrder{"little-endian": binary.LittleEndian, "big-endian": binary.BigEndian} {
		t.Run(name, func(t *testing.T) {
			data := utf16Text(text, order)
			got, err := Parse(data)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(liteShape(got), liteShape(want)) {
				t.Error("the tree differs from the UTF-8 text's")
			}
			if d := differ(data); d != "" {
				t.Error(d)
			}
		})
	}
}

// Whatever yamlite accepts, go-yaml v4 accepts and reads the same.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"a: 1\nb: [x, {y: z}]\n", "doors:\n  - name: n\n    notes: >-\n      a\n      b\n",
		"a: \"\\u00e9\\t\"\nb: 'it''s'\n", "a: |-\n  x\n\n", "a:\n- 1\n- 2\n", "a: one\n  two\n",
		"|\n 0", ":", "0\n:", "a: 0\n :", ",0:", "0: 0\n \":", "0: |-\n ", "---", "... :", "a: 1\n... x", "0: |\n\t", "0: |\n 0\n  ", "0: |-\n 0\n  ", "0: |\n 0\r", "0: 0 #\n 0", "0:\n-\t0:", "0: \uffff", "0: [-]", "0:\n- \t", "0:\n- \t-", "0: {0:{}}", "0:\n  |1\n  000", "0:\n  > \n #", "\u2029:", "0:\n- > \n #", "0: 0\n 0\u00a0",
		"--- {a: 1}", "a: x\n  - y", "\xff\xfea\x00:\x00 \x001\x00\n\x00", "\xfe\xff\x00a\x00:\x00 \x00[\x00]\x00\r\x00\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if d := differ(data); d != "" {
			t.Fatalf("%s for %q", d, data)
		}
	})
}
