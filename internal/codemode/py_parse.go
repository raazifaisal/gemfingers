package codemode

import (
	"fmt"
	"slices"
	"strings"
)

type parser struct {
	toks  []token
	i     int
	err   error
	depth int // nested expressions and blocks
	loops int // loops around the current statement, in this function
	scope *scope
	outer []*scope // of the functions around this one
}

const maxNesting = 200

// parse returns the program and the names it assigns.
func parse(src string) ([]stmt, *scope, error) {
	toks, err := lexAll(src, 1)
	if err != nil {
		return nil, nil, err
	}
	p := &parser{toks: toks, scope: newScope()}
	var body []stmt
	for p.skipNL(); !p.peek(tkEOF) && p.err == nil; p.skipNL() {
		body = append(body, p.stmts()...)
	}
	return body, p.scope, p.err
}

func newScope() *scope { return &scope{locals: map[string]bool{}, outer: map[string]string{}} }

// nest counts nested syntax. Without a limit a long row of brackets would use
// up the stack.
func (p *parser) nest() func() {
	if p.depth++; p.depth > maxNesting {
		p.fail("too many nested brackets or blocks")
	}
	return func() { p.depth-- }
}

// stmts parses one compound statement, or one line of simple statements.
func (p *parser) stmts() []stmt {
	line := p.cur().line
	if node := p.compound(); node != nil {
		return []stmt{{line, node}}
	}
	var out []stmt
	for p.err == nil {
		out = append(out, stmt{p.cur().line, p.simple()})
		if !p.acceptOp(";") || p.peek(tkNL) || p.peek(tkEOF) {
			break
		}
	}
	if !p.accept(tkNL) && !p.peek(tkEOF) && !p.peek(tkDedent) {
		p.unexpected()
	}
	return out
}

func (p *parser) compound() stmtNode {
	switch {
	case p.acceptKw("if"):
		return p.ifRest()
	case p.acceptKw("while"):
		return p.whileRest()
	case p.acceptKw("for"):
		return p.forRest()
	case p.acceptKw("try"):
		return p.tryRest()
	case p.acceptKw("def"):
		return p.funcRest(false)
	case p.acceptKw("async"):
		if !p.acceptKw("def") {
			p.fail("async for and async with are not supported in execute")
		}
		return p.funcRest(true)
	case p.kw("class") || p.kw("with"):
		p.fail(p.cur().lit + " is not supported in execute")
	case p.peekOp("@"):
		p.fail("decorators are not supported in execute")
	case p.kw("match") && p.i+1 < len(p.toks):
		// match is an ordinary name unless a value follows it.
		if next := p.toks[p.i+1]; next.k == tkNum || next.k == tkStr || (next.k == tkIdent && !slices.Contains(keywords, next.lit)) {
			p.fail("match is not supported in execute; use if and elif")
		}
	}
	return nil
}

func (p *parser) simple() stmtNode {
	switch {
	case p.acceptKw("return"):
		if p.atEnd() {
			return &returnStmt{}
		}
		return &returnStmt{p.exprList()}
	case p.acceptKw("raise"):
		if p.atEnd() {
			return &raiseStmt{}
		}
		s := &raiseStmt{p.expr()}
		if p.acceptKw("from") {
			p.expr() // the cause is not shown anywhere
		}
		return s
	case p.acceptKw("assert"):
		s := &assertStmt{test: p.expr()}
		if p.acceptOp(",") {
			s.msg = p.expr()
		}
		return s
	case p.acceptKw("pass"):
		return &passStmt{}
	case p.kw("break") || p.kw("continue"):
		if p.loops == 0 {
			p.fail("'" + p.cur().lit + "' outside loop")
		}
		if p.advance().lit == "break" {
			return &breakStmt{}
		}
		return &contStmt{}
	case p.kw("global") || p.kw("nonlocal"):
		return p.declare(p.advance().lit)
	case p.kw("import") || p.kw("from"):
		p.fail("imports are not allowed in execute; use tools.*, json, or re instead")
		return &passStmt{}
	}
	return p.assignment()
}

func (p *parser) declare(kind string) stmtNode {
	for {
		name := p.expectIdent()
		if p.scope.locals[name] {
			p.fail("name '" + name + "' is used before its " + kind + " declaration")
		}
		if len(p.outer) == 0 {
			p.fail(kind + " is only allowed inside a function")
		} else if kind == "nonlocal" && !slices.ContainsFunc(p.outer, func(s *scope) bool { return s.locals[name] }) {
			p.fail("no binding for nonlocal '" + name + "' found")
		}
		p.scope.outer[name] = kind
		if !p.acceptOp(",") {
			return &passStmt{}
		}
	}
}

func (p *parser) assignment() stmtNode {
	e := p.exprList()
	switch {
	case p.peekOp("="):
		var targets []expr
		for p.acceptOp("=") {
			p.bind(e)
			targets = append(targets, e)
			e = p.exprList()
		}
		return &assignStmt{targets, e}
	case p.isAug():
		switch e.(type) {
		case *tupleExpr, *listExpr:
			p.fail("illegal target for " + p.cur().lit)
		}
		p.bind(e)
		op := strings.TrimSuffix(p.advance().lit, "=")
		return &augStmt{e, op, p.exprList()}
	case p.acceptOp(":"): // x: int = 1
		p.expr()
		p.bind(e)
		if p.acceptOp("=") {
			return &assignStmt{[]expr{e}, p.exprList()}
		}
		return &passStmt{}
	}
	return &exprStmt{e}
}

// bind checks an assignment target and notes the names in it as local.
func (p *parser) bind(target expr) {
	switch t := target.(type) {
	case *nameExpr:
		if p.scope.outer[t.id] == "" {
			p.scope.locals[t.id] = true
		}
	case *tupleExpr:
		for _, e := range t.elts {
			p.bind(e)
		}
	case *listExpr:
		for _, e := range t.elts {
			p.bind(e)
		}
	case *indexExpr:
	case *attrExpr:
		p.fail("assigning to an attribute is not supported in execute; use a dict")
	default:
		p.fail("cannot assign to this expression")
	}
}

func (p *parser) ifRest() stmtNode {
	st := &ifStmt{}
	for {
		test := p.expr()
		st.clauses = append(st.clauses, ifClause{test, p.suite()})
		if !p.acceptKw("elif") {
			break
		}
	}
	st.orelse = p.elseSuite()
	return st
}

func (p *parser) elseSuite() []stmt {
	if p.acceptKw("else") {
		return p.suite()
	}
	return nil
}

func (p *parser) loopSuite() []stmt {
	p.loops++
	defer func() { p.loops-- }()
	return p.suite()
}

func (p *parser) whileRest() stmtNode {
	test := p.expr()
	body := p.loopSuite()
	return &whileStmt{test, body, p.elseSuite()}
}

func (p *parser) forRest() stmtNode {
	target := p.targetList()
	p.expectKw("in")
	iter := p.exprList()
	body := p.loopSuite()
	return &forStmt{target, iter, body, p.elseSuite()}
}

func (p *parser) tryRest() stmtNode {
	st := &tryStmt{body: p.suite()}
	for p.acceptKw("except") {
		h := handler{}
		if !p.peekOp(":") {
			h.typ = p.expr()
			if p.acceptKw("as") {
				h.name = p.expectIdent()
				p.bind(&nameExpr{h.name})
			}
		}
		h.body = p.suite()
		st.handlers = append(st.handlers, h)
	}
	if len(st.handlers) > 0 {
		st.orelse = p.elseSuite()
	}
	if p.acceptKw("finally") {
		st.final = p.suite()
	}
	if len(st.handlers) == 0 && len(st.final) == 0 {
		p.fail("expected except or finally")
	}
	return st
}

func (p *parser) funcRest(async bool) stmtNode {
	st := &funcStmt{name: p.expectIdent(), async: async}
	p.bind(&nameExpr{st.name})
	p.expectOp("(")
	st.params = p.params(")")
	p.expectOp(")")
	if p.acceptOp("->") {
		p.expr()
	}
	loops := p.loops
	p.loops = 0
	p.function(&st.funcDef, func() { st.body = p.suite() })
	p.loops = loops
	return st
}

// function parses a body in a new scope that knows the parameters.
func (p *parser) function(f *funcDef, body func()) {
	names := make([]string, len(f.params))
	f.scope = newScope()
	for i, param := range f.params {
		if f.scope.locals[param.name] {
			p.fail("duplicate argument '" + param.name + "' in function definition")
		}
		f.scope.locals[param.name] = true
		names[i] = param.name
		if param.def != nil {
			names[i] += "="
		} else if i > 0 && f.params[i-1].def != nil {
			p.fail("non-default argument follows default argument")
		}
	}
	f.sig = parseSignature(strings.Join(names, ", "))
	p.outer = append(p.outer, p.scope)
	p.scope = f.scope
	body()
	p.scope = p.outer[len(p.outer)-1]
	p.outer = p.outer[:len(p.outer)-1]
}

// suite is the colon and the body after it.
func (p *parser) suite() []stmt {
	defer p.nest()()
	p.expectOp(":")
	if !p.accept(tkNL) {
		if line := p.cur(); line.k == tkIdent && slices.Contains([]string{"if", "for", "while", "try", "def", "async"}, line.lit) {
			p.fail("'" + line.lit + "' has to start on its own line")
		}
		return p.stmts()
	}
	if !p.accept(tkIndent) {
		p.fail("expected an indented block")
	}
	var body []stmt
	for !p.accept(tkDedent) && !p.peek(tkEOF) && p.err == nil {
		body = append(body, p.stmts()...)
	}
	return body
}

func (p *parser) exprList() expr {
	e := p.expr()
	if !p.peekOp(",") {
		return e
	}
	elts := []expr{e}
	for p.acceptOp(",") {
		if p.peekOp("=") || p.atEnd() || p.peekOp(":") {
			break
		}
		elts = append(elts, p.expr())
	}
	return &tupleExpr{elts}
}

// targetList is what stands between for and in.
func (p *parser) targetList() expr {
	e := p.primary()
	defer func() { p.bind(e) }()
	if !p.peekOp(",") {
		return e
	}
	elts := []expr{e}
	for p.acceptOp(",") {
		if p.kw("in") || p.atEnd() || p.peekOp(":") {
			break
		}
		elts = append(elts, p.primary())
	}
	e = &tupleExpr{elts}
	return e
}

func (p *parser) expr() expr {
	defer p.nest()()
	if p.acceptKw("lambda") {
		return p.lambdaRest()
	}
	e := p.ifExp()
	if p.peekOp(":=") {
		p.fail("the walrus operator := is not supported in execute; assign on a line of its own")
	}
	return e
}

func (p *parser) lambdaRest() expr {
	l := &lambdaExpr{}
	l.params = p.params(":")
	p.expectOp(":")
	p.function(&l.funcDef, func() { l.body = p.expr() })
	return l
}

func (p *parser) ifExp() expr {
	e := p.orExpr()
	if !p.kw("if") {
		return e
	}
	p.advance()
	test := p.orExpr()
	p.expectKw("else")
	return &ifExpr{e, test, p.expr()}
}

func (p *parser) orExpr() expr {
	e := p.andExpr()
	for p.acceptKw("or") {
		e = &boolExpr{"or", e, p.andExpr()}
	}
	return e
}

func (p *parser) andExpr() expr {
	e := p.notExpr()
	for p.acceptKw("and") {
		e = &boolExpr{"and", e, p.notExpr()}
	}
	return e
}

func (p *parser) notExpr() expr {
	if p.acceptKw("not") {
		defer p.nest()()
		return &unaryExpr{"not", p.notExpr()}
	}
	return p.comparison()
}

func (p *parser) comparison() expr {
	left := p.bor()
	var ops []string
	var rest []expr
	for {
		op := ""
		switch {
		case p.acceptKw("not"):
			if !p.acceptKw("in") {
				p.fail("expected in")
				return left
			}
			op = "not in"
		case p.acceptKw("in"):
			op = "in"
		case p.acceptKw("is"):
			if p.acceptKw("not") {
				op = "is not"
			} else {
				op = "is"
			}
		case p.acceptOp("<"):
			op = "<"
		case p.acceptOp(">"):
			op = ">"
		case p.acceptOp("<="):
			op = "<="
		case p.acceptOp(">="):
			op = ">="
		case p.acceptOp("=="):
			op = "=="
		case p.acceptOp("!="):
			op = "!="
		default:
			if len(ops) == 0 {
				return left
			}
			return &cmpExpr{left, ops, rest}
		}
		ops = append(ops, op)
		rest = append(rest, p.bor())
	}
}

func (p *parser) bor() expr   { return p.binRight(p.bxor, "|") }
func (p *parser) bxor() expr  { return p.binRight(p.band, "^") }
func (p *parser) band() expr  { return p.binRight(p.shift, "&") }
func (p *parser) shift() expr { return p.binRight(p.arith, "<<", ">>") }
func (p *parser) arith() expr { return p.binRight(p.term, "+", "-") }
func (p *parser) term() expr  { return p.binRight(p.factor, "*", "/", "//", "%") }

func (p *parser) binRight(next func() expr, ops ...string) expr {
	e := next()
	for {
		matched := ""
		for _, op := range ops {
			if p.acceptOp(op) {
				matched = op
				break
			}
		}
		if matched == "" {
			return e
		}
		e = &binExpr{matched, e, next()}
	}
}

func (p *parser) factor() expr {
	for _, op := range []string{"+", "-", "~"} {
		if p.acceptOp(op) {
			defer p.nest()()
			return &unaryExpr{op, p.factor()}
		}
	}
	return p.power()
}

func (p *parser) power() expr {
	left := p.awaitExpr()
	if p.acceptOp("**") {
		return &binExpr{"**", left, p.factor()}
	}
	return left
}

func (p *parser) awaitExpr() expr {
	if p.acceptKw("await") {
		return &awaitExpr{p.primary()}
	}
	return p.primary()
}

func (p *parser) primary() expr {
	left := p.atom()
	for p.err == nil {
		switch {
		case p.acceptOp("("):
			args, kwargs := p.argList()
			p.expectOp(")")
			left = &callExpr{left, args, kwargs}
		case p.acceptOp("["):
			idx := p.subscript()
			p.expectOp("]")
			left = &indexExpr{left, idx}
		case p.acceptOp("."):
			left = &attrExpr{left, p.expectIdent()}
		default:
			return left
		}
	}
	return left
}

func (p *parser) atom() expr {
	switch {
	case p.acceptKw("True"):
		return &litExpr{boolVal(true)}
	case p.acceptKw("False"):
		return &litExpr{boolVal(false)}
	case p.acceptKw("None"):
		return &litExpr{none}
	case p.acceptKw("lambda"):
		return p.lambdaRest()
	case p.peek(tkNum):
		v, err := parseNumber(p.cur().lit)
		if err != nil {
			p.fail("invalid number " + p.cur().lit)
		}
		p.advance()
		return &litExpr{v}
	case p.peek(tkStr):
		return p.strings()
	case p.acceptOp("("):
		return p.parens()
	case p.acceptOp("["):
		return p.brackets()
	case p.acceptOp("{"):
		return p.braces()
	case p.peek(tkIdent) && !slices.Contains(keywords, p.cur().lit):
		return &nameExpr{p.advance().lit}
	}
	p.unexpected()
	return &litExpr{none}
}

// strings joins the literals that stand next to each other.
func (p *parser) strings() expr {
	var parts []fpart
	plain := true
	for p.peek(tkStr) && p.err == nil {
		t := p.advance()
		if t.f == nil {
			parts = append(parts, fpart{lit: t.lit})
			continue
		}
		plain = false
		parts = append(parts, p.fields(t.f, t.line)...)
	}
	if plain {
		var b strings.Builder
		for _, part := range parts {
			b.WriteString(part.lit)
		}
		return &litExpr{strVal(b.String())}
	}
	return &fstringExpr{parts}
}

func (p *parser) fields(pieces []fpiece, line int) []fpart {
	parts := make([]fpart, len(pieces))
	for i, piece := range pieces {
		parts[i] = fpart{lit: piece.lit, conv: piece.conv, spec: p.fields(piece.spec, line)}
		if piece.expr == "" {
			continue
		}
		toks, err := lexAll("("+piece.expr+")", line)
		if err != nil {
			p.err = err
			return nil
		}
		// The expression sees the names of this function, so parse it here.
		sub := &parser{toks: toks, depth: p.depth + 1, scope: p.scope, outer: p.outer}
		parts[i].expr = sub.expr()
		if !sub.peek(tkNL) && !sub.peek(tkEOF) {
			sub.unexpected()
		}
		if sub.err != nil && p.err == nil {
			p.err = sub.err
		}
	}
	return parts
}

func (p *parser) parens() expr {
	if p.acceptOp(")") {
		return &tupleExpr{}
	}
	if e := p.comprehension("gen", ")"); e != nil {
		return e
	}
	e := p.expr()
	if p.acceptOp(",") {
		elts := []expr{e}
		for !p.peekOp(")") && p.err == nil {
			elts = append(elts, p.expr())
			if !p.acceptOp(",") {
				break
			}
		}
		p.expectOp(")")
		return &tupleExpr{elts}
	}
	p.expectOp(")")
	return e
}

func (p *parser) brackets() expr {
	if p.acceptOp("]") {
		return &listExpr{}
	}
	if e := p.comprehension("list", "]"); e != nil {
		return e
	}
	e := p.expr()
	elts := []expr{e}
	if p.acceptOp(",") {
		for !p.peekOp("]") && p.err == nil {
			elts = append(elts, p.expr())
			if !p.acceptOp(",") {
				break
			}
		}
	}
	p.expectOp("]")
	return &listExpr{elts}
}

func (p *parser) braces() expr {
	if p.acceptOp("}") {
		return &dictExpr{}
	}
	if p.peekOp("**") {
		p.fail("** in a dict is not supported in execute; use d1 | d2")
	}
	if e := p.comprehension("set", "}"); e != nil {
		return e
	}
	first := p.expr()
	if p.acceptOp(":") {
		d := &dictExpr{[]expr{first}, []expr{p.expr()}}
		for p.acceptOp(",") && !p.peekOp("}") && p.err == nil {
			d.keys = append(d.keys, p.expr())
			p.expectOp(":")
			d.vals = append(d.vals, p.expr())
		}
		p.expectOp("}")
		return d
	}
	elts := []expr{first}
	for p.acceptOp(",") && !p.peekOp("}") && p.err == nil {
		elts = append(elts, p.expr())
	}
	p.expectOp("}")
	return &setExpr{elts}
}

// comprehension parses up to end when there is a "for" at this level. The names
// after "for" are known before the expression in front of it is parsed.
func (p *parser) comprehension(kind, end string) expr {
	at, depth := p.i, 0
	for ; at < len(p.toks); at++ {
		t := p.toks[at]
		if t.k == tkOp && strings.Contains("([{", t.lit) {
			depth++
		} else if t.k == tkOp && strings.Contains(")]}", t.lit) {
			depth--
		}
		if depth < 0 || (depth == 0 && t.k == tkOp && t.lit == ",") {
			return nil
		}
		if depth == 0 && t.k == tkIdent && (t.lit == "for" || t.lit == "async") {
			break
		}
	}
	if at >= len(p.toks) {
		return nil
	}
	c := &compExpr{kind: kind, scope: newScope()}
	// The first iterable belongs to the scope outside.
	outside := p.scope
	start := p.i
	p.i = at
	p.outer = append(p.outer, outside)
	for p.acceptKw("for") {
		p.scope = c.scope
		g := compGen{target: p.targetList()}
		p.expectKw("in")
		if len(c.gens) == 0 {
			p.scope = outside
		}
		g.iter = p.orExpr()
		p.scope = c.scope
		for p.acceptKw("if") {
			g.ifs = append(g.ifs, p.orExpr())
		}
		c.gens = append(c.gens, g)
	}
	if p.kw("async") {
		p.fail("async for is not supported in execute")
	}
	after := p.i
	p.i = start
	p.scope = c.scope
	c.elt = p.expr()
	if kind == "set" && p.acceptOp(":") {
		c.kind, c.key, c.elt = "dict", c.elt, p.expr()
	}
	if p.i != at {
		p.unexpected()
	}
	p.scope = outside
	p.outer = p.outer[:len(p.outer)-1]
	p.i = after
	p.expectOp(end)
	return c
}

func (p *parser) subscript() expr {
	part := func() expr {
		if p.peekOp(":") || p.peekOp("]") || p.peekOp(",") {
			return nil
		}
		return p.expr()
	}
	first := part()
	if p.acceptOp(":") {
		s := &sliceExpr{start: first, stop: part()}
		if p.acceptOp(":") {
			s.step = part()
		}
		return s
	}
	if first == nil {
		p.unexpected()
	}
	if !p.peekOp(",") { // d[1, 2] has a tuple as key
		return first
	}
	elts := []expr{first}
	for p.acceptOp(",") && !p.peekOp("]") {
		elts = append(elts, p.expr())
	}
	return &tupleExpr{elts}
}

func (p *parser) argList() ([]expr, []kwarg) {
	var args []expr
	var kwargs []kwarg
	for !p.peekOp(")") && p.err == nil {
		switch next := p.toks[min(p.i+1, len(p.toks)-1)]; {
		case p.peekOp("*") || p.peekOp("**"):
			p.fail("starred arguments are not supported in execute; pass the values one by one, or a list to gather([...])")
		case p.peek(tkIdent) && next.k == tkOp && next.lit == "=":
			name := p.expectIdent()
			p.expectOp("=")
			if slices.ContainsFunc(kwargs, func(k kwarg) bool { return k.name == name }) {
				p.fail("keyword argument repeated: " + name)
			}
			kwargs = append(kwargs, kwarg{name, p.expr()})
		case len(kwargs) > 0:
			p.fail("positional argument follows keyword argument")
		default:
			if e := p.argGenerator(); e != nil {
				if len(args) > 0 {
					p.fail("Generator expression must be parenthesized")
				}
				return []expr{e}, nil
			}
			args = append(args, p.expr())
		}
		if !p.acceptOp(",") {
			break
		}
	}
	return args, kwargs
}

// argGenerator is f(x for x in y). It leaves the closing bracket.
func (p *parser) argGenerator() expr {
	e := p.comprehension("gen", ")")
	if e != nil {
		p.i--
	}
	return e
}

func (p *parser) params(end string) []param {
	var ps []param
	for !p.peekOp(end) && p.err == nil {
		if p.peekOp("*") || p.peekOp("**") || p.peekOp("/") {
			p.fail("*args, **kwargs, and / are not supported in execute; name every parameter")
		}
		q := param{name: p.expectIdent()}
		if end == ")" && p.acceptOp(":") {
			p.expr() // type hints have no effect
		}
		if p.acceptOp("=") {
			q.def = p.expr()
		}
		ps = append(ps, q)
		if !p.acceptOp(",") {
			break
		}
	}
	return ps
}

func (p *parser) atEnd() bool {
	return p.peek(tkNL) || p.peek(tkEOF) || p.peek(tkDedent) || p.peekOp(";")
}

func (p *parser) skipNL() {
	for p.accept(tkNL) {
	}
}

func (p *parser) kw(s string) bool {
	return p.peek(tkIdent) && p.cur().lit == s
}

func (p *parser) acceptKw(s string) bool {
	if p.kw(s) {
		p.i++
		return true
	}
	return false
}

func (p *parser) expectKw(s string) {
	if !p.acceptKw(s) {
		p.fail("expected " + s)
	}
}

func (p *parser) expectIdent() string {
	if !p.peek(tkIdent) || slices.Contains(keywords, p.cur().lit) {
		p.unexpected()
		return ""
	}
	return p.advance().lit
}

// keywords cannot be used as names.
var keywords = []string{
	"False", "None", "True", "and", "as", "assert", "async", "await", "break", "class", "continue", "def", "del",
	"elif", "else", "except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda", "nonlocal",
	"not", "or", "pass", "raise", "return", "try", "while", "with", "yield",
}

func (p *parser) unexpected() {
	switch t := p.cur(); {
	case p.kw("yield") || p.kw("del"):
		p.fail(t.lit + " is not supported in execute" + map[string]string{"del": "; use .pop() or slices"}[t.lit])
	case t.k == tkIndent:
		p.fail("unexpected indent")
	case t.lit == "" && t.k != tkStr:
		p.fail("the line ends too early")
	default:
		p.fail("invalid syntax near " + quotePy(t.lit, false))
	}
}

func (p *parser) peek(k tkind) bool {
	if p.i >= len(p.toks) {
		return k == tkEOF
	}
	return p.toks[p.i].k == k
}

func (p *parser) peekOp(s string) bool {
	return p.peek(tkOp) && p.cur().lit == s
}

func (p *parser) accept(k tkind) bool {
	if p.peek(k) {
		p.i++
		return true
	}
	return false
}

func (p *parser) acceptOp(s string) bool {
	if p.peekOp(s) {
		p.i++
		return true
	}
	return false
}

func (p *parser) expectOp(s string) {
	if !p.acceptOp(s) {
		if p.atEnd() {
			p.fail("expected " + s)
		}
		p.unexpected()
	}
}

func (p *parser) isAug() bool {
	if !p.peek(tkOp) {
		return false
	}
	switch p.cur().lit {
	case "+=", "-=", "*=", "/=", "//=", "%=", "**=", "&=", "|=", "^=", "<<=", ">>=":
		return true
	default:
		return false
	}
}

func (p *parser) cur() token {
	if p.i >= len(p.toks) {
		return token{k: tkEOF}
	}
	return p.toks[p.i]
}

func (p *parser) advance() token {
	t := p.cur()
	if p.i < len(p.toks) {
		p.i++
	}
	return t
}

func (p *parser) fail(msg string) {
	if p.err != nil {
		return
	}
	line := 1
	if p.i < len(p.toks) {
		line = p.toks[p.i].line
	}
	p.err = fmt.Errorf("line %d: %s", line, msg)
}

func parseNumber(lit string) (*value, error) {
	low := strings.ToLower(lit)
	if strings.ContainsAny(low, ".e") && !strings.HasPrefix(low, "0x") {
		return parseFloat(lit)
	}
	return parseInt(lit, 0)
}
