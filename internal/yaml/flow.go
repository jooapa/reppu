package yaml

import "strings"

// flow reads a flow collection ({a: b}, [a, b]) that may span lines.
type flow struct {
	p         *parser
	line, col int // the next character
}

// peek returns the next character that is not white space or part of a
// comment, moving to later lines as needed (0 at the end of the input).
func (f *flow) peek() byte {
	for f.line < len(f.p.lines) {
		l := f.p.lines[f.line]
		for f.col < len(l) && (l[f.col] == ' ' || l[f.col] == '\t') {
			f.col++
		}
		if f.col < len(l) && l[f.col] == '#' && (f.col == 0 || l[f.col-1] == ' ' || l[f.col-1] == '\t') {
			f.col = len(l)
		}
		if f.col < len(l) {
			return l[f.col]
		}
		f.line++
		f.col = 0
	}
	return 0
}

func (f *flow) value() (*Node, error) {
	switch c := f.peek(); c {
	case '[':
		return f.seq()
	case '{':
		return f.mapping()
	case 0:
		return nil, errAt(len(f.p.lines), "a [ or { is not closed")
	case '"', '\'':
		return f.quoted()
	case '&', '*', '!':
		return nil, errAt(f.line+1, "anchors, aliases and tags (%c) are not supported; quote the text", c)
	}
	return f.plain(), nil
}

func (f *flow) seq() (*Node, error) {
	n := &Node{Kind: SequenceNode, Line: f.line + 1}
	f.col++ // [
	for {
		c := f.peek()
		if c == 0 {
			return nil, errAt(n.Line, "this [ is not closed")
		}
		if c == ']' {
			f.col++
			return n, nil
		}
		if c == ',' {
			return nil, errAt(f.line+1, "an empty entry in [ ]")
		}
		item, err := f.value()
		if err != nil {
			return nil, err
		}
		if f.peek() == ':' && item.Kind == ScalarNode {
			// [key: value] is a one-entry mapping.
			f.col++
			v, err := f.entryValue()
			if err != nil {
				return nil, err
			}
			item = &Node{Kind: MappingNode, Line: item.Line, Content: []*Node{item, v}}
		}
		n.Content = append(n.Content, item)
		switch f.peek() {
		case ',':
			f.col++
		case ']':
		case 0:
			return nil, errAt(n.Line, "this [ is not closed")
		default:
			return nil, errAt(f.line+1, "expected , or ] in a [ ] list")
		}
	}
}

func (f *flow) mapping() (*Node, error) {
	n := &Node{Kind: MappingNode, Line: f.line + 1}
	f.col++ // {
	seen := map[string]bool{}
	for {
		c := f.peek()
		if c == 0 {
			return nil, errAt(n.Line, "this { is not closed")
		}
		if c == '}' {
			f.col++
			return n, nil
		}
		if c == ',' {
			return nil, errAt(f.line+1, "an empty entry in { }")
		}
		k, err := f.value()
		if err != nil {
			return nil, err
		}
		if k.Kind != ScalarNode {
			return nil, errAt(k.Line, "a key must be text")
		}
		if seen[k.Value] {
			return nil, errAt(k.Line, "the key %q appears twice", k.Value)
		}
		seen[k.Value] = true
		var v *Node
		if f.peek() == ':' {
			f.col++
			if v, err = f.entryValue(); err != nil {
				return nil, err
			}
		} else {
			v = &Node{Kind: ScalarNode, Plain: true, Line: k.Line}
		}
		k.Plain = false // keys are always text
		n.Content = append(n.Content, k, v)
		switch f.peek() {
		case ',':
			f.col++
		case '}':
		case 0:
			return nil, errAt(n.Line, "this { is not closed")
		default:
			return nil, errAt(f.line+1, "expected , or } in a { } mapping")
		}
	}
}

// entryValue reads the value after "key:" (empty means null).
func (f *flow) entryValue() (*Node, error) {
	if c := f.peek(); c == ',' || c == '}' || c == ']' {
		return &Node{Kind: ScalarNode, Plain: true, Line: f.line + 1}, nil
	}
	return f.value()
}

func (f *flow) quoted() (*Node, error) {
	start := f.line
	text := f.p.lines[f.line][f.col:]
	line := f.line
	for {
		v, n, closed, err := scanQuoted(text)
		if err != nil {
			return nil, errAt(line+1, "%v", err)
		}
		if closed {
			f.line = line
			f.col = len(f.p.lines[line]) - (len(text) - n)
			return &Node{Kind: ScalarNode, Value: v, Line: start + 1}, nil
		}
		line++
		if line >= len(f.p.lines) {
			return nil, errAt(start+1, "the quoted text is not closed")
		}
		text += "\n" + f.p.lines[line]
	}
}

// plain reads a plain scalar inside a flow collection: it ends at , [ ] { }
// or at ": ", and does not span lines.
func (f *flow) plain() *Node {
	l := f.p.lines[f.line]
	start := f.col
	j := f.col
	for j < len(l) {
		c := l[j]
		if c == ',' || c == '[' || c == ']' || c == '{' || c == '}' {
			break
		}
		if c == ':' && (j+1 == len(l) || strings.IndexByte(" ,[]{}", l[j+1]) >= 0) {
			break
		}
		if c == '#' && j > start && (l[j-1] == ' ' || l[j-1] == '\t') {
			break
		}
		j++
	}
	f.col = j
	return &Node{Kind: ScalarNode, Value: strings.TrimSpace(l[start:j]), Plain: true, Line: f.line + 1}
}
