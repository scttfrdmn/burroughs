package text

import (
	"bytes"
	"fmt"
)

// sx is one node of component text read as an s-expression (ADR 0171): a list, an atom, or a
// string. The component reader works on this tree, not on the core lexer's token stream, because
// the core lexer is the reference's and refuses every keyword the core grammar lacks
// (`emitKeyword`'s `unknown operator`). Component keywords such as `waitable-set.new` or
// `string-encoding=utf8` hold `-` and `=`, which the reference's keyword rule
// (`matchKeyword`) does not admit, so they would lex as reserved tokens.
//
// A component keyword here is wast's: any run of idchars that starts with a lowercase letter.
// Strings are decoded by the core lexer, so a string escape has one reader.
type sx struct {
	list  []sx   // non-nil for a list
	atom  string // a keyword, a number or a `$id`, as written
	str   []byte // a string's decoded bytes
	isStr bool
	// start and end are the node's byte extent in the source, so a nested `(core module …)` can
	// be handed to the core encoder as the text it was written as.
	start, end int
}

func (n sx) isList() bool { return n.list != nil }

// head is a list's leading keyword, or "".
func (n sx) head() string {
	if len(n.list) > 0 && !n.list[0].isList() && !n.list[0].isStr {
		return n.list[0].atom
	}
	return ""
}

// isID reports whether n is a `$id`.
func (n sx) isID() bool { return !n.isList() && !n.isStr && len(n.atom) > 1 && n.atom[0] == '$' }

// isKeyword reports whether n is the keyword kw.
func (n sx) isKeyword(kw string) bool { return !n.isList() && !n.isStr && n.atom == kw }

// sxReader reads component text into nodes.
type sxReader struct {
	src []byte
	pos int
}

// readSX reads every top-level node of src.
func readSX(src []byte) ([]sx, error) {
	r := &sxReader{src: src}
	var out []sx
	for {
		if err := r.skip(); err != nil {
			return nil, err
		}
		if r.pos >= len(r.src) {
			return out, nil
		}
		n, err := r.node()
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
}

// line is the 1-based line of offset off, computed when an error needs it.
func (r *sxReader) line(off int) int {
	return 1 + bytes.Count(r.src[:min(off, len(r.src))], []byte{'\n'})
}

func (r *sxReader) errAt(off int, format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...), Offset: off, Line: r.line(off)}
}

// skip passes whitespace, line comments and block comments.
func (r *sxReader) skip() error {
	for r.pos < len(r.src) {
		c := r.src[r.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			r.pos++
		case c == ';' && r.pos+1 < len(r.src) && r.src[r.pos+1] == ';':
			for r.pos < len(r.src) && r.src[r.pos] != '\n' {
				r.pos++
			}
		case c == '(' && r.pos+1 < len(r.src) && r.src[r.pos+1] == ';':
			n, msg := scanBlockComment(r.src[r.pos:])
			if msg != "" {
				return r.errAt(r.pos, "%s", msg)
			}
			if n <= 0 {
				return r.errAt(r.pos, "unclosed comment")
			}
			r.pos += n
		default:
			return nil
		}
	}
	return nil
}

func (r *sxReader) node() (sx, error) {
	start := r.pos
	c := r.src[r.pos]
	switch {
	case c == '(':
		if r.pos+1 < len(r.src) && r.src[r.pos+1] == '@' {
			return sx{}, r.errAt(r.pos, "component text: an annotation is not read")
		}
		r.pos++
		list := []sx{}
		for {
			if err := r.skip(); err != nil {
				return sx{}, err
			}
			if r.pos >= len(r.src) {
				return sx{}, r.errAt(start, "unclosed parenthesis")
			}
			if r.src[r.pos] == ')' {
				r.pos++
				return sx{list: list, start: start, end: r.pos}, nil
			}
			n, err := r.node()
			if err != nil {
				return sx{}, err
			}
			list = append(list, n)
		}
	case c == ')':
		return sx{}, r.errAt(r.pos, "unexpected token )")
	case c == '"':
		v, end, err := r.str(r.pos)
		if err != nil {
			return sx{}, err
		}
		r.pos = end
		return sx{str: v, isStr: true, start: start, end: end}, nil
	case c == '$' && r.pos+1 < len(r.src) && r.src[r.pos+1] == '"':
		v, end, err := r.str(r.pos + 1)
		if err != nil {
			return sx{}, err
		}
		r.pos = end
		return sx{atom: "$" + string(v), start: start, end: end}, nil
	case isIDChar(c):
		for r.pos < len(r.src) && isIDChar(r.src[r.pos]) {
			r.pos++
		}
		if r.pos < len(r.src) && r.src[r.pos] == '"' {
			return sx{}, r.errAt(start, "unknown operator %s", r.src[start:r.pos+1])
		}
		return sx{atom: string(r.src[start:r.pos]), start: start, end: r.pos}, nil
	}
	return sx{}, r.errAt(r.pos, "unknown operator %q", c)
}

// str decodes the string literal at off through the core lexer, the one reader of string escapes.
func (r *sxReader) str(off int) (value []byte, end int, err error) {
	l := &Lexer{src: r.src, pos: off, line: r.line(off)}
	t, err := l.Next()
	if err != nil {
		return nil, 0, err
	}
	if t.Kind != StringTok {
		return nil, 0, r.errAt(off, "expected a string")
	}
	return t.Value, l.pos, nil
}
