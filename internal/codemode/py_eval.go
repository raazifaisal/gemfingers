package codemode

import (
	"errors"
	"strings"
)

var (
	errBreak    = errors.New("break")
	errContinue = errors.New("continue")
)

type returnSignal struct{ v *value }

func (r *returnSignal) Error() string { return "return" }

// host connects a script to the server.
type host struct {
	call func(name string, args map[string]any) (map[string]any, error)
	mem  func(op, key, rawJSON string) (string, bool, error)
	log  func(string)
}

// state is shared by everything that one script runs.
type state struct {
	host
	globals *env
	depth   int    // nested calls
	exc     *pyExc // handled by the current except block, for a bare raise
	printed string // text of print(..., end="") that waits for its line end
	pending []*coroutine
}

// env holds the variables of one call, comprehension, or the script itself.
type env struct {
	vars   map[string]*value
	scope  *scope
	parent *env
	st     *state
}

func (e *env) child(s *scope) *env {
	return &env{vars: make(map[string]*value, len(s.locals)), scope: s, parent: e, st: e.st}
}

func (e *env) get(name string) (*value, error) {
	at := e
	if e.scope.outer[name] == "global" {
		at = e.st.globals
	}
	unbound := false
	for ; at != nil; at = at.parent {
		if v := at.vars[name]; v != nil {
			return v, nil
		}
		if at.scope.locals[name] {
			// The script itself may still mean the builtin, as in list = list(x).
			if unbound = true; at != e.st.globals {
				break
			}
		}
	}
	if unbound {
		return nil, py("UnboundLocalError", "variable '%s' is used before it has a value; a function that changes an outer variable needs nonlocal %s", name, name)
	}
	return nil, py("NameError", "name '%s' is not defined", name)
}

func (e *env) set(name string, v *value) {
	at := e
	switch e.scope.outer[name] {
	case "global":
		at = e.st.globals
	case "nonlocal":
		for at = e.parent; !at.scope.locals[name]; at = at.parent {
		}
	}
	at.vars[name] = v
}

func evalProgram(body []stmt, names *scope, h host) (*value, error) {
	st := &state{host: h}
	builtins := &env{vars: newBuiltins(st), scope: newScope(), st: st}
	st.globals = builtins.child(names)
	result, err := runBody(body, st.globals)
	st.finish()
	if err == nil && result.k == vCoro {
		return nil, py("RuntimeError", "the script returned a call that did not run; write return await %s(...)", result.x.(*coroutine).name)
	}
	return result, noStop(err)
}

// finish prints what is left and names the calls that were never awaited. Python
// would only write that to a console that nobody sees here.
func (st *state) finish() {
	if st.log == nil {
		return
	}
	if st.printed != "" {
		st.log(st.printed)
	}
	for _, c := range st.pending {
		if !c.started {
			st.log("warning: " + c.name + "(...) was never awaited, so it did not run; write await in front of it")
		}
	}
}

// noStop keeps a StopIteration from ending a loop outside the function.
func noStop(err error) error {
	if exc, ok := err.(*pyExc); ok && exc.typ == "StopIteration" {
		return &pyExc{typ: "RuntimeError", args: []*value{strVal("next() raised StopIteration; give it a default, like next(it, None)")}, line: exc.line}
	}
	return err
}

// runBody runs a function body and returns its result.
func runBody(body []stmt, e *env) (*value, error) {
	err := evalBlock(body, e)
	if r, ok := err.(*returnSignal); ok {
		return r.v, nil
	}
	if err != nil {
		return nil, err
	}
	return none, nil
}

func evalBlock(body []stmt, e *env) error {
	for _, s := range body {
		if err := evalStmt(s.node, e); err != nil {
			if exc, ok := err.(*pyExc); ok && exc.line == 0 {
				exc.line = s.line
			}
			return err
		}
	}
	return nil
}

func evalStmt(s stmtNode, e *env) error {
	switch st := s.(type) {
	case *passStmt:
		return nil
	case *breakStmt:
		return errBreak
	case *contStmt:
		return errContinue
	case *exprStmt:
		_, err := evalExpr(st.value, e)
		return err
	case *returnStmt:
		if st.value == nil {
			return &returnSignal{none}
		}
		v, err := evalExpr(st.value, e)
		if err != nil {
			return err
		}
		return &returnSignal{v}
	case *raiseStmt:
		return evalRaise(st, e)
	case *assertStmt:
		ok, err := evalTest(st.test, e)
		if ok || err != nil {
			return err
		}
		exc := &pyExc{typ: "AssertionError"}
		if st.msg != nil {
			msg, err := evalExpr(st.msg, e)
			if err != nil {
				return err
			}
			exc.args = []*value{msg}
		}
		return exc
	case *assignStmt:
		v, err := evalExpr(st.value, e)
		if err != nil {
			return err
		}
		for _, target := range st.targets {
			if err := assign(target, v, e); err != nil {
				return err
			}
		}
		return nil
	case *augStmt:
		return evalAug(st, e)
	case *ifStmt:
		for _, c := range st.clauses {
			ok, err := evalTest(c.test, e)
			if err != nil {
				return err
			}
			if ok {
				return evalBlock(c.body, e)
			}
		}
		return evalBlock(st.orelse, e)
	case *whileStmt:
		for {
			ok, err := evalTest(st.test, e)
			if err != nil {
				return err
			}
			if !ok {
				return evalBlock(st.orelse, e)
			}
			if err := evalBlock(st.body, e); err == errBreak {
				return nil
			} else if err != nil && err != errContinue {
				return err
			}
		}
	case *forStmt:
		v, err := evalExpr(st.iter, e)
		if err != nil {
			return err
		}
		next, err := iterate(v)
		if err != nil {
			return err
		}
		for {
			item, err := next()
			if err != nil {
				return err
			}
			if item == nil {
				return evalBlock(st.orelse, e)
			}
			if err := assign(st.target, item, e); err != nil {
				return err
			}
			if err := evalBlock(st.body, e); err == errBreak {
				return nil
			} else if err != nil && err != errContinue {
				return err
			}
		}
	case *tryStmt:
		return evalTry(st, e)
	case *funcStmt:
		f, err := newFunc(st.name, &st.funcDef, e)
		if err != nil {
			return err
		}
		f.body, f.async = st.body, st.async
		e.set(st.name, &value{k: vFunc, x: f})
		return nil
	}
	return errors.New("unknown statement")
}

func evalRaise(st *raiseStmt, e *env) error {
	if st.value == nil {
		if e.st.exc == nil {
			return py("RuntimeError", "No active exception to reraise")
		}
		return e.st.exc
	}
	v, err := evalExpr(st.value, e)
	if err != nil {
		return err
	}
	if b, ok := v.x.(*builtin); ok && isSubtype(b.typ, "BaseException") {
		return &pyExc{typ: b.typ}
	}
	if v.k != vExc {
		return py("TypeError", "exceptions must derive from BaseException, not %s", typeName(v))
	}
	return v.x.(*pyExc)
}

func evalTry(st *tryStmt, e *env) error {
	err := evalBlock(st.body, e)
	if exc, ok := err.(*pyExc); ok {
		err = evalHandlers(st.handlers, exc, e)
	} else if err == nil {
		err = evalBlock(st.orelse, e)
	}
	if ferr := evalBlock(st.final, e); ferr != nil {
		return ferr
	}
	return err
}

func evalHandlers(handlers []handler, exc *pyExc, e *env) error {
	for _, h := range handlers {
		if h.typ != nil {
			class, err := evalExpr(h.typ, e)
			if err != nil {
				return err
			}
			if ok, err := isinstance(exc.typ, class); err != nil {
				return err
			} else if !ok {
				continue
			}
		}
		if h.name != "" {
			e.set(h.name, &value{k: vExc, x: exc})
		}
		before := e.st.exc
		e.st.exc = exc
		err := evalBlock(h.body, e)
		e.st.exc = before
		if h.name != "" {
			e.set(h.name, nil)
		}
		return err
	}
	return exc
}

func newFunc(name string, def *funcDef, e *env) (*userFunc, error) {
	f := &userFunc{name: name, sig: def.sig, scope: def.scope, env: e, defaults: make([]*value, len(def.params))}
	for i, p := range def.params {
		if p.def != nil {
			v, err := evalExpr(p.def, e)
			if err != nil {
				return nil, err
			}
			f.defaults[i] = v
		}
	}
	return f, nil
}

func evalTest(x expr, e *env) (bool, error) {
	v, err := evalExpr(x, e)
	if err != nil {
		return false, err
	}
	return truth(v), nil
}

func evalExpr(x expr, e *env) (*value, error) {
	switch x := x.(type) {
	case *litExpr:
		return x.v, nil
	case *nameExpr:
		return e.get(x.id)
	case *unaryExpr:
		v, err := evalExpr(x.x, e)
		if err != nil {
			return nil, err
		}
		return unaryOp(x.op, v)
	case *binExpr:
		l, err := evalExpr(x.l, e)
		if err != nil {
			return nil, err
		}
		r, err := evalExpr(x.r, e)
		if err != nil {
			return nil, err
		}
		return binOp(x.op, l, r)
	case *boolExpr:
		l, err := evalExpr(x.l, e)
		if err != nil || truth(l) == (x.op == "or") {
			return l, err
		}
		return evalExpr(x.r, e)
	case *cmpExpr:
		return evalCompare(x, e)
	case *callExpr:
		return evalCall(x, e)
	case *attrExpr:
		v, err := evalExpr(x.x, e)
		if err != nil {
			return nil, err
		}
		return getAttr(v, x.name)
	case *indexExpr:
		v, err := evalExpr(x.x, e)
		if err != nil {
			return nil, err
		}
		key, err := evalExpr(x.index, e)
		if err != nil {
			return nil, err
		}
		return getItem(v, key)
	case *sliceExpr:
		var parts [3]*value
		for i, part := range []expr{x.start, x.stop, x.step} {
			if part != nil {
				v, err := evalExpr(part, e)
				if err != nil {
					return nil, err
				}
				parts[i] = v
			}
		}
		return &value{k: vSlice, x: sliceObj{parts[0], parts[1], parts[2]}}, nil
	case *listExpr:
		items, err := evalList(x.elts, e)
		return listVal(items), err
	case *tupleExpr:
		items, err := evalList(x.elts, e)
		return tupleVal(items), err
	case *dictExpr:
		t := &table{}
		for i := range x.keys {
			k, err := evalExpr(x.keys[i], e)
			if err != nil {
				return nil, err
			}
			v, err := evalExpr(x.vals[i], e)
			if err != nil {
				return nil, err
			}
			if err := t.set(k, v); err != nil {
				return nil, err
			}
		}
		return dictVal(t), nil
	case *setExpr:
		items, err := evalList(x.elts, e)
		if err != nil {
			return nil, err
		}
		t, err := toSet(listVal(items))
		return setVal(t), err
	case *compExpr:
		return evalComp(x, e)
	case *ifExpr:
		ok, err := evalTest(x.test, e)
		if err != nil {
			return nil, err
		}
		if ok {
			return evalExpr(x.body, e)
		}
		return evalExpr(x.orelse, e)
	case *lambdaExpr:
		f, err := newFunc("<lambda>", &x.funcDef, e)
		if err != nil {
			return nil, err
		}
		f.result = x.body
		return &value{k: vFunc, x: f}, nil
	case *fstringExpr:
		s, err := evalFields(x.parts, e)
		return strVal(s), err
	case *awaitExpr:
		v, err := evalExpr(x.x, e)
		if err != nil {
			return nil, err
		}
		if v.k != vCoro {
			return nil, py("TypeError", "object %s can't be used in 'await' expression; only tools.*, gather, sleep, and async functions need await", typeName(v))
		}
		c := v.x.(*coroutine)
		if err := c.start(); err != nil {
			return nil, err
		}
		return c.run()
	}
	return nil, errors.New("unknown expression")
}

func evalList(elts []expr, e *env) ([]*value, error) {
	out := make([]*value, len(elts))
	for i, x := range elts {
		v, err := evalExpr(x, e)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func evalCompare(x *cmpExpr, e *env) (*value, error) {
	left, err := evalExpr(x.left, e)
	if err != nil {
		return nil, err
	}
	for i, op := range x.ops {
		right, err := evalExpr(x.rest[i], e)
		if err != nil {
			return nil, err
		}
		ok, err := compareOp(op, left, right)
		if err != nil || !ok {
			return vFalse, err
		}
		left = right
	}
	return vTrue, nil
}

func compareOp(op string, l, r *value) (ok bool, err error) {
	switch op {
	case "==":
		return equal(l, r, 0)
	case "!=":
		ok, err = equal(l, r, 0)
		return !ok, err
	case "is":
		return identical(l, r), nil
	case "is not":
		return !identical(l, r), nil
	case "in":
		return contains(r, l)
	case "not in":
		ok, err = contains(r, l)
		return !ok, err
	}
	return ordered(op, l, r, 0)
}

// identical treats equal plain values as one object, as Python does for the
// small and constant ones.
func identical(a, b *value) bool {
	if a == b {
		return true
	}
	if a.k != b.k || (!isNum(a) && a.k != vStr && a.k != vNone) {
		return false
	}
	same, _ := equal(a, b, 0)
	return same
}

func evalCall(x *callExpr, e *env) (*value, error) {
	f, err := evalExpr(x.fn, e)
	if err != nil {
		return nil, err
	}
	args, err := evalList(x.args, e)
	if err != nil {
		return nil, err
	}
	var kw []kwval
	for _, k := range x.kwargs {
		v, err := evalExpr(k.value, e)
		if err != nil {
			return nil, err
		}
		kw = append(kw, kwval{k.name, v})
	}
	return callVal(f, args, kw)
}

func callVal(f *value, args []*value, kw []kwval) (*value, error) {
	switch x := f.x.(type) {
	case *builtin:
		slots, err := x.sig.bind(x.name, args, kw)
		if err != nil {
			return nil, err
		}
		return x.fn(slots)
	case *userFunc:
		slots, err := x.sig.bind(x.name, args, kw)
		if err != nil {
			return nil, err
		}
		e := x.env.child(x.scope)
		for i, name := range x.sig.names {
			if slots[i] == nil {
				slots[i] = x.defaults[i]
			}
			e.vars[name] = slots[i]
		}
		if x.async {
			return e.st.coroutine(x.name, false, func() (*value, error) {
				v, err := x.run(e)
				return v, noStop(err)
			}), nil
		}
		return x.run(e)
	}
	return nil, py("TypeError", "'%s' object is not callable", typeName(f))
}

func (f *userFunc) run(e *env) (*value, error) {
	if e.st.depth >= maxDepth {
		return nil, py("RecursionError", "maximum recursion depth exceeded: %s() is %d calls deep", f.name, maxDepth)
	}
	e.st.depth++
	defer func() { e.st.depth-- }()
	if f.result != nil {
		return evalExpr(f.result, e)
	}
	return runBody(f.body, e)
}

// coroutine makes a call that runs when it is awaited.
func (st *state) coroutine(name string, parallel bool, run func() (*value, error)) *value {
	c := &coroutine{name: name, parallel: parallel, run: run}
	st.pending = append(st.pending, c)
	return &value{k: vCoro, x: c}
}

func (c *coroutine) start() error {
	if c.started {
		return py("RuntimeError", "cannot reuse the already awaited call %s(...); call it again", c.name)
	}
	c.started = true
	return nil
}

func evalFields(parts []fpart, e *env) (string, error) {
	var b strings.Builder
	for _, part := range parts {
		b.WriteString(part.lit)
		if part.expr == nil {
			continue
		}
		v, err := evalExpr(part.expr, e)
		if err != nil {
			return "", err
		}
		spec, err := evalFields(part.spec, e)
		if err != nil {
			return "", err
		}
		s, err := convert(v, part.conv, spec)
		if err != nil {
			return "", err
		}
		if err := room(b.Len()+len(s), 1); err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

func evalComp(c *compExpr, e *env) (*value, error) {
	first, err := evalExpr(c.gens[0].iter, e)
	if err != nil {
		return nil, err
	}
	next, err := iterate(first)
	if err != nil {
		return nil, err
	}
	inner := e.child(c.scope)
	advance := c.loops(next, inner)
	one := func() (*value, error) {
		if ok, err := advance(); !ok {
			return nil, err
		}
		return evalExpr(c.elt, inner)
	}
	if c.kind == "gen" {
		return iterVal("generator", func() (*value, error) {
			v, err := one()
			return v, noStop(err)
		}), nil
	}
	out, t := &value{k: vList}, &table{}
	for {
		if c.key != nil {
			ok, err := advance()
			if err != nil {
				return nil, err
			}
			if !ok {
				return dictVal(t), nil
			}
			k, err := evalExpr(c.key, inner)
			if err != nil {
				return nil, err
			}
			v, err := evalExpr(c.elt, inner)
			if err != nil {
				return nil, err
			}
			if err := t.set(k, v); err != nil {
				return nil, err
			}
			continue
		}
		v, err := one()
		if err != nil {
			return nil, err
		}
		switch {
		case v == nil && c.kind == "set":
			return setVal(t), nil
		case v == nil:
			return out, nil
		case c.kind == "set":
			if err := t.set(v, nil); err != nil {
				return nil, err
			}
		default:
			out.list = append(out.list, v)
		}
	}
}

// loops returns a function that sets the loop variables to the next
// combination, and reports false after the last one.
func (c *compExpr) loops(first iterator, e *env) func() (bool, error) {
	its := []iterator{first}
	return func() (bool, error) {
		for len(its) > 0 {
			g := c.gens[len(its)-1]
			item, err := its[len(its)-1]()
			if err != nil {
				its = nil
				return false, err
			}
			if item == nil {
				its = its[:len(its)-1]
				continue
			}
			ok := true
			err = assign(g.target, item, e)
			for i := 0; i < len(g.ifs) && ok && err == nil; i++ {
				ok, err = evalTest(g.ifs[i], e)
			}
			if err != nil {
				its = nil
				return false, err
			}
			if !ok {
				continue
			}
			if len(its) == len(c.gens) {
				return true, nil
			}
			v, err := evalExpr(c.gens[len(its)].iter, e)
			if err != nil {
				return false, err
			}
			next, err := iterate(v)
			if err != nil {
				return false, err
			}
			its = append(its, next)
		}
		return false, nil
	}
}

func assign(target expr, v *value, e *env) error {
	switch t := target.(type) {
	case *nameExpr:
		e.set(t.id, v)
		return nil
	case *tupleExpr:
		return unpack(t.elts, v, e)
	case *listExpr:
		return unpack(t.elts, v, e)
	case *indexExpr:
		obj, err := evalExpr(t.x, e)
		if err != nil {
			return err
		}
		key, err := evalExpr(t.index, e)
		if err != nil {
			return err
		}
		return setItem(obj, key, v)
	}
	return errors.New("unknown assignment target")
}

func unpack(targets []expr, v *value, e *env) error {
	next, err := iterate(v)
	if err != nil {
		return py("TypeError", "cannot unpack non-iterable %s object", typeName(v))
	}
	items := make([]*value, 0, len(targets))
	for len(items) <= len(targets) {
		item, err := next()
		if err != nil {
			return err
		}
		if item == nil {
			break
		}
		items = append(items, item)
	}
	if len(items) < len(targets) {
		return py("ValueError", "not enough values to unpack (expected %d, got %d)", len(targets), len(items))
	}
	if len(items) > len(targets) {
		return py("ValueError", "too many values to unpack (expected %d)", len(targets))
	}
	for i, t := range targets {
		if err := assign(t, items[i], e); err != nil {
			return err
		}
	}
	return nil
}

// evalAug is x += y. It evaluates the parts of the target once.
func evalAug(st *augStmt, e *env) error {
	var obj, key *value
	get := func() (*value, error) { return evalExpr(st.target, e) }
	set := func(v *value) error { return assign(st.target, v, e) }
	if t, ok := st.target.(*indexExpr); ok {
		var err error
		if obj, err = evalExpr(t.x, e); err != nil {
			return err
		}
		if key, err = evalExpr(t.index, e); err != nil {
			return err
		}
		get = func() (*value, error) { return getItem(obj, key) }
		set = func(v *value) error { return setItem(obj, key, v) }
	}
	old, err := get()
	if err != nil {
		return err
	}
	by, err := evalExpr(st.value, e)
	if err != nil {
		return err
	}
	v, err := changeInPlace(st.op, old, by)
	if v == nil && err == nil {
		v, err = binOp(st.op, old, by)
	}
	if err != nil {
		return err
	}
	return set(v)
}

// changeInPlace changes a list, set, or dict itself, so other names for it see
// the change. It returns nil, nil when the operator makes a new value.
func changeInPlace(op string, v, by *value) (*value, error) {
	switch {
	case v.k == vList && op == "+":
		return v, extend(v, by)
	case v.k == vList && op == "*" && isInt(by):
		out, err := repeat(v, by)
		if err != nil {
			return nil, err
		}
		v.list = out.list
		return v, nil
	case v.k == vDict && op == "|":
		return v, update(v.table(), by)
	case v.k == vSet && !v.table().frozen && isSet(by):
		out, err := seqOp(op, v, by)
		if out == nil || err != nil {
			return nil, err
		}
		out.table().packed = v.table().packed + 1
		*v.table() = *out.table()
		return v, nil
	}
	return nil, nil
}

func unaryOp(op string, v *value) (*value, error) {
	switch {
	case op == "not":
		return boolVal(!truth(v)), nil
	case op == "~" && isInt(v): // ~x is -x-1
		n, err := arith("-", intVal(-1), v)
		return n, err
	case op == "-" && v.k == vFloat:
		return floatVal(-v.f), nil
	case op == "-" && isInt(v):
		return arith("-", intVal(0), v)
	case op == "+" && v.k == vFloat:
		return v, nil
	case op == "+" && isInt(v):
		return arith("+", v, intVal(0))
	}
	return nil, py("TypeError", "bad operand type for unary %s: '%s'", op, typeName(v))
}

func binOp(op string, l, r *value) (*value, error) {
	var v *value
	var err error
	if isNum(l) && isNum(r) {
		v, err = arith(op, l, r)
	} else {
		v, err = seqOp(op, l, r)
	}
	if v == nil && err == nil {
		return nil, py("TypeError", "unsupported operand type(s) for %s: '%s' and '%s'", op, typeName(l), typeName(r))
	}
	return v, err
}
