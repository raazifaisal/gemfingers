package codemode

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tkind int

const (
	tkEOF tkind = iota
	tkNL
	tkIndent
	tkDedent
	tkIdent
	tkNum
	tkStr
	tkOp
)

type token struct {
	k    tkind
	lit  string
	line int
	f    []fpiece // the parts of an f-string, nil for a plain string
}

// fpiece is literal text or a field of an f-string. The expression is source
// text, which Validate and the parser read on their own.
type fpiece struct {
	lit  string
	expr string
	conv byte
	spec []fpiece
}

type lexer struct {
	src       string
	i         int
	line      int
	lineStart bool
	indents   []int
	queue     []token
	paren     int
	depth     int // f-strings around src[i]
	err       error
}

const (
	maxTokens   = 100_000
	maxFStrings = 8 // f-strings inside each other
)

var errFStringDepth = errors.New("f-string expression is too deeply nested")

// lexAll splits source text into tokens. line is the number of its first line.
func lexAll(src string, line int) ([]token, error) {
	l := &lexer{src: src, line: line, lineStart: true, indents: []int{0}}
	var out []token
	for {
		t := l.next()
		if l.err != nil {
			return nil, l.err
		}
		out = append(out, t)
		if t.k == tkEOF {
			return out, nil
		}
		if len(out) > maxTokens {
			return nil, fmt.Errorf("program is too large")
		}
	}
}

func (l *lexer) fail(format string, a ...any) token {
	if l.err == nil {
		l.err = fmt.Errorf("line %d: %s", l.line, fmt.Sprintf(format, a...))
	}
	return token{k: tkEOF, line: l.line}
}

func (l *lexer) next() token {
	for {
		if len(l.queue) > 0 {
			t := l.queue[0]
			l.queue = l.queue[1:]
			return t
		}
		if l.i >= len(l.src) {
			for len(l.indents) > 1 {
				l.indents = l.indents[:len(l.indents)-1]
				l.queue = append(l.queue, token{k: tkDedent, line: l.line})
			}
			l.queue = append(l.queue, token{k: tkEOF, line: l.line})
			continue
		}
		if l.lineStart && l.paren == 0 {
			col, blank := l.measureIndent()
			if blank {
				continue
			}
			l.lineStart = false
			if !l.queueIndent(col) {
				return l.fail("inconsistent indent")
			}
			continue
		}
		switch c := l.src[l.i]; c {
		case ' ', '\t', '\f', '\r':
			l.i++
		case '#':
			for l.i < len(l.src) && l.src[l.i] != '\n' {
				l.i++
			}
		case '\\':
			end := strings.TrimPrefix(l.src[l.i+1:], "\r")
			if !strings.HasPrefix(end, "\n") {
				return l.fail("unexpected character after line continuation character")
			}
			l.i = len(l.src) - len(end) + 1
			l.line++
		case '\n':
			l.i++
			l.line++
			if l.paren == 0 {
				l.lineStart = true
				return token{k: tkNL, line: l.line - 1}
			}
		default:
			return l.readToken()
		}
	}
}

func (l *lexer) measureIndent() (int, bool) {
	col := 0
	j := l.i
	for ; j < len(l.src) && (l.src[j] == ' ' || l.src[j] == '\t'); j++ {
		if l.src[j] == '\t' {
			col += 7 - col%8
		}
		col++
	}
	l.i = j
	if j < len(l.src) && l.src[j] != '\n' && l.src[j] != '\r' && l.src[j] != '#' {
		return col, false
	}
	for j < len(l.src) && l.src[j] != '\n' {
		j++
	}
	if j < len(l.src) {
		j++
		l.line++
	}
	l.i = j
	return 0, true
}

func (l *lexer) queueIndent(col int) bool {
	if col > l.indents[len(l.indents)-1] {
		l.indents = append(l.indents, col)
		l.queue = append(l.queue, token{k: tkIndent, line: l.line})
		return true
	}
	for col < l.indents[len(l.indents)-1] {
		l.indents = l.indents[:len(l.indents)-1]
		l.queue = append(l.queue, token{k: tkDedent, line: l.line})
	}
	return col == l.indents[len(l.indents)-1]
}

var longOps = []string{
	"**=", "//=", "<<=", ">>=", "**", "//", "<<", ">>", "==", "!=", "<=", ">=",
	"+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "->", ":=",
}

func (l *lexer) readToken() token {
	line := l.line
	r, size := utf8.DecodeRuneInString(l.src[l.i:])
	if isIdentRune(r) {
		start := l.i
		for l.i < len(l.src) {
			r, size = utf8.DecodeRuneInString(l.src[l.i:])
			if !isIdentRune(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) {
				break
			}
			l.i += size
		}
		word := l.src[start:l.i]
		if l.i < len(l.src) && (l.src[l.i] == '\'' || l.src[l.i] == '"') {
			switch prefix := strings.ToLower(word); prefix {
			case "r", "u", "f", "fr", "rf":
				return l.readString(strings.Contains(prefix, "r"), strings.Contains(prefix, "f"))
			case "b", "br", "rb":
				return l.fail("bytes are not supported in execute; use a str")
			}
		}
		return token{k: tkIdent, lit: word, line: line}
	}
	if r == '\'' || r == '"' {
		return l.readString(false, false)
	}
	if isDigit(l.src[l.i]) || (r == '.' && l.i+1 < len(l.src) && isDigit(l.src[l.i+1])) {
		return l.readNumber()
	}
	if r >= utf8.RuneSelf {
		return l.fail("invalid character '%c' (U+%04X); use the plain ASCII one", r, r)
	}
	for _, op := range longOps {
		if strings.HasPrefix(l.src[l.i:], op) {
			l.i += len(op)
			return token{k: tkOp, lit: op, line: line}
		}
	}
	l.i++
	switch r {
	case '(', '[', '{':
		l.paren++
	case ')', ']', '}':
		l.paren = max(l.paren-1, 0)
	}
	return token{k: tkOp, lit: string(r), line: line}
}

// readNumber takes everything that looks like a part of the number. The parser
// refuses what is not one, like 08 or 12abc.
func (l *lexer) readNumber() token {
	start := l.i
	hex := strings.EqualFold(l.src[l.i:min(l.i+2, len(l.src))], "0x")
	for l.i < len(l.src) {
		c := l.src[l.i]
		exponent := l.i > start && l.src[l.i-1]|0x20 == 'e' && !hex
		if c != '.' && c != '_' && !isDigit(c) && !isLetter(c) && (!exponent || (c != '+' && c != '-')) {
			break
		}
		l.i++
	}
	return token{k: tkNum, lit: l.src[start:l.i], line: l.line}
}

func (l *lexer) readString(raw, fstr bool) token {
	line := l.line
	quote := l.src[l.i : l.i+1]
	if strings.HasPrefix(l.src[l.i:], strings.Repeat(quote, 3)) {
		quote = l.src[l.i : l.i+3]
	}
	l.i += len(quote)
	pieces := l.readText(quote, raw, fstr, 0)
	l.i += len(quote)
	t := token{k: tkStr, line: line}
	if fstr {
		t.f = append(pieces, fpiece{}) // never nil
	} else if len(pieces) > 0 {
		t.lit = pieces[0].lit
	}
	return t
}

// readText reads up to the closing quote, or up to the } of a format spec when
// depth is not 0.
func (l *lexer) readText(quote string, raw, fstr bool, depth int) []fpiece {
	var pieces []fpiece
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			pieces = append(pieces, fpiece{lit: b.String()})
			b.Reset()
		}
	}
	for l.err == nil {
		if l.i >= len(l.src) || (len(quote) == 1 && l.src[l.i] == '\n') {
			l.fail("unterminated string; use triple quotes for text with line breaks")
			break
		}
		rest := l.src[l.i:]
		c := rest[0]
		switch {
		case strings.HasPrefix(rest, quote):
			if depth > 0 {
				l.fail("f-string: expecting '}'")
			}
			flush()
			return pieces
		case fstr && depth > 0 && c == '}':
			flush()
			return pieces
		case fstr && depth == 0 && (strings.HasPrefix(rest, "{{") || strings.HasPrefix(rest, "}}")):
			b.WriteByte(c)
			l.i += 2
		case fstr && c == '}':
			l.fail("f-string: single '}' is not allowed")
		case fstr && c == '{':
			flush()
			if depth > 1 {
				l.fail("f-string: expressions nested too deeply")
				break
			}
			pieces = append(pieces, l.readField(quote, raw, depth)...)
		case c == '\\' && raw:
			b.WriteByte(c)
			l.i++
			if l.i < len(l.src) { // a quote after a backslash does not end the string
				if l.src[l.i] == '\n' {
					l.line++
				}
				if !fstr || (l.src[l.i] != '{' && l.src[l.i] != '}') {
					b.WriteByte(l.src[l.i])
					l.i++
				}
			}
		case c == '\\':
			l.i++
			l.readEscape(&b)
		default:
			if c == '\n' {
				l.line++
			}
			b.WriteByte(c)
			l.i++
		}
	}
	return nil
}

// readField reads {expr=!r:spec} of an f-string. Conversion, spec, and } follow
// the expression without spaces, as in Python before 3.12.
func (l *lexer) readField(quote string, raw bool, depth int) []fpiece {
	l.i++
	start := l.i
	end := l.skipExpr(quote)
	if l.err != nil {
		return nil
	}
	source := l.src[start:end]
	field := fpiece{expr: strings.TrimSpace(source)}
	var out []fpiece
	debug := strings.HasSuffix(field.expr, "=")
	if debug {
		out = append(out, fpiece{lit: source})
		field.expr = strings.TrimSpace(strings.TrimSuffix(field.expr, "="))
	}
	if field.expr == "" {
		l.fail("f-string: empty expression")
		return nil
	}
	if strings.HasPrefix(l.src[l.i:], "!") {
		l.i++
		if l.i >= len(l.src) || !strings.ContainsRune("sra", rune(l.src[l.i])) {
			l.fail("f-string: invalid conversion character: expected 's', 'r', or 'a'")
			return nil
		}
		field.conv = l.src[l.i]
		l.i++
	}
	if strings.HasPrefix(l.src[l.i:], ":") {
		l.i++
		field.spec = l.readText(quote, raw, true, depth+1)
	} else if debug && field.conv == 0 {
		field.conv = 'r'
	}
	if l.err == nil && !strings.HasPrefix(l.src[l.i:], "}") {
		l.fail("f-string: expecting '}'")
	}
	l.i++
	return append(out, field)
}

// skipExpr moves to the !, :, or } that ends an expression and returns its end.
func (l *lexer) skipExpr(quote string) int {
	// The server reads code with this lexer too, so nesting must not use up the stack.
	if l.depth >= maxFStrings {
		l.err = errFStringDepth
		return 0
	}
	depth := 0
	for l.i < len(l.src) {
		switch c := l.src[l.i]; c {
		case '\'', '"':
			// A string inside the expression. It may use the outer quote, as in Python 3.12.
			inner := &lexer{src: l.src, i: l.i, line: l.line, depth: l.depth + 1}
			from := l.i
			for from > 0 && isLetter(l.src[from-1]) {
				from--
			}
			prefix := strings.ToLower(l.src[from:l.i])
			inner.readString(strings.Contains(prefix, "r"), strings.Contains(prefix, "f"))
			if inner.err != nil {
				l.err = inner.err
				return 0
			}
			l.i, l.line = inner.i, inner.line
			continue
		case '(', '[', '{':
			depth++
		case ')', ']':
			depth--
		case '}':
			if depth == 0 {
				return l.i
			}
			depth--
		case '#', '\\':
			l.fail("f-string expression part cannot include '%c'", c)
			return 0
		case '\n':
			if len(quote) == 1 {
				l.fail("f-string: expecting '}'")
				return 0
			}
			l.line++
		case '!', ':':
			if depth == 0 && !strings.HasPrefix(l.src[l.i:], "!=") {
				return l.i
			}
			if c == '!' {
				l.i++
			}
		}
		l.i++
	}
	l.fail("f-string: expecting '}'")
	return 0
}

func (l *lexer) readEscape(b *strings.Builder) {
	if l.i >= len(l.src) {
		l.fail("unterminated string")
		return
	}
	c := l.src[l.i]
	l.i++
	if at := strings.IndexByte(`abfnrtv\'"`, c); at >= 0 {
		b.WriteByte("\a\b\f\n\r\t\v\\'\""[at])
		return
	}
	switch c {
	case '\n':
		l.line++
	case '\r':
		if strings.HasPrefix(l.src[l.i:], "\n") {
			l.i++
		}
		l.line++
	case 'x', 'u', 'U':
		size := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
		if l.i+size <= len(l.src) {
			n, err := strconv.ParseUint(l.src[l.i:l.i+size], 16, 32)
			if err == nil && n >= 0xd800 && n < 0xe000 {
				l.fail(`\%c%s is half of a surrogate pair, which execute cannot store; write \U and 8 digits`, c, l.src[l.i:l.i+size])
				return
			}
			if err == nil && n <= unicode.MaxRune {
				b.WriteRune(rune(n))
				l.i += size
				return
			}
		}
		l.fail(`\%c needs %d hexadecimal digits`, c, size)
	case 'N':
		l.fail(`\N{...} is not supported in execute; use \u and 4 digits`)
	case '0', '1', '2', '3', '4', '5', '6', '7':
		n := rune(c - '0')
		for i := 0; i < 2 && l.i < len(l.src) && l.src[l.i] >= '0' && l.src[l.i] <= '7'; i++ {
			n = n*8 + rune(l.src[l.i]-'0')
			l.i++
		}
		b.WriteRune(n)
	default: // Python keeps an unknown escape as it is
		b.WriteByte('\\')
		l.i--
		if c != '{' && c != '}' { // a field may start here
			b.WriteByte(c)
			l.i++
		}
	}
}

func isIdentRune(r rune) bool {
	return r == '_' || (r != utf8.RuneError && (unicode.IsLetter(r) || unicode.Is(unicode.Nl, r)))
}
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
