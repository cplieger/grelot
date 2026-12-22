// Package yamlite reads the strict YAML subset grelot's provider files and
// client config are written in, with the standard library only: one
// document of block and flow mappings and sequences, plain, quoted and
// block scalars, and comments. Anchors, aliases, tags, merge keys, complex
// keys, a second document, tabs as indentation and duplicate keys are
// refused, each naming the line and never a value. Decode fills a Go value
// from the tree the way go-yaml v4 does for the types grelot uses.
package yamlite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// kind is a node's kind.
type kind int

// The node kinds.
const (
	scalarNode kind = iota + 1
	mappingNode
	sequenceNode
)

// maxDepth bounds the nesting of mappings and sequences.
const maxDepth = 64

// Node is one value of the document. A mappingNode's Content holds its keys
// and values in turn, a sequenceNode's its items. A scalarNode's Value is its text;
// Plain tells a plain scalar, whose type its text resolves, from a quoted
// or block one, which is always a string.
type Node struct {
	Value   string
	Content []*Node
	kind    kind
	Line    int
	Plain   bool
}

// syntaxError is a refusal of the input: its line, 1-based, and the
// problem, which names a key or a construct and never a value.
type syntaxError struct {
	Problem string
	Line    int
}

func (e *syntaxError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, e.Problem)
	}
	return e.Problem
}

// Parse reads data as one YAML document, a mapping, and answers its root,
// nil for an empty document.
func Parse(data []byte) (*Node, error) {
	p, err := newParser(data)
	if err != nil {
		return nil, err
	}
	if startErr := p.documentStart(); startErr != nil {
		return nil, startErr
	}
	if p.atEnd() {
		return nil, nil
	}
	if marker(p.lines[p.pos], "...") {
		return nil, p.documentEnd()
	}
	first := p.lines[p.pos]
	var root *Node
	switch _, _, ok := splitKey(first.text); {
	case strings.HasPrefix(first.text, "{"):
		root, err = p.flowValue(0)
	case !ok || isSeqItem(first.text):
		return nil, &syntaxError{Line: first.num, Problem: "the file must be a mapping of keys to values"}
	default:
		root, err = p.block(0, -1, 0)
	}
	if err != nil {
		return nil, err
	}
	if endErr := p.documentEnd(); endErr != nil {
		return nil, endErr
	}
	return root, nil
}

// line is one input line: its indentation in spaces and its text past it.
type line struct {
	text   string
	num    int
	indent int
}

type parser struct {
	lines []line
	pos   int
	// open is set when the input's last line has no line break.
	open bool
}

func newParser(data []byte) (*parser, error) {
	s, err := text(data)
	if err != nil {
		return nil, err
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if i := strings.IndexByte(s, '\r'); i >= 0 {
		return nil, &syntaxError{Line: strings.Count(s[:i], "\n") + 1, Problem: "a carriage return is allowed only before a line feed"}
	}
	p := &parser{open: !strings.HasSuffix(s, "\n")}
	// A final line break ends the last line; it starts no empty one.
	for i, raw := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		num := i + 1
		if strings.ContainsFunc(raw, unprintable) {
			return nil, &syntaxError{Line: num, Problem: "a control character is not allowed"}
		}
		indent := len(raw) - len(strings.TrimLeft(raw, " "))
		p.lines = append(p.lines, line{text: raw[indent:], num: num, indent: indent})
	}
	return p, nil
}

// text answers data as UTF-8 with no byte order mark. UTF-16 with its
// mark is decoded (YAML 1.2, section 5.2); a mark anywhere else stays in
// the text, as a character the parser refuses.
func text(data []byte) (string, error) {
	switch {
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		return decodeUTF16(data[2:], binary.LittleEndian)
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		return decodeUTF16(data[2:], binary.BigEndian)
	}
	s := strings.TrimPrefix(string(data), "\ufeff")
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			return "", &syntaxError{Line: strings.Count(s[:i], "\n") + 1, Problem: "the file is not valid UTF-8"}
		}
		i += n
	}
	return s, nil
}

// decodeUTF16 answers data, UTF-16 of byte order order, as UTF-8. An odd
// byte, or a surrogate that is not half of a pair, is refused with its line.
func decodeUTF16(data []byte, order binary.ByteOrder) (string, error) {
	var b strings.Builder
	num := 1
	for len(data) >= 2 {
		r := rune(order.Uint16(data))
		data = data[2:]
		if utf16.IsSurrogate(r) {
			low := utf8.RuneError
			if len(data) >= 2 {
				low = rune(order.Uint16(data))
				data = data[2:]
			}
			// A pair decodes above U+FFFF, so U+FFFD here is a broken one.
			if r = utf16.DecodeRune(r, low); r == utf8.RuneError {
				return "", &syntaxError{Line: num, Problem: "the file is not valid UTF-16"}
			}
		}
		if r == '\n' {
			num++
		}
		b.WriteRune(r)
	}
	if len(data) > 0 {
		return "", &syntaxError{Line: num, Problem: "the file is not valid UTF-16"}
	}
	return b.String(), nil
}

// unprintable reports whether r is outside YAML's printable set or one of
// the line breaks YAML 1.1 reads, U+0085, U+2028 and U+2029.
func unprintable(r rune) bool {
	return (r < 0x20 && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\u2028' || r == '\u2029' ||
		r == '\ufeff' || r == 0xfffe || r == 0xffff
}

// nextLine answers the next line of structure, past blank and comment
// lines; more is false at the input's end or a document marker. A tab as
// its indentation is refused.
func (p *parser) nextLine() (l line, more bool, err error) {
	p.skipBlank()
	if p.pos >= len(p.lines) {
		return line{}, false, nil
	}
	l = p.lines[p.pos]
	if marker(l, "---") || marker(l, "...") {
		return l, false, nil
	}
	return l, true, tabIndent(l)
}

// tabIndent refuses a line of structure whose indentation holds a tab; a
// block scalar's own lines may start with one past their indentation.
func tabIndent(l line) error {
	if strings.HasPrefix(l.text, "\t") {
		return &syntaxError{Line: l.num, Problem: "a tab is not allowed as indentation"}
	}
	return nil
}

// blank reports whether l holds nothing but a comment or white space.
func (l line) blank() bool {
	t := strings.TrimLeft(l.text, " \t")
	return t == "" || t[0] == '#'
}

// skipBlank moves past blank and comment lines.
func (p *parser) skipBlank() {
	for p.pos < len(p.lines) && p.lines[p.pos].blank() {
		p.pos++
	}
}

func (p *parser) atEnd() bool {
	p.skipBlank()
	return p.pos >= len(p.lines)
}

// marker reports whether l is a document marker, "---" or "...", alone or
// before white space.
func marker(l line, m string) bool {
	return l.indent == 0 && (l.text == m || strings.HasPrefix(l.text, m+" ") || strings.HasPrefix(l.text, m+"\t"))
}

func (p *parser) documentStart() error {
	p.skipBlank()
	if p.pos >= len(p.lines) {
		return nil
	}
	l := p.lines[p.pos]
	if l.indent == 0 && strings.HasPrefix(l.text, "%") {
		return &syntaxError{Line: l.num, Problem: "a YAML directive is not allowed"}
	}
	if marker(l, "...") {
		return &syntaxError{Line: l.num, Problem: "a document end marker '...' before any value"}
	}
	if marker(l, "---") {
		rest := strings.TrimLeft(l.text[3:], " \t")
		switch {
		case rest == "" || rest[0] == '#':
			p.pos++
		case rest[0] == '{':
			p.lines[p.pos] = line{text: rest, num: l.num, indent: len(l.text) - len(rest)}
		default:
			// YAML starts no block mapping on this line, and the document
			// must be a mapping.
			return &syntaxError{Line: l.num, Problem: "only a flow mapping {...} may follow '---' on its line; start the value on the next line"}
		}
	}
	return nil
}

func (p *parser) documentEnd() error {
	p.skipBlank()
	if p.pos >= len(p.lines) {
		return nil
	}
	l := p.lines[p.pos]
	if marker(l, "...") {
		if rest := strings.Trim(l.text[3:], " \t"); rest != "" && rest[0] != '#' {
			return &syntaxError{Line: l.num, Problem: "unexpected text after the document end marker '...'"}
		}
		p.pos++
		p.skipBlank()
		if p.pos >= len(p.lines) {
			return nil
		}
	}
	if marker(p.lines[p.pos], "---") {
		return &syntaxError{Line: p.lines[p.pos].num, Problem: "more than one YAML document; remove the '---' separator"}
	}
	return &syntaxError{Line: p.lines[p.pos].num, Problem: "unexpected text after the document's value; check its indentation"}
}

// block reads the block node whose first line is the next non-blank line,
// indented at least min, under a key or dash indented parent.
func (p *parser) block(minIndent, parent, depth int) (*Node, error) {
	if depth > maxDepth {
		return nil, &syntaxError{Line: p.lines[p.pos].num, Problem: fmt.Sprintf("nesting deeper than %d levels", maxDepth)}
	}
	p.skipBlank()
	if p.pos >= len(p.lines) {
		return nil, &syntaxError{Line: p.lines[len(p.lines)-1].num, Problem: "a value is missing"}
	}
	l := p.lines[p.pos]
	if err := tabIndent(l); err != nil {
		return nil, err
	}
	if l.indent < minIndent {
		return nil, &syntaxError{Line: l.num, Problem: "a value is missing; check the indentation"}
	}
	if isSeqItem(l.text) {
		return p.sequence(l.indent, depth)
	}
	if _, _, ok := splitKey(l.text); ok {
		return p.mapping(l.indent, depth)
	}
	return p.inlineValue(parent, depth, true)
}

// isSeqItem reports whether text starts a block sequence item.
func isSeqItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ") || strings.HasPrefix(text, "-\t")
}

func (p *parser) sequence(indent, depth int) (*Node, error) {
	seq := &Node{kind: sequenceNode, Line: p.lines[p.pos].num}
	for {
		l, more, err := p.nextLine()
		if err != nil {
			return nil, err
		}
		if !more {
			return seq, nil
		}
		if l.indent != indent || !isSeqItem(l.text) {
			if l.indent > indent {
				return nil, &syntaxError{Line: l.num, Problem: "unexpected indentation in a sequence"}
			}
			return seq, nil
		}
		item, err := p.seqItem(indent, depth)
		if err != nil {
			return nil, err
		}
		seq.Content = append(seq.Content, item)
	}
}

// seqItem reads one "- " item: its value starts after the dash, on the
// dash's line as a node indented to that column, or on the lines below.
func (p *parser) seqItem(indent, depth int) (*Node, error) {
	l := p.lines[p.pos]
	rest := strings.TrimLeft(l.text[1:], " \t")
	if strings.Contains(l.text[1:len(l.text)-len(rest)], "\t") {
		return nil, &syntaxError{Line: l.num, Problem: "a tab after '-' is not allowed; use a space"}
	}
	if rest == "" || rest[0] == '#' {
		p.pos++
		return p.nested(indent, depth+1, l.num)
	}
	// The item's text becomes a line of its own at its column, so a
	// compact mapping's later keys line up with its first.
	col := indent + len(l.text) - len(rest)
	p.lines[p.pos] = line{text: rest, num: l.num, indent: col}
	return p.block(col, indent, depth+1)
}

// nested reads the value below a key or dash that ends its line: a block
// more indented than indent, or a sequence at indent itself under a key,
// or null when neither follows.
func (p *parser) nested(indent, depth, num int) (*Node, error) {
	p.skipBlank()
	if p.pos >= len(p.lines) {
		return &Node{kind: scalarNode, Line: num, Plain: true}, nil
	}
	l := p.lines[p.pos]
	if l.indent > indent {
		return p.block(indent+1, indent, depth)
	}
	return &Node{kind: scalarNode, Line: num, Plain: true}, nil
}

func (p *parser) mapping(indent, depth int) (*Node, error) {
	m := &Node{kind: mappingNode, Line: p.lines[p.pos].num}
	seen := map[string]bool{}
	for {
		l, more, err := p.nextLine()
		if err != nil {
			return nil, err
		}
		if !more || l.indent < indent {
			return m, nil
		}
		if l.indent > indent {
			return nil, &syntaxError{Line: l.num, Problem: "unexpected indentation in a mapping"}
		}
		if isSeqItem(l.text) {
			return m, nil
		}
		key, rest, err := entryKey(l, seen)
		if err != nil {
			return nil, err
		}
		value, err := p.mappingValue(l, rest, indent, depth)
		if err != nil {
			return nil, err
		}
		m.Content = append(m.Content, key, value)
	}
}

// entryKey reads the key of the mapping entry on line l, once per mapping,
// and answers the text after its ':'.
func entryKey(l line, seen map[string]bool) (*Node, string, error) {
	keyText, rest, ok := splitKey(l.text)
	if !ok {
		return nil, "", &syntaxError{Line: l.num, Problem: "a mapping entry needs a key and a ':'"}
	}
	key, err := scalarKey(keyText, l.num)
	if err != nil {
		return nil, "", err
	}
	if seen[key.Value] {
		return nil, "", &syntaxError{Line: l.num, Problem: "a key is given twice in one mapping"}
	}
	seen[key.Value] = true
	return key, rest, nil
}

// mappingValue reads the value after a key's ':' on line l: on the line
// itself, or below it, where a sequence may sit at the key's own indent.
func (p *parser) mappingValue(l line, rest string, indent, depth int) (*Node, error) {
	rest = strings.TrimLeft(rest, " \t")
	if rest == "" || rest[0] == '#' {
		p.pos++
		p.skipBlank()
		if p.pos < len(p.lines) {
			next := p.lines[p.pos]
			if next.indent == indent && isSeqItem(next.text) {
				return p.sequence(indent, depth+1)
			}
		}
		return p.nested(indent, depth+1, l.num)
	}
	col := indent + len(l.text) - len(rest)
	p.lines[p.pos] = line{text: rest, num: l.num, indent: col}
	return p.inlineValue(indent, depth+1, false)
}

// inlineValue reads the value that starts the current line's text: a
// flow collection, a quoted scalar, a block scalar, a plain scalar whose
// later lines are indented past parent, or, where collections is set (a
// sequence item's own line), a compact block mapping or sequence.
func (p *parser) inlineValue(parent, depth int, collections bool) (*Node, error) {
	l := p.lines[p.pos]
	text := l.text
	if err := refuseStart(text, l.num); err != nil {
		return nil, err
	}
	switch text[0] {
	case '|', '>':
		return p.blockScalar(parent)
	case '{', '[':
		return p.flowValue(depth)
	case '"', '\'':
		n, rest, err := quoted(text, l.num)
		if err == nil {
			err = endOfLine(rest, l.num)
		}
		if err != nil {
			return nil, err
		}
		p.pos++
		return n, nil
	}
	_, _, isKey := splitKey(text)
	switch {
	case isSeqItem(text) && collections:
		return p.sequence(l.indent, depth)
	case isKey && collections:
		return p.mapping(l.indent, depth)
	case isSeqItem(text):
		return nil, &syntaxError{Line: l.num, Problem: "a sequence cannot start on its key's line; start it on the next line"}
	case isKey:
		return nil, &syntaxError{Line: l.num, Problem: "a value holds ': '; quote it, or start a mapping on the next line"}
	}
	return p.plainScalar(parent)
}

// refuseStart refuses a block value whose first character is an anchor,
// an alias, a tag, a complex key or another indicator no plain value may
// start with.
func refuseStart(text string, num int) error {
	alone := len(text) == 1 || text[1] == ' ' || text[1] == '\t'
	switch c := text[0]; {
	case c == '&':
		return &syntaxError{Line: num, Problem: "an anchor (&) is not allowed"}
	case c == '*':
		return &syntaxError{Line: num, Problem: "an alias (*) is not allowed"}
	case c == '!':
		return &syntaxError{Line: num, Problem: "a tag (!) is not allowed"}
	case c == '?' && alone:
		return &syntaxError{Line: num, Problem: "a complex key (?) is not allowed"}
	case c == ':' && alone:
		return &syntaxError{Line: num, Problem: "a key is missing before ':'"}
	case strings.IndexByte("@`,]}%#", c) >= 0:
		return &syntaxError{Line: num, Problem: fmt.Sprintf("a plain value cannot start with %q; quote it", c)}
	}
	return nil
}

// endOfLine checks that only white space, or a comment after white space,
// follows a value.
func endOfLine(rest string, num int) error {
	t := strings.TrimLeft(rest, " \t")
	if t == "" || (t[0] == '#' && len(t) < len(rest)) {
		return nil
	}
	return &syntaxError{Line: num, Problem: "unexpected text after a value"}
}

// plainScalar reads a block-context plain scalar: the current line's text
// to a comment, folded with every later line indented past parent.
func (p *parser) plainScalar(parent int) (*Node, error) {
	l := p.lines[p.pos]
	n := &Node{kind: scalarNode, Line: l.num, Plain: true}
	parts := []string{stripComment(l.text)}
	// A comment ends the value: no later line continues it.
	commented := parts[0] != strings.TrimRight(l.text, " \t")
	p.pos++
	breaks := 0
	for p.pos < len(p.lines) {
		next := p.lines[p.pos]
		t := strings.Trim(next.text, " \t")
		if t == "" {
			breaks++
			p.pos++
			continue
		}
		if next.indent <= parent || t[0] == '#' || strings.HasPrefix(next.text, "#") {
			break
		}
		if err := continuation(next, t, commented); err != nil {
			return nil, err
		}
		if breaks == 0 {
			parts = append(parts, " ")
		} else {
			parts = append(parts, strings.Repeat("\n", breaks))
		}
		breaks = 0
		part := stripComment(t)
		commented = part != t
		parts = append(parts, part)
		p.pos++
	}
	// The blank lines that ended the scalar are no part of it.
	p.pos -= breaks
	n.Value = strings.Join(parts, "")
	if n.Value == "" {
		return nil, &syntaxError{Line: l.num, Problem: "a value is missing"}
	}
	return n, nil
}

// continuation refuses next, whose text is t, as a further line of a plain
// value: a tab as its indentation, a key or a document marker, or any line
// after one that ended in a comment. A line starting "- " continues the
// value, as YAML reads it.
func continuation(next line, t string, commented bool) error {
	if err := tabIndent(next); err != nil {
		return err
	}
	body := stripComment(t) + " "
	colon := strings.Contains(body, ": ") || strings.Contains(body, ":\t")
	if _, _, ok := splitKey(next.text); ok || colon || commented || marker(next, "---") || marker(next, "...") {
		return &syntaxError{Line: next.num, Problem: "unexpected indentation after a plain value"}
	}
	return nil
}

// stripComment cuts a " #" comment and the white space at the end.
func stripComment(s string) string {
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			s = s[:i]
			break
		}
	}
	return strings.TrimRight(s, " \t")
}

// splitKey splits a block mapping entry "key: value" or "key:" at its
// key's ':', which a space, a tab or the line's end follows; a quoted key
// is read whole first.
func splitKey(text string) (key, rest string, ok bool) {
	if text == "" || text[0] == '#' {
		return "", "", false
	}
	switch text[0] {
	case '"', '\'':
		return splitQuotedKey(text)
	case '{', '[', '|', '>':
		return "", "", false
	}
	i := keyColon(text)
	if i < 0 {
		return "", "", false
	}
	k := strings.TrimRight(text[:i], " \t")
	if k == "" {
		return "", "", false
	}
	return k, text[i+1:], true
}

// keyColon is the index of a plain key's ':', the first one a space, a tab
// or the line's end follows before any comment, or -1.
func keyColon(text string) int {
	for i := range len(text) {
		switch {
		case text[i] == '#' && i > 0 && (text[i-1] == ' ' || text[i-1] == '\t'):
			return -1
		case text[i] == ':' && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t'):
			return i
		}
	}
	return -1
}

// splitQuotedKey is splitKey for a quoted key, read whole first.
func splitQuotedKey(text string) (key, rest string, ok bool) {
	_, after, err := quoted(text, 0)
	if err != nil {
		return "", "", false
	}
	k := text[:len(text)-len(after)]
	after = strings.TrimLeft(after, " \t")
	if after == ":" || strings.HasPrefix(after, ": ") || strings.HasPrefix(after, ":\t") {
		return k, after[1:], true
	}
	return "", "", false
}

// scalarKey reads a mapping key: a quoted scalar, or a plain one that is
// no merge key, anchor, alias, tag or complex key.
func scalarKey(text string, num int) (*Node, error) {
	switch text[0] {
	case '"', '\'':
		n, rest, err := quoted(text, num)
		if err != nil {
			return nil, err
		}
		if strings.Trim(rest, " \t") != "" {
			return nil, &syntaxError{Line: num, Problem: "unexpected text after a quoted key"}
		}
		return n, nil
	case '&':
		return nil, &syntaxError{Line: num, Problem: "an anchor (&) is not allowed"}
	case '*':
		return nil, &syntaxError{Line: num, Problem: "an alias (*) is not allowed"}
	case '!':
		return nil, &syntaxError{Line: num, Problem: "a tag (!) is not allowed"}
	case '?':
		return nil, &syntaxError{Line: num, Problem: "a complex key (?) is not allowed"}
	}
	if text == "<<" {
		return nil, &syntaxError{Line: num, Problem: "a merge key (<<) is not allowed"}
	}
	if strings.IndexByte(",[]{}#|>%@`", text[0]) >= 0 || (strings.IndexByte("-:", text[0]) >= 0 && (len(text) == 1 || text[1] == ' ' || text[1] == '\t')) {
		return nil, &syntaxError{Line: num, Problem: fmt.Sprintf("a key cannot start with %q; quote it", text[0])}
	}
	return &Node{kind: scalarNode, Value: text, Line: num, Plain: true}, nil
}

// quoted reads the quoted scalar text starts with, on one line, and
// answers the text after its closing quote.
func quoted(text string, num int) (*Node, string, error) {
	q := text[0]
	var b strings.Builder
	for i := 1; i < len(text); i++ {
		c := text[i]
		switch {
		case q == '\'' && c == '\'':
			if i+1 < len(text) && text[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			return &Node{kind: scalarNode, Value: b.String(), Line: num}, text[i+1:], nil
		case q == '"' && c == '"':
			return &Node{kind: scalarNode, Value: b.String(), Line: num}, text[i+1:], nil
		case q == '"' && c == '\\':
			n, err := escape(text[i+1:], &b)
			if err != nil {
				return nil, "", &syntaxError{Line: num, Problem: err.Error()}
			}
			i += n
		default:
			b.WriteByte(c)
		}
	}
	return nil, "", &syntaxError{Line: num, Problem: "a quoted value must end on its line"}
}

// escape writes the double-quoted escape s starts with, past its
// backslash, and answers how many bytes it used.
func escape(s string, b *strings.Builder) (int, error) {
	if s == "" {
		return 0, errors.New("a quoted value must end on its line")
	}
	simple := map[byte]string{
		'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v", 'f': "\f", 'r': "\r",
		'e': "\x1b", ' ': " ", '"': "\"", '/': "/", '\\': "\\", 'N': "\u0085", '_': "\u00a0", 'L': "\u2028", 'P': "\u2029",
	}
	if v, ok := simple[s[0]]; ok {
		b.WriteString(v)
		return 1, nil
	}
	width := map[byte]int{'x': 2, 'u': 4, 'U': 8}[s[0]]
	if width == 0 || len(s) < 1+width {
		return 0, errors.New("an unknown escape in a double-quoted value")
	}
	var r rune
	for _, c := range s[1 : 1+width] {
		d, ok := hexDigit(c)
		if !ok {
			return 0, errors.New("an escape with a character that is not hexadecimal")
		}
		r = r<<4 | d
	}
	if !utf8.ValidRune(r) {
		return 0, errors.New("an escape that names no character")
	}
	b.WriteRune(r)
	return 1 + width, nil
}

// hexDigit is the value of one hexadecimal digit.
func hexDigit(c rune) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// blockScalar reads a literal (|) or folded (>) block scalar whose header
// is the current line's text, under a parent indented parent, with its
// chomping (- or +) and indentation (1 to 9) indicators.
func (p *parser) blockScalar(parent int) (*Node, error) {
	l := p.lines[p.pos]
	literal := l.text[0] == '|'
	chomp, err := blockHeader(l)
	if err != nil {
		return nil, err
	}
	p.pos++
	content, err := p.blockLines(p.detectIndent(parent))
	if err != nil {
		return nil, err
	}
	last := p.pos == len(p.lines) && len(content) > 0
	return &Node{kind: scalarNode, Value: fold(content, literal, chomp, last && p.open), Line: l.num}, nil
}

// blockHeader reads a block scalar header's chomping indicator: '-' to
// strip, or 0 to clip. Keep chomping and an indentation indicator are
// refused, as is text after the header.
func blockHeader(l line) (byte, error) {
	var chomp byte
	i := 1
	for ; i < len(l.text) && i < 3; i++ {
		switch c := l.text[i]; {
		case c == '+':
			return 0, &syntaxError{Line: l.num, Problem: "keep chomping (|+ or >+) is not allowed; use | or |-"}
		case c >= '1' && c <= '9':
			return 0, &syntaxError{Line: l.num, Problem: "an indentation indicator in a block scalar's header is not allowed; indent its lines instead"}
		case c == '-' && chomp == 0:
			chomp = c
			continue
		}
		break
	}
	if err := endOfLine(l.text[i:], l.num); err != nil {
		return 0, &syntaxError{Line: l.num, Problem: "unexpected text after a block scalar's header"}
	}
	return chomp, nil
}

// blockLines reads a block scalar's lines indented at least indent, with
// that indentation removed, "" for a line with no text past it.
func (p *parser) blockLines(indent int) ([]string, error) {
	var content []string
	for p.pos < len(p.lines) {
		next := p.lines[p.pos]
		if next.indent < indent && strings.HasPrefix(next.text, "\t") {
			return nil, &syntaxError{Line: next.num, Problem: "a tab is not allowed as indentation"}
		}
		empty := strings.TrimLeft(next.text, " ") == ""
		switch {
		case !empty && next.indent < indent:
			return content, nil
		case empty && next.indent+len(next.text) <= indent:
			content = append(content, "")
		default:
			content = append(content, strings.Repeat(" ", next.indent-indent)+next.text)
		}
		p.pos++
	}
	return content, nil
}

// detectIndent is a block scalar's content indentation with no indicator:
// that of its first line with text, or of a longer blank line before it,
// and at least parent+1.
func (p *parser) detectIndent(parent int) int {
	indent := 0
	for j := p.pos; j < len(p.lines); j++ {
		next := p.lines[j]
		if strings.TrimLeft(next.text, " ") == "" {
			indent = max(indent, next.indent+len(next.text))
			continue
		}
		indent = max(indent, next.indent)
		break
	}
	return max(indent, parent+1, 1)
}

// fold joins a block scalar's lines, its indentation removed (an empty
// string for a line with no text), as YAML does: a literal scalar keeps
// every line break; a folded one joins two adjacent lines of text with a
// space unless either is more indented. Chomping: strip drops the final
// line break, clip keeps one. open is set when the last line ends the
// input with no line break of its own. Blank lines are counted, so a long
// run of them costs one pass.
func fold(lines []string, literal bool, chomp byte, open bool) string { //nolint:gocognit // libyaml's block scalar folding, kept in its own shape so the two compare line by line
	var b strings.Builder
	leadingBreak, trailingBreaks := false, 0
	leadingBlank := false
	for i, text := range lines {
		final := open && i == len(lines)-1
		if text == "" {
			if !final {
				trailingBreaks++
			}
			continue
		}
		trailingBlank := text[0] == ' ' || text[0] == '\t'
		if !literal && leadingBreak && !leadingBlank && !trailingBlank {
			if trailingBreaks == 0 {
				b.WriteByte(' ')
			}
			leadingBreak = false
		}
		if leadingBreak {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat("\n", trailingBreaks))
		trailingBreaks = 0
		leadingBlank = trailingBlank
		b.WriteString(text)
		// go-yaml ends a last line of text with no break, but one of
		// spaces alone with one.
		leadingBreak = !final || strings.TrimLeft(text, " \t") == ""
	}
	if chomp != '-' && leadingBreak {
		b.WriteByte('\n')
	}
	return b.String()
}

// flowValue reads the flow collection that starts the current line's
// text, which must end on that line.
func (p *parser) flowValue(depth int) (*Node, error) {
	l := p.lines[p.pos]
	f := &flow{s: l.text, num: l.num}
	n, err := f.node(depth)
	if err != nil {
		return nil, err
	}
	if err := endOfLine(f.s[f.i:], l.num); err != nil {
		return nil, err
	}
	p.pos++
	return n, nil
}

// flow reads one line's flow collection.
type flow struct {
	s   string
	i   int
	num int
}

func (f *flow) fail(problem string) error { return &syntaxError{Line: f.num, Problem: problem} }

func (f *flow) space() {
	for f.i < len(f.s) && (f.s[f.i] == ' ' || f.s[f.i] == '\t') {
		f.i++
	}
}

func (f *flow) node(depth int) (*Node, error) {
	if depth > maxDepth {
		return nil, f.fail(fmt.Sprintf("nesting deeper than %d levels", maxDepth))
	}
	f.space()
	if f.i >= len(f.s) {
		return nil, f.fail("a flow collection must end on its line")
	}
	switch c := f.s[f.i]; c {
	case '{':
		return f.mapping(depth)
	case '[':
		return f.sequence(depth)
	case '"', '\'':
		n, rest, err := quoted(f.s[f.i:], f.num)
		if err != nil {
			return nil, err
		}
		f.i = len(f.s) - len(rest)
		return n, nil
	}
	if err := f.refuseStart(); err != nil {
		return nil, err
	}
	return f.plain()
}

// refuseStart refuses a flow value that starts with an anchor, an alias,
// a tag, a complex key, a comment or another indicator no plain value may
// start with.
func (f *flow) refuseStart() error {
	c := f.s[f.i]
	alone := f.i+1 == len(f.s) || strings.IndexByte(" \t,[]{}", f.s[f.i+1]) >= 0
	switch {
	case c == '&':
		return f.fail("an anchor (&) is not allowed")
	case c == '*':
		return f.fail("an alias (*) is not allowed")
	case c == '!':
		return f.fail("a tag (!) is not allowed")
	case c == '?':
		return f.fail("a complex key (?) is not allowed")
	case c == '#':
		return f.fail("a flow collection must end on its line")
	case strings.IndexByte(",]}|>@`%", c) >= 0, (c == '-' || c == ':') && alone:
		return f.fail(fmt.Sprintf("a plain value cannot start with %q; quote it", c))
	}
	return nil
}

// plain reads a flow plain scalar: up to a flow indicator, a ':' before a
// space or an indicator, or a comment.
func (f *flow) plain() (*Node, error) {
	start := f.i
	for ; f.i < len(f.s); f.i++ {
		end, err := f.plainEnd(start)
		if err != nil {
			return nil, err
		}
		if end {
			break
		}
	}
	v := strings.TrimRight(f.s[start:f.i], " \t")
	if v == "" {
		return nil, f.fail("a value is missing in a flow collection")
	}
	return &Node{kind: scalarNode, Value: v, Line: f.num, Plain: true}, nil
}

// plainEnd reports whether a flow plain scalar begun at start ends before
// the current character: a flow indicator, or a ':' before a space or an
// indicator. A comment, which would end the line inside the collection,
// and a ':' glued to a nested collection are refused.
func (f *flow) plainEnd(start int) (bool, error) {
	c := f.s[f.i]
	var after byte
	if f.i+1 < len(f.s) {
		after = f.s[f.i+1]
	}
	switch {
	case strings.IndexByte(",[]{}", c) >= 0:
		return true, nil
	case c == ':' && (after == '[' || after == '{'):
		return false, f.fail("a ':' before a flow collection needs a space after it")
	case c == ':' && (after == 0 || strings.IndexByte(" \t,]}", after) >= 0):
		return true, nil
	case c == '#' && f.i > start && (f.s[f.i-1] == ' ' || f.s[f.i-1] == '\t'):
		return false, f.fail("a flow collection must end on its line")
	}
	return false, nil
}

func (f *flow) mapping(depth int) (*Node, error) {
	m := &Node{kind: mappingNode, Line: f.num}
	seen := map[string]bool{}
	f.i++
	for {
		f.space()
		if f.i < len(f.s) && f.s[f.i] == '}' {
			f.i++
			return m, nil
		}
		if len(m.Content) > 0 && f.i < len(f.s) && f.s[f.i] == ':' {
			// After a ',', YAML reads the ':' as the value of an empty key.
			return nil, f.fail("a key cannot start with ':' after a ','; quote it")
		}
		key, err := f.key(depth, seen)
		if err != nil {
			return nil, err
		}
		value, err := f.value(depth)
		if err != nil {
			return nil, err
		}
		m.Content = append(m.Content, key, value)
		if err := f.next('}'); err != nil {
			return nil, err
		}
	}
}

// key reads a flow mapping's key: a scalar, no merge key, once per
// mapping.
func (f *flow) key(depth int, seen map[string]bool) (*Node, error) {
	key, err := f.node(depth + 1)
	switch {
	case err != nil:
		return nil, err
	case key.kind != scalarNode:
		return nil, f.fail("a mapping key must be a scalar")
	case key.Plain && key.Value == "<<":
		return nil, f.fail("a merge key (<<) is not allowed")
	case seen[key.Value]:
		return nil, f.fail("a key is given twice in one mapping")
	}
	seen[key.Value] = true
	return key, nil
}

// value reads the value after a flow mapping's key: after its ':', or a
// null when the entry has none.
func (f *flow) value(depth int) (*Node, error) {
	f.space()
	null := &Node{kind: scalarNode, Line: f.num, Plain: true}
	if f.i >= len(f.s) || f.s[f.i] != ':' {
		return null, nil
	}
	f.i++
	f.space()
	if f.i < len(f.s) && f.s[f.i] != ',' && f.s[f.i] != '}' {
		return f.node(depth + 1)
	}
	return null, nil
}

func (f *flow) sequence(depth int) (*Node, error) {
	seq := &Node{kind: sequenceNode, Line: f.num}
	f.i++
	for {
		f.space()
		if f.i < len(f.s) && f.s[f.i] == ']' {
			f.i++
			return seq, nil
		}
		item, err := f.node(depth + 1)
		if err != nil {
			return nil, err
		}
		f.space()
		if f.i < len(f.s) && f.s[f.i] == ':' {
			return nil, f.fail("a key in a flow sequence is not allowed; use a flow mapping")
		}
		seq.Content = append(seq.Content, item)
		if err := f.next(']'); err != nil {
			return nil, err
		}
	}
}

// next moves past the ',' after an entry, or stops before end.
func (f *flow) next(end byte) error {
	f.space()
	switch {
	case f.i >= len(f.s):
		return f.fail("a flow collection must end on its line")
	case f.s[f.i] == ',':
		f.i++
		return nil
	case f.s[f.i] == end:
		return nil
	}
	return f.fail(fmt.Sprintf("a flow collection needs ',' or %q between its entries", end))
}
