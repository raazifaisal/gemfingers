package codemode

// Statement and expression nodes for the execute sandbox.
// The grammar covers assignments, if/elif/else, while, for, try/except/else/finally,
// def, async def, lambda, await, comprehensions, f-strings, global, and nonlocal.
// class, with, match, yield, del, walrus, starred arguments, and decorators are
// rejected with an explicit error.

type stmt struct {
	line int
	node stmtNode
}

type stmtNode interface{ isStmt() }

type expr interface{ isExpr() }

// scope lists the names that a function or a comprehension assigns. As in
// Python, such a name is local everywhere in it, also before the assignment.
type scope struct {
	locals map[string]bool
	outer  map[string]string // names declared "global" or "nonlocal"
}

type passStmt struct{}
type breakStmt struct{}
type contStmt struct{}
type returnStmt struct{ value expr }
type raiseStmt struct{ value expr } // nil means bare raise
type assertStmt struct {
	test expr
	msg  expr
}
type exprStmt struct{ value expr }
type assignStmt struct {
	targets []expr
	value   expr
}
type augStmt struct {
	target expr
	op     string
	value  expr
}
type ifClause struct {
	test expr
	body []stmt
}
type ifStmt struct {
	clauses []ifClause
	orelse  []stmt
}
type whileStmt struct {
	test   expr
	body   []stmt
	orelse []stmt
}
type forStmt struct {
	target expr
	iter   expr
	body   []stmt
	orelse []stmt
}
type handler struct {
	typ  expr // nil means bare except
	name string
	body []stmt
}
type tryStmt struct {
	body     []stmt
	handlers []handler
	orelse   []stmt
	final    []stmt
}
type param struct {
	name string
	def  expr
}
type funcStmt struct {
	name string
	funcDef
	body  []stmt
	async bool
}

// funcDef is what def and lambda share.
type funcDef struct {
	params []param
	sig    *signature
	scope  *scope
}

func (*passStmt) isStmt()   {}
func (*breakStmt) isStmt()  {}
func (*contStmt) isStmt()   {}
func (*returnStmt) isStmt() {}
func (*raiseStmt) isStmt()  {}
func (*assertStmt) isStmt() {}
func (*exprStmt) isStmt()   {}
func (*assignStmt) isStmt() {}
func (*augStmt) isStmt()    {}
func (*ifStmt) isStmt()     {}
func (*whileStmt) isStmt()  {}
func (*forStmt) isStmt()    {}
func (*tryStmt) isStmt()    {}
func (*funcStmt) isStmt()   {}

type nameExpr struct{ id string }
type litExpr struct{ v *value }
type unaryExpr struct {
	op string
	x  expr
}
type binExpr struct {
	op   string
	l, r expr
}
type boolExpr struct {
	op   string
	l, r expr
}
type cmpExpr struct {
	left expr
	ops  []string
	rest []expr
}
type kwarg struct {
	name  string
	value expr
}
type callExpr struct {
	fn     expr
	args   []expr
	kwargs []kwarg
}
type attrExpr struct {
	x    expr
	name string
}
type indexExpr struct {
	x     expr
	index expr
}
type sliceExpr struct {
	start expr
	stop  expr
	step  expr
}
type listExpr struct{ elts []expr }
type tupleExpr struct{ elts []expr }
type dictExpr struct {
	keys []expr
	vals []expr
}
type setExpr struct{ elts []expr }
type compGen struct {
	target expr
	iter   expr
	ifs    []expr
}
type compExpr struct {
	kind  string // list, set, dict, gen
	elt   expr
	key   expr
	gens  []compGen
	scope *scope
}
type ifExpr struct {
	body, test, orelse expr
}
type lambdaExpr struct {
	funcDef
	body expr
}

// fpart is literal text, or a field like {expr!r:spec}.
type fpart struct {
	lit  string
	expr expr
	conv byte
	spec []fpart
}
type fstringExpr struct{ parts []fpart }
type awaitExpr struct{ x expr }

func (*nameExpr) isExpr()    {}
func (*litExpr) isExpr()     {}
func (*unaryExpr) isExpr()   {}
func (*binExpr) isExpr()     {}
func (*boolExpr) isExpr()    {}
func (*cmpExpr) isExpr()     {}
func (*callExpr) isExpr()    {}
func (*attrExpr) isExpr()    {}
func (*indexExpr) isExpr()   {}
func (*sliceExpr) isExpr()   {}
func (*listExpr) isExpr()    {}
func (*tupleExpr) isExpr()   {}
func (*dictExpr) isExpr()    {}
func (*setExpr) isExpr()     {}
func (*compExpr) isExpr()    {}
func (*ifExpr) isExpr()      {}
func (*lambdaExpr) isExpr()  {}
func (*fstringExpr) isExpr() {}
func (*awaitExpr) isExpr()   {}
