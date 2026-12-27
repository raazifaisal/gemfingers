package codemode

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// types holds every type object, so type(x) == int compares the same object.
var types = map[string]*value{}

// typeVal returns the type with this name. Types without a constructor can only
// be compared and printed.
func typeVal(name string) *value {
	t := types[name]
	if t == nil {
		t = fn(name, "*args", func([]*value) (*value, error) {
			return nil, py("TypeError", "cannot create '%s' instances", name)
		})
		t.x.(*builtin).typ = name
		types[name] = t
	}
	return t
}

func constructor(name, sig string, f func(a []*value) (*value, error)) {
	b := typeVal(name).x.(*builtin)
	b.sig, b.fn = parseSignature(sig), f
}

func init() {
	for name := range typeParent {
		if isSubtype(name, "BaseException") {
			constructor(name, "*args", func(a []*value) (*value, error) {
				return &value{k: vExc, x: &pyExc{typ: name, args: a[0].list}}, nil
			})
		}
	}
	constructor("bool", "x=, /", func(a []*value) (*value, error) { return boolVal(a[0] != nil && truth(a[0])), nil })
	constructor("str", "object=", func(a []*value) (*value, error) {
		if a[0] == nil {
			return strVal(""), nil
		}
		s, err := str(a[0])
		return strVal(s), err
	})
	constructor("int", "x=, /, base=", func(a []*value) (*value, error) {
		x := a[0]
		switch {
		case a[1] != nil:
			base, err := wantInt(a[1], "int() base")
			if err != nil {
				return nil, err
			}
			if base != 0 && (base < 2 || base > 36) {
				return nil, py("ValueError", "int() base must be >= 2 and <= 36, or 0")
			}
			if x == nil || x.k != vStr {
				return nil, py("TypeError", "int() can't convert non-string with explicit base")
			}
			return parseInt(x.s, base)
		case x == nil:
			return intVal(0), nil
		case x.k == vStr:
			return parseInt(x.s, 10)
		case x.k == vFloat:
			return floatToInt(x.f)
		case isInt(x):
			return arith("+", x, intVal(0))
		}
		return nil, py("TypeError", "int() argument must be a string or a number, not '%s'", typeName(x))
	})
	constructor("float", "x=, /", func(a []*value) (*value, error) {
		x := a[0]
		switch {
		case x == nil:
			return floatVal(0), nil
		case x.k == vStr:
			return parseFloat(x.s)
		case isNum(x):
			f, err := asFloat(x)
			return floatVal(f), err
		}
		return nil, py("TypeError", "float() argument must be a string or a number, not '%s'", typeName(x))
	})
	constructor("list", "iterable=, /", func(a []*value) (*value, error) {
		if a[0] == nil {
			return listVal(nil), nil
		}
		items, err := collect(a[0])
		return listVal(items), err
	})
	constructor("tuple", "iterable=, /", func(a []*value) (*value, error) {
		if a[0] == nil {
			return tupleVal(nil), nil
		}
		items, err := collect(a[0])
		return tupleVal(items), err
	})
	constructor("dict", "*args, **kwargs", func(a []*value) (*value, error) {
		t := &table{}
		return dictVal(t), dictFill(t, "dict", a)
	})
	for _, name := range []string{"set", "frozenset"} {
		constructor(name, "iterable=, /", func(a []*value) (*value, error) {
			t := &table{}
			if a[0] != nil {
				from, err := toSet(a[0])
				if err != nil {
					return nil, err
				}
				t = combine("|", from, t)
			}
			t.frozen = name == "frozenset"
			return setVal(t), nil
		})
	}
	constructor("range", "*args", func(a []*value) (*value, error) {
		args, r := a[0].list, rangeObj{step: 1}
		if len(args) < 1 || len(args) > 3 {
			return nil, py("TypeError", "range expected 1 to 3 arguments, got %d", len(args))
		}
		var n [3]int64
		for i, arg := range args {
			at, err := wantInt(arg, "every range() argument")
			if err != nil {
				return nil, err
			}
			n[i] = int64(at)
		}
		switch len(args) {
		case 1:
			r.stop = n[0]
		case 3:
			r.step = n[2]
			fallthrough
		case 2:
			r.start, r.stop = n[0], n[1]
		}
		if r.step == 0 {
			return nil, py("ValueError", "range() arg 3 must not be zero")
		}
		if rangeItems(r) > math.MaxInt64 {
			return nil, py("OverflowError", "the range has too many items")
		}
		return &value{k: vRange, x: r}, nil
	})
	constructor("slice", "*args", func(a []*value) (*value, error) {
		args := a[0].list
		if len(args) < 1 || len(args) > 3 {
			return nil, py("TypeError", "slice expected 1 to 3 arguments, got %d", len(args))
		}
		s := sliceObj{stop: args[0]}
		if len(args) > 1 {
			s.start, s.stop = args[0], args[1]
		}
		if len(args) > 2 {
			s.step = args[2]
		}
		return &value{k: vSlice, x: s}, nil
	})
}

// newBuiltins returns the names that every script starts with.
func newBuiltins(st *state) map[string]*value {
	vars := map[string]*value{}
	for _, name := range []string{"bool", "dict", "float", "frozenset", "int", "list", "range", "set", "slice", "str", "tuple"} {
		vars[name] = typeVal(name)
	}
	for name := range typeParent {
		if isSubtype(name, "BaseException") && name != "error" && name != "JSONDecodeError" {
			vars[name] = typeVal(name)
		}
	}
	for _, f := range []*value{
		fn("abs", "x, /", func(a []*value) (*value, error) {
			if a[0].k == vFloat {
				return floatVal(math.Abs(a[0].f)), nil
			}
			if isInt(a[0]) && bigOf(a[0]).Sign() < 0 {
				return unaryOp("-", a[0])
			}
			return unaryOp("+", a[0])
		}),
		fn("all", "iterable, /", func(a []*value) (*value, error) { return search(a[0], false) }),
		fn("any", "iterable, /", func(a []*value) (*value, error) { return search(a[0], true) }),
		fn("ascii", "obj, /", func(a []*value) (*value, error) {
			s, err := convert(a[0], 'a', "")
			return strVal(s), err
		}),
		fn("bin", "number, /", func(a []*value) (*value, error) { return prefixed(a[0], 'b') }),
		fn("callable", "obj, /", func(a []*value) (*value, error) {
			return boolVal(a[0].k == vBuiltin || a[0].k == vFunc), nil
		}),
		fn("chr", "i, /", func(a []*value) (*value, error) { return toChar(a[0], "ValueError") }),
		fn("divmod", "x, y, /", func(a []*value) (*value, error) {
			q, err := binOp("//", a[0], a[1])
			if err != nil {
				return nil, err
			}
			m, err := binOp("%", a[0], a[1])
			return tupleVal([]*value{q, m}), err
		}),
		fn("enumerate", "iterable, start=", bEnumerate),
		fn("filter", "function, iterable, /", bFilter),
		fn("format", "value, format_spec=, /", func(a []*value) (*value, error) {
			spec := ""
			if a[1] != nil {
				var err error
				if spec, err = wantStr(a[1], "format() argument 2"); err != nil {
					return nil, err
				}
			}
			s, err := format(a[0], spec)
			return strVal(s), err
		}),
		fn("gather", "*calls, return_exceptions=, max_concurrency=", st.gather),
		fn("hex", "number, /", func(a []*value) (*value, error) { return prefixed(a[0], 'x') }),
		fn("isinstance", "obj, class_or_tuple, /", func(a []*value) (*value, error) {
			ok, err := isinstance(typeName(a[0]), a[1])
			return boolVal(ok), err
		}),
		fn("iter", "iterable, /", func(a []*value) (*value, error) {
			if a[0].k == vIter {
				return a[0], nil
			}
			next, err := iterate(a[0])
			return iterVal(typeName(a[0])+"_iterator", next), err
		}),
		fn("len", "obj, /", bLen),
		fn("map", "function, *iterables", bMap),
		fn("max", "*args, key=, default=", func(a []*value) (*value, error) { return best("max", ">", a) }),
		fn("min", "*args, key=, default=", func(a []*value) (*value, error) { return best("min", "<", a) }),
		fn("next", "iterator, default=, /", func(a []*value) (*value, error) {
			if a[0].k != vIter {
				return nil, py("TypeError", "'%s' object is not an iterator; use next(iter(x))", typeName(a[0]))
			}
			v, err := a[0].x.(iterator)()
			if v != nil || err != nil {
				return v, err
			}
			if a[1] == nil {
				return nil, &pyExc{typ: "StopIteration"}
			}
			return a[1], nil
		}),
		fn("oct", "number, /", func(a []*value) (*value, error) { return prefixed(a[0], 'o') }),
		fn("ord", "c, /", func(a []*value) (*value, error) {
			if a[0].k != vStr || strLen(a[0]) != 1 {
				return nil, py("TypeError", "ord() expected a str of length 1")
			}
			return intVal(int64(textOf(a[0]).at(0))), nil
		}),
		fn("pow", "base, exp, mod=", func(a []*value) (*value, error) {
			if a[2] == nil || a[2].k == vNone {
				return binOp("**", a[0], a[1])
			}
			return powerMod(a[0], a[1], a[2])
		}),
		fn("print", "*args, sep=, end=, flush=", st.print),
		fn("repr", "obj, /", func(a []*value) (*value, error) {
			s, err := repr(a[0])
			return strVal(s), err
		}),
		fn("reversed", "sequence, /", func(a []*value) (*value, error) {
			items, err := collect(a[0])
			if err != nil {
				return nil, err
			}
			slices.Reverse(items)
			next, err := iterate(listVal(items))
			return iterVal("reversed", next), err
		}),
		fn("round", "number, ndigits=", func(a []*value) (*value, error) { return roundNumber(a[0], a[1]) }),
		fn("sleep", "seconds=", st.sleep),
		fn("sorted", "iterable, /, *, key=, reverse=", func(a []*value) (*value, error) {
			items, err := collect(a[0])
			if err != nil {
				return nil, err
			}
			return listVal(items), sorted(items, a[1], a[2])
		}),
		fn("sum", "iterable, /, start=", bSum),
		fn("type", "obj, /", func(a []*value) (*value, error) { return typeVal(typeName(a[0])), nil }),
		fn("zip", "*iterables", func(a []*value) (*value, error) {
			next, err := together(a[0].list)
			if err != nil {
				return nil, err
			}
			return iterVal("zip", func() (*value, error) {
				row, err := next()
				if row == nil {
					return nil, err
				}
				return tupleVal(row), nil
			}), nil
		}),
	} {
		vars[f.x.(*builtin).name] = f
	}
	vars["json"] = jsonModule()
	vars["re"] = reModule()
	vars["mem"] = memModule(st.mem)
	vars["tools"] = toolsModule(st)
	return vars
}

// search is any (want true) and all (want false).
func search(v *value, want bool) (*value, error) {
	next, err := iterate(v)
	if err != nil {
		return nil, err
	}
	for {
		item, err := next()
		if err != nil {
			return nil, err
		}
		if item == nil {
			return boolVal(!want), nil
		}
		if truth(item) == want {
			return boolVal(want), nil
		}
	}
}

func prefixed(v *value, typ byte) (*value, error) {
	if !isInt(v) {
		return nil, py("TypeError", "'%s' object cannot be interpreted as an integer", typeName(v))
	}
	s, err := formatSpec{fill: ' ', prec: -1, alt: true, typ: typ}.int(v)
	return strVal(s), err
}

func bEnumerate(a []*value) (*value, error) {
	next, err := iterate(a[0])
	if err != nil {
		return nil, err
	}
	i := intVal(0)
	if a[1] != nil {
		if i = a[1]; !isInt(i) {
			return nil, py("TypeError", "'%s' object cannot be interpreted as an integer", typeName(i))
		}
	}
	return iterVal("enumerate", func() (*value, error) {
		item, err := next()
		if item == nil {
			return nil, err
		}
		at := i
		i, err = arith("+", i, intVal(1))
		return tupleVal([]*value{at, item}), err
	}), nil
}

func bFilter(a []*value) (*value, error) {
	next, err := iterate(a[1])
	if err != nil {
		return nil, err
	}
	return iterVal("filter", func() (*value, error) {
		for {
			item, err := next()
			if item == nil {
				return nil, err
			}
			keep := item
			if a[0].k != vNone {
				if keep, err = callVal(a[0], []*value{item}, nil); err != nil {
					return nil, err
				}
			}
			if truth(keep) {
				return item, nil
			}
		}
	}), nil
}

func bLen(a []*value) (*value, error) {
	v := a[0]
	switch v.k {
	case vStr:
		return intVal(int64(strLen(v))), nil
	case vList, vTuple:
		return intVal(int64(len(v.list))), nil
	case vDict, vSet:
		return intVal(int64(v.table().len())), nil
	case vView:
		return intVal(int64(v.x.(viewObj).t.len())), nil
	case vRange:
		return intVal(rangeLen(v.x.(rangeObj))), nil
	}
	return nil, py("TypeError", "object of type '%s' has no len()", typeName(v))
}

// together steps through several iterables and ends with the shortest.
func together(vs []*value) (func() ([]*value, error), error) {
	its := make([]iterator, len(vs))
	for i, v := range vs {
		var err error
		if its[i], err = iterate(v); err != nil {
			return nil, err
		}
	}
	return func() ([]*value, error) {
		if len(its) == 0 {
			return nil, nil
		}
		row := make([]*value, len(its))
		for i, next := range its {
			var err error
			if row[i], err = next(); row[i] == nil {
				return nil, err
			}
		}
		return row, nil
	}, nil
}

func bMap(a []*value) (*value, error) {
	if len(a[1].list) == 0 {
		return nil, py("TypeError", "map() must have at least two arguments")
	}
	next, err := together(a[1].list)
	if err != nil {
		return nil, err
	}
	return iterVal("map", func() (*value, error) {
		row, err := next()
		if row == nil {
			return nil, err
		}
		return callVal(a[0], row, nil)
	}), nil
}

// best is min (op <) and max (op >).
func best(name, op string, a []*value) (*value, error) {
	items := a[0].list
	switch len(items) {
	case 0:
		return nil, py("TypeError", "%s expected at least 1 argument, got 0", name)
	case 1:
		var err error
		if items, err = collect(items[0]); err != nil {
			return nil, err
		}
	default:
		if a[2] != nil {
			return nil, py("TypeError", "%s() cannot use default with several values", name)
		}
	}
	if len(items) == 0 {
		if a[2] == nil {
			return nil, py("ValueError", "%s() arg is an empty sequence; pass default= for that case", name)
		}
		return a[2], nil
	}
	keys, err := keysOf(items, a[1])
	if err != nil {
		return nil, err
	}
	at := 0
	for i := range keys {
		better, err := ordered(op, keys[i], keys[at], 0)
		if err != nil {
			return nil, err
		}
		if better {
			at = i
		}
	}
	return items[at], nil
}

func bSum(a []*value) (*value, error) {
	next, err := iterate(a[0])
	if err != nil {
		return nil, err
	}
	total := intVal(0)
	if a[1] != nil {
		if total = a[1]; total.k == vStr {
			return nil, py("TypeError", "sum() can't sum strings; use ''.join(items)")
		}
	}
	for {
		item, err := next()
		if err != nil {
			return nil, err
		}
		if item == nil {
			return total, nil
		}
		if total, err = binOp("+", total, item); err != nil {
			return nil, err
		}
	}
}

func (st *state) print(a []*value) (*value, error) {
	sep, end := " ", "\n"
	for i, to := range []*string{&sep, &end} {
		if v := a[1+i]; v != nil && v.k != vNone {
			s, err := wantStr(v, "sep and end")
			if err != nil {
				return nil, err
			}
			*to = s
		}
	}
	parts := make([]string, len(a[0].list))
	for i, v := range a[0].list {
		var err error
		if parts[i], err = str(v); err != nil {
			return nil, err
		}
	}
	if st.log == nil {
		return none, nil
	}
	st.printed += strings.Join(parts, sep) + end
	if line, ok := strings.CutSuffix(st.printed, "\n"); ok {
		st.printed = ""
		st.log(line)
	}
	return none, nil
}

func (st *state) sleep(a []*value) (*value, error) {
	seconds := 0.0
	if a[0] != nil {
		if !isNum(a[0]) {
			return nil, py("TypeError", "sleep() needs a number of seconds, not %s", typeName(a[0]))
		}
		var err error
		if seconds, err = asFloat(a[0]); err != nil {
			return nil, err
		}
	}
	return st.coroutine("sleep", true, func() (*value, error) {
		// A script never runs longer than maxSeconds anyway.
		time.Sleep(time.Duration(min(max(seconds, 0), maxSeconds) * float64(time.Second)))
		return none, nil
	}), nil
}

const (
	defaultGatherConcurrency = 8
	maxGatherConcurrency     = 16
)

func (st *state) gather(a []*value) (*value, error) {
	limit := defaultGatherConcurrency
	if a[2] != nil {
		if a[2].k == vBool {
			return nil, py("TypeError", "max_concurrency must be an integer")
		}
		n, err := wantInt(a[2], "max_concurrency")
		if err != nil {
			return nil, err
		}
		if n < 1 {
			return nil, py("ValueError", "max_concurrency must be a positive integer")
		}
		limit = min(n, maxGatherConcurrency)
	}
	items := a[0].list
	if len(items) == 1 && items[0].k != vCoro {
		if _, err := iterate(items[0]); err != nil {
			return nil, py("TypeError", "gather() expects calls like tools.read_file({...}), or a list of them")
		}
		var err error
		if items, err = collect(items[0]); err != nil {
			return nil, err
		}
	}
	calls, parallel := make([]*coroutine, len(items)), true
	for i, item := range items {
		c, ok := item.x.(*coroutine)
		if !ok {
			return nil, py("TypeError", "gather() expects calls without await in front, not %s", typeName(item))
		}
		calls[i] = c
		parallel = parallel && c.parallel
	}
	for _, c := range calls {
		if err := c.start(); err != nil {
			return nil, err
		}
	}
	keepErrors := a[1] != nil && truth(a[1])
	return st.coroutine("gather", parallel, func() (*value, error) {
		results, errs := make([]*value, len(calls)), make([]error, len(calls))
		var wg sync.WaitGroup
		slots := make(chan struct{}, limit)
		for i, c := range calls {
			if c.parallel {
				wg.Add(1)
				go func() {
					defer wg.Done()
					slots <- struct{}{}
					defer func() { <-slots }()
					results[i], errs[i] = c.run()
				}()
			}
		}
		// Functions of the script share its variables, so they run one by one here.
		for i, c := range calls {
			if !c.parallel {
				results[i], errs[i] = c.run()
			}
		}
		wg.Wait()
		for i, err := range errs {
			if err == nil {
				continue
			}
			if !keepErrors {
				return nil, err
			}
			exc, ok := err.(*pyExc)
			if !ok {
				exc = py("RuntimeError", "%s", err.Error())
			}
			results[i] = &value{k: vExc, x: exc}
		}
		return listVal(results), nil
	}), nil
}

// localMem stands in when no server is there.
func localMem() func(op, key, rawJSON string) (string, bool, error) {
	kept := map[string]string{}
	return func(op, key, rawJSON string) (string, bool, error) {
		raw, ok := kept[key]
		switch op {
		case "set":
			kept[key] = rawJSON
		case "delete":
			delete(kept, key)
		case "clear":
			raw = strconv.Itoa(len(kept))
			clear(kept)
		case "keys":
			names := make([]string, 0, len(kept))
			for k := range kept {
				names = append(names, k)
			}
			sort.Strings(names)
			b, _ := json.Marshal(names)
			raw = string(b)
		}
		return raw, ok, nil
	}
}

func memModule(mem func(op, key, rawJSON string) (string, bool, error)) *value {
	if mem == nil {
		mem = localMem()
	}
	op := func(name, sig string, f func(a []*value, raw string, found bool) (*value, error)) *value {
		return fn(name, sig, func(a []*value) (*value, error) {
			key, item := "", ""
			var err error
			if len(a) > 0 {
				if key, err = wantStr(a[0], "the key of mem."+name+"()"); err != nil {
					return nil, err
				}
			}
			if name == "set" {
				if item, err = dumpJSON(a[1]); err != nil {
					return nil, err
				}
			}
			raw, found, err := mem(name, key, item)
			if err != nil {
				return nil, py("RuntimeError", "%s", err.Error())
			}
			return f(a, raw, found)
		})
	}
	isFound := func(_ []*value, _ string, found bool) (*value, error) { return boolVal(found), nil }
	asJSON := func(_ []*value, raw string, _ bool) (*value, error) { return loadJSON(raw) }
	return moduleVal("mem",
		op("set", "key, value", func([]*value, string, bool) (*value, error) { return none, nil }),
		op("get", "key, default=", func(a []*value, raw string, found bool) (*value, error) {
			if !found {
				return orNone(a[1]), nil
			}
			return loadJSON(raw)
		}),
		op("has", "key", isFound),
		op("delete", "key", isFound),
		op("keys", "", asJSON),
		op("clear", "", asJSON),
	)
}

func toolsModule(st *state) *value {
	var tools []*value
	for _, name := range []string{
		"read_file", "write_file", "edit_file", "run_command", "check", "manage_task", "list_dir",
		"grep_search", "find_by_name", "code_outline", "git_history", "manage_plan", "role",
		"session_memory", // It was removed, and the server answers with the new way.
	} {
		// The arguments are one dict, or names as in read_file(Path="/a"): models write both.
		tools = append(tools, fn(name, "arguments=, /, **names", func(a []*value) (*value, error) {
			switch {
			case a[0] == nil:
				a[0] = a[1]
			case a[1].table().len() > 0:
				return nil, py("TypeError", "tools.%s() takes one dict or names, not both", name)
			}
			if a[0].k != vDict {
				return nil, py("TypeError", "tool arguments must be a dict, like tools.%s({...}), not %s", name, typeName(a[0]))
			}
			// Take the arguments now: the script may change the dict before the call runs.
			if _, err := dumpJSON(a[0]); err != nil {
				return nil, err
			}
			args := goMap(a[0])
			return st.coroutine("tools."+name, true, func() (*value, error) {
				if st.call == nil {
					return nil, py("RuntimeError", "no tool host")
				}
				got, err := st.call(name, args)
				if err != nil {
					return nil, err
				}
				return fromGo(got), nil
			}), nil
		}))
	}
	return moduleVal("tools", tools...)
}
