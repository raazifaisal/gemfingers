package codemode

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// iterate starts a loop over v. Lists, dicts, and sets are read while the loop
// runs, so changes show as they do in Python.
func iterate(v *value) (iterator, error) {
	switch v.k {
	case vList, vTuple:
		i := 0
		return func() (*value, error) {
			if i >= len(v.list) {
				i = math.MaxInt // a finished iterator stays finished
				return nil, nil
			}
			i++
			return v.list[i-1], nil
		}, nil
	case vStr:
		rest := v.s
		return func() (*value, error) {
			for _, r := range rest {
				c := charVal(r)
				rest = rest[len(c.s):]
				return c, nil
			}
			return nil, nil
		}, nil
	case vDict, vSet:
		return iterView(viewObj{"keys", v.table()}), nil
	case vView:
		return iterView(v.x.(viewObj)), nil
	case vRange:
		r := v.x.(rangeObj)
		i, n := int64(0), rangeLen(r)
		return func() (*value, error) {
			if i >= n {
				return nil, nil
			}
			i++
			return intVal(r.start + (i-1)*r.step), nil
		}, nil
	case vIter:
		return v.x.(iterator), nil
	}
	return nil, py("TypeError", "'%s' object is not iterable", typeName(v))
}

func iterView(view viewObj) iterator {
	next := view.t.each()
	return func() (*value, error) {
		r, err := next()
		if r == nil {
			return nil, err
		}
		switch view.kind {
		case "keys":
			return r.k, nil
		case "values":
			return r.v, nil
		}
		return tupleVal([]*value{r.k, r.v}), nil
	}
}

// collect returns the items in a slice that belongs to the caller.
func collect(v *value) ([]*value, error) {
	size := 0
	switch v.k {
	case vList, vTuple:
		return slices.Clone(v.list), nil
	case vStr:
		size = len(v.s)
	case vRange:
		size = int(min(rangeLen(v.x.(rangeObj)), math.MaxInt32))
		if err := room(size, 80); err != nil {
			return nil, err
		}
	}
	next, err := iterate(v)
	if err != nil {
		return nil, err
	}
	out := make([]*value, 0, size)
	for {
		item, err := next()
		if item == nil {
			return out, err
		}
		out = append(out, item)
	}
}

func rangeLen(r rangeObj) int64 { return int64(rangeItems(r)) }

func rangeItems(r rangeObj) uint64 {
	lo, hi, step := r.start, r.stop, uint64(r.step)
	if r.step < 0 {
		lo, hi, step = hi, lo, -step
	}
	if lo >= hi {
		return 0
	}
	return (uint64(hi)-uint64(lo)-1)/step + 1
}

func contains(box, item *value) (bool, error) {
	switch box.k {
	case vStr:
		if item.k != vStr {
			return false, py("TypeError", "'in <string>' requires string as left operand, not %s", typeName(item))
		}
		return strings.Contains(box.s, item.s), nil
	case vDict, vSet:
		r, err := box.table().get(item)
		return r != nil, err
	case vView:
		if view := box.x.(viewObj); view.kind == "keys" {
			r, err := view.t.get(item)
			return r != nil, err
		}
	case vRange:
		if item.k == vFloat {
			whole, err := floatToInt(item.f)
			if err != nil || float64(whole.i) != item.f {
				return false, nil
			}
			item = whole
		}
		if !isInt(item) || item.x != nil {
			return false, nil
		}
		r := box.x.(rangeObj)
		if r.step < 0 {
			r = rangeObj{-r.start, -r.stop, -r.step}
			item = intVal(-item.i)
		}
		return item.i >= r.start && item.i < r.stop && (uint64(item.i)-uint64(r.start))%uint64(r.step) == 0, nil
	}
	next, err := iterate(box)
	if err != nil {
		return false, py("TypeError", "argument of type '%s' is not iterable", typeName(box))
	}
	for {
		got, err := next()
		if got == nil {
			return false, err
		}
		if ok, err := same(got, item, 0); ok || err != nil {
			return ok, err
		}
	}
}

// seqOp is a binary operator on something other than two numbers. It returns
// nil, nil when the types do not go together.
func seqOp(op string, l, r *value) (*value, error) {
	switch {
	case op == "%" && l.k == vStr:
		s, err := percentFormat(l.s, r)
		return strVal(s), err
	case op == "+" && l.k == r.k && l.k == vStr:
		if err := room(len(l.s)+len(r.s), 1); err != nil {
			return nil, err
		}
		return strVal(l.s + r.s), nil
	case op == "+" && l.k == r.k && (l.k == vList || l.k == vTuple):
		if err := room(len(l.list)+len(r.list), 8); err != nil {
			return nil, err
		}
		return &value{k: l.k, list: slices.Concat(l.list, r.list)}, nil
	case op == "*" && isInt(l):
		return repeat(r, l)
	case op == "*" && isInt(r):
		return repeat(l, r)
	case op == "|" && l.k == vDict && r.k == vDict:
		out := l.table().copy()
		return dictVal(out), update(out, r)
	case (isSet(l) || l.k == vView) && (isSet(r) || r.k == vView) && strings.Contains("|&-^", op):
		a, b, err := setPair(l, r)
		if err != nil {
			return nil, err
		}
		out := combine(op, a, b)
		out.frozen = l.k == vSet && l.table().frozen
		return setVal(out), nil
	}
	return nil, nil
}

func repeat(seq, times *value) (*value, error) {
	if seq.k != vStr && seq.k != vList && seq.k != vTuple {
		return nil, nil
	}
	n, err := clampInt(times, 0)
	if err != nil {
		return nil, err
	}
	n = max(n, 0)
	if seq.k == vStr {
		if seq.s == "" {
			return seq, nil
		}
		if err := room(n, len(seq.s)); err != nil {
			return nil, err
		}
		return strVal(strings.Repeat(seq.s, n)), nil
	}
	if len(seq.list) == 0 {
		n = 0
	}
	if err := room(n, 8*len(seq.list)); err != nil {
		return nil, err
	}
	return &value{k: seq.k, list: slices.Repeat(seq.list, n)}, nil
}

// index finds the place of an item in a sequence of n items.
func index(v, key *value, n int) (int, error) {
	if !isInt(key) {
		return 0, py("TypeError", "%s indices must be integers or slices, not %s", typeName(v), typeName(key))
	}
	i, err := clampInt(key, 0)
	if err != nil {
		return 0, err
	}
	if i < 0 {
		i += n
	}
	if i < 0 || i >= n {
		return 0, py("IndexError", "%s index out of range", typeName(v))
	}
	return i, nil
}

func getItem(v, key *value) (*value, error) {
	switch v.k {
	case vStr:
		t := textOf(v)
		if key.k == vSlice {
			start, step, n, err := sliceOf(key, t.len())
			if err != nil {
				return nil, err
			}
			if step == 1 {
				return strVal(t.slice(start, start+n)), nil
			}
			var b strings.Builder
			for i := range n {
				b.WriteRune(t.at(start + i*step))
			}
			return strVal(b.String()), nil
		}
		i, err := index(v, key, t.len())
		if err != nil {
			return nil, err
		}
		return charVal(t.at(i)), nil
	case vList, vTuple:
		if key.k == vSlice {
			start, step, n, err := sliceOf(key, len(v.list))
			if err != nil {
				return nil, err
			}
			items := make([]*value, n)
			for i := range items {
				items[i] = v.list[start+i*step]
			}
			return &value{k: v.k, list: items}, nil
		}
		i, err := index(v, key, len(v.list))
		if err != nil {
			return nil, err
		}
		return v.list[i], nil
	case vDict:
		r, err := v.table().get(key)
		if err != nil {
			return nil, err
		}
		if r == nil {
			return nil, keyError(key)
		}
		return r.v, nil
	case vRange:
		r := v.x.(rangeObj)
		if key.k == vSlice {
			return nil, py("TypeError", "a slice of a range is not supported in execute; use list(...) of it first")
		}
		i, err := index(v, key, int(min(rangeLen(r), math.MaxInt)))
		if err != nil {
			return nil, err
		}
		return intVal(r.start + int64(i)*r.step), nil
	case vMatch:
		m := v.x.(*match)
		g, err := m.index(key)
		if err != nil {
			return nil, err
		}
		return m.group(g, none), nil
	}
	return nil, py("TypeError", "'%s' object is not subscriptable", typeName(v))
}

func setItem(v, key, item *value) error {
	switch {
	case v.k == vDict:
		return v.table().set(key, item)
	case v.k == vList && key.k == vSlice:
		return setSlice(v, key, item)
	case v.k == vList:
		i, err := index(v, key, len(v.list))
		if err != nil {
			return err
		}
		v.list[i] = item
		return nil
	}
	return py("TypeError", "'%s' object does not support item assignment", typeName(v))
}

func extend(list, more *value) error {
	items, err := collect(more)
	if err != nil {
		return err
	}
	if err := room(len(list.list)+len(items), 8); err != nil {
		return err
	}
	list.list = append(list.list, items...)
	return nil
}

func setSlice(v, key, item *value) error {
	items, err := collect(item)
	if err != nil {
		return err
	}
	if err := room(len(v.list)+len(items), 8); err != nil {
		return err
	}
	start, step, n, err := sliceOf(key, len(v.list))
	if err != nil {
		return err
	}
	if step == 1 {
		v.list = slices.Replace(v.list, start, start+n, items...)
		return nil
	}
	if len(items) != n {
		return py("ValueError", "attempt to assign sequence of size %d to extended slice of size %d", len(items), n)
	}
	for i, it := range items {
		v.list[start+i*step] = it
	}
	return nil
}

// sliceOf returns the first index, the step, and the number of items.
func sliceOf(key *value, size int) (start, step, n int, err error) {
	s := key.x.(sliceObj)
	if step, err = clampInt(s.step, 1); err != nil {
		return 0, 0, 0, err
	}
	if step == 0 {
		return 0, 0, 0, py("ValueError", "slice step cannot be zero")
	}
	// lo and hi are the limits for a bound: 0..size, or -1..size-1 backwards.
	lo, hi, first, last := 0, size, 0, size
	if step < 0 {
		lo, hi, first, last = -1, size-1, size-1, -1
	}
	bound := func(v *value, def int) (int, error) {
		if v == nil || v.k == vNone {
			return def, nil
		}
		i, err := clampInt(v, def)
		if i < 0 {
			i += size
		}
		return min(max(i, lo), hi), err
	}
	if start, err = bound(s.start, first); err != nil {
		return 0, 0, 0, err
	}
	stop, err := bound(s.stop, last)
	if err != nil {
		return 0, 0, 0, err
	}
	distance := stop - start
	by := uint64(step)
	if step < 0 {
		distance, by = -distance, -by
	}
	if distance > 0 {
		n = int((uint64(distance)-1)/by) + 1
	}
	if n <= 1 && step != 1 {
		step = 2 // a huge step must not overflow in start+i*step, and 1 means a plain slice
	}
	return start, step, n, nil
}

func isSet(v *value) bool {
	return v.k == vSet || (v.k == vView && v.x.(viewObj).kind != "values")
}

// setPair returns the tables of two sets or views.
func setPair(a, b *value) (*table, *table, error) {
	x, err := toSet(a)
	if err != nil {
		return nil, nil, err
	}
	y, err := toSet(b)
	return x, y, err
}

// toSet returns the items as a table. It may be the table of v itself.
func toSet(v *value) (*table, error) {
	switch {
	case v.k == vSet || v.k == vDict:
		return v.table(), nil
	case v.k == vView && v.x.(viewObj).kind == "keys":
		return v.x.(viewObj).t, nil
	}
	out := &table{}
	next, err := iterate(v)
	if err != nil {
		return nil, err
	}
	for {
		item, err := next()
		if item == nil {
			return out, err
		}
		if err := out.set(item, nil); err != nil {
			return nil, err
		}
	}
}

func subset(a, b *table) bool {
	for _, r := range a.rows {
		if r.k != nil && b.find(r.key) < 0 {
			return false
		}
	}
	return true
}

// combine makes a new set from two.
func combine(op string, a, b *table) *table {
	out := &table{}
	add := func(from *table, keep func(r row) bool) {
		for _, r := range from.rows {
			if r.k != nil && keep(r) {
				_ = out.set(r.k, nil) // it was hashed before
			}
		}
	}
	inA := func(r row) bool { return a.find(r.key) >= 0 }
	inB := func(r row) bool { return b.find(r.key) >= 0 }
	switch op {
	case "|":
		add(a, func(row) bool { return true })
		add(b, func(row) bool { return true })
	case "&":
		add(a, inB)
	case "-":
		add(a, func(r row) bool { return !inB(r) })
	case "^":
		add(a, func(r row) bool { return !inB(r) })
		add(b, func(r row) bool { return !inA(r) })
	}
	return out
}

// update is dict.update with a dict or with pairs.
func update(t *table, from *value) error {
	if from.k == vDict {
		for _, r := range slices.Clone(from.table().rows) {
			if r.k != nil {
				if err := t.set(r.k, r.v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	next, err := iterate(from)
	if err != nil {
		return err
	}
	for i := 0; ; i++ {
		item, err := next()
		if item == nil {
			return err
		}
		pair, err := collect(item)
		if err != nil {
			return py("TypeError", "cannot convert dictionary update sequence element #%d to a sequence", i)
		}
		if len(pair) != 2 {
			return py("ValueError", "dictionary update sequence element #%d has length %d; 2 is required", i, len(pair))
		}
		if err := t.set(pair[0], pair[1]); err != nil {
			return err
		}
	}
}

func sorted(items []*value, key, reverse *value) error {
	keys, err := keysOf(items, key)
	if err != nil {
		return err
	}
	order := make([]int, len(items))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := keys[order[i]], keys[order[j]]
		if reverse != nil && truth(reverse) {
			a, b = b, a
		}
		less, failed := ordered("<", a, b, 0)
		if failed != nil && err == nil {
			err = failed
		}
		return less
	})
	if err != nil {
		return err
	}
	old := slices.Clone(items)
	for i, at := range order {
		items[i] = old[at]
	}
	return nil
}

func keysOf(items []*value, key *value) ([]*value, error) {
	if key == nil || key.k == vNone {
		return items, nil
	}
	keys := make([]*value, len(items))
	for i, item := range items {
		var err error
		if keys[i], err = callVal(key, []*value{item}, nil); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

var listMethods, tupleMethods, dictMethods, setMethods map[string]method

func init() {
	find := meth("value, start=, stop=, /", func(v *value, a []*value) (*value, error) {
		i, j, err := bounds(len(v.list), a[1], a[2])
		if err != nil {
			return nil, err
		}
		for ; i < min(j, len(v.list)); i++ {
			ok, err := same(v.list[i], a[0], 0)
			if err != nil {
				return nil, err
			}
			if ok {
				return intVal(int64(i)), nil
			}
		}
		text, err := repr(a[0])
		if err != nil {
			return nil, err
		}
		return nil, py("ValueError", "%s is not in the %s", text, typeName(v))
	})
	count := meth("value, /", func(v *value, a []*value) (*value, error) {
		n := int64(0)
		for _, item := range v.list {
			ok, err := same(item, a[0], 0)
			if err != nil {
				return nil, err
			}
			if ok {
				n++
			}
		}
		return intVal(n), nil
	})
	tupleMethods = map[string]method{"index": find, "count": count}
	listMethods = map[string]method{
		"index": find,
		"count": count,
		"append": meth("object, /", func(v *value, a []*value) (*value, error) {
			v.list = append(v.list, a[0])
			return none, nil
		}),
		"extend": meth("iterable, /", func(v *value, a []*value) (*value, error) {
			return none, extend(v, a[0])
		}),
		"insert": meth("index, object, /", func(v *value, a []*value) (*value, error) {
			i, _, err := bounds(len(v.list), a[0], nil)
			if err != nil {
				return nil, err
			}
			v.list = slices.Insert(v.list, min(i, len(v.list)), a[1])
			return none, nil
		}),
		"pop": meth("index=, /", func(v *value, a []*value) (*value, error) {
			if len(v.list) == 0 {
				return nil, py("IndexError", "pop from empty list")
			}
			i := len(v.list) - 1
			if a[0] != nil {
				var err error
				if i, err = index(v, a[0], len(v.list)); err != nil {
					return nil, err
				}
			}
			item := v.list[i]
			v.list = slices.Delete(v.list, i, i+1)
			return item, nil
		}),
		"remove": meth("value, /", func(v *value, a []*value) (*value, error) {
			i, err := find.fn(v, []*value{a[0], nil, nil})
			if err != nil {
				return nil, err
			}
			v.list = slices.Delete(v.list, int(i.i), int(i.i)+1)
			return none, nil
		}),
		"clear": meth("", func(v *value, _ []*value) (*value, error) {
			v.list = nil
			return none, nil
		}),
		"copy": meth("", func(v *value, _ []*value) (*value, error) { return listVal(slices.Clone(v.list)), nil }),
		"reverse": meth("", func(v *value, _ []*value) (*value, error) {
			slices.Reverse(v.list)
			return none, nil
		}),
		"sort": meth("*, key=, reverse=", func(v *value, a []*value) (*value, error) {
			items := slices.Clone(v.list) // the key function may look at the list
			err := sorted(items, a[0], a[1])
			if err == nil {
				v.list = items
			}
			return none, err
		}),
	}

	view := func(kind string) method {
		return meth("", func(v *value, _ []*value) (*value, error) {
			return &value{k: vView, x: viewObj{kind, v.table()}}, nil
		})
	}
	clearTable := meth("", func(v *value, _ []*value) (*value, error) {
		v.table().clear()
		return none, nil
	})
	dictMethods = map[string]method{
		"keys":   view("keys"),
		"values": view("values"),
		"items":  view("items"),
		"clear":  clearTable,
		"copy":   meth("", func(v *value, _ []*value) (*value, error) { return dictVal(v.table().copy()), nil }),
		"get": meth("key, default=, /", func(v *value, a []*value) (*value, error) {
			r, err := v.table().get(a[0])
			if r == nil {
				return orNone(a[1]), err
			}
			return r.v, nil
		}),
		"setdefault": meth("key, default=, /", func(v *value, a []*value) (*value, error) {
			r, err := v.table().get(a[0])
			if err != nil {
				return nil, err
			}
			if r != nil {
				return r.v, nil
			}
			return orNone(a[1]), v.table().set(a[0], orNone(a[1]))
		}),
		"pop": meth("key, default=, /", func(v *value, a []*value) (*value, error) {
			r, err := v.table().del(a[0])
			switch {
			case err != nil:
				return nil, err
			case r != nil:
				return r.v, nil
			case a[1] != nil:
				return a[1], nil
			}
			return nil, keyError(a[0])
		}),
		"popitem": meth("", func(v *value, _ []*value) (*value, error) {
			rows := v.table().rows
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i].k != nil {
					r, err := v.table().del(rows[i].k)
					if err != nil {
						return nil, err
					}
					return tupleVal([]*value{r.k, r.v}), nil
				}
			}
			return nil, keyError(strVal("popitem(): dictionary is empty"))
		}),
		"update": meth("*args, **kwargs", func(v *value, a []*value) (*value, error) {
			return none, dictFill(v.table(), "update", a)
		}),
	}

	// each applies an operator to the set and every argument in turn.
	each := func(op string, change bool) method {
		return meth("*others", func(v *value, a []*value) (*value, error) {
			out := v.table()
			if !change {
				out = out.copy()
			}
			for _, other := range a[0].list {
				t, err := toSet(other)
				if err != nil {
					return nil, err
				}
				next := combine(op, out, t)
				next.packed = out.packed + 1
				*out = *next
			}
			if change {
				return none, nil
			}
			out.frozen = v.table().frozen
			return setVal(out), nil
		})
	}
	relation := func(f func(a, b *table) bool) method {
		return meth("other, /", func(v *value, a []*value) (*value, error) {
			t, err := toSet(a[0])
			if err != nil {
				return nil, err
			}
			return boolVal(f(v.table(), t)), nil
		})
	}
	drop := func(must bool) method {
		return meth("element, /", func(v *value, a []*value) (*value, error) {
			r, err := v.table().del(a[0])
			if err == nil && r == nil && must {
				err = keyError(a[0])
			}
			return none, err
		})
	}
	setMethods = map[string]method{
		"add": meth("element, /", func(v *value, a []*value) (*value, error) {
			if r, err := v.table().get(a[0]); r != nil || err != nil {
				return none, err
			}
			return none, v.table().set(a[0], nil)
		}),
		"remove":  drop(true),
		"discard": drop(false),
		"clear":   clearTable,
		"pop": meth("", func(v *value, _ []*value) (*value, error) {
			for _, r := range v.table().rows {
				if r.k != nil {
					_, err := v.table().del(r.k)
					return r.k, err
				}
			}
			return nil, keyError(strVal("pop from an empty set"))
		}),
		"update":               each("|", true),
		"intersection_update":  each("&", true),
		"difference_update":    each("-", true),
		"union":                each("|", false),
		"intersection":         each("&", false),
		"difference":           each("-", false),
		"symmetric_difference": each("^", false),
		"issubset":             relation(subset),
		"issuperset":           relation(func(a, b *table) bool { return subset(b, a) }),
		"isdisjoint":           relation(func(a, b *table) bool { return combine("&", a, b).len() == 0 }),
		"copy": meth("", func(v *value, _ []*value) (*value, error) {
			out := v.table().copy()
			out.frozen = v.table().frozen
			return setVal(out), nil
		}),
	}
}

// changesSet lists the methods that a frozenset does not have.
var changesSet = []string{"add", "remove", "discard", "clear", "pop", "update", "intersection_update", "difference_update"}

// dictFill adds the arguments of dict() and dict.update(), *args and **kwargs.
func dictFill(t *table, name string, a []*value) error {
	if len(a[0].list) > 1 {
		return py("TypeError", "%s expected at most 1 argument, got %d", name, len(a[0].list))
	}
	for _, from := range append(a[0].list, a[1]) {
		if err := update(t, from); err != nil {
			return err
		}
	}
	return nil
}

// getAttr looks up a method, or a name in a module.
func getAttr(v *value, name string) (*value, error) {
	if strings.HasPrefix(name, "_") {
		return nil, py("AttributeError", "access to private attribute '%s' is not allowed in execute", name)
	}
	methods := map[string]method(nil)
	switch v.k {
	case vStr:
		methods = strMethods
	case vList:
		methods = listMethods
	case vTuple:
		methods = tupleMethods
	case vDict:
		methods = dictMethods
	case vSet:
		if !v.table().frozen || !slices.Contains(changesSet, name) {
			methods = setMethods
		}
	case vPat:
		methods = patMethods
		re := v.x.(*regex)
		switch name {
		case "pattern":
			return strVal(re.src), nil
		case "flags":
			return intVal(int64(re.flags)), nil
		case "groups":
			return intVal(int64(re.groups)), nil
		}
	case vMatch:
		methods = matchMethods
		if name == "string" {
			return strVal(v.x.(*match).text.s), nil
		}
	case vExc:
		if name == "args" {
			return tupleVal(v.x.(*pyExc).args), nil
		}
	case vModule:
		m := v.x.(*module)
		if a := m.attrs[name]; a != nil {
			return a, nil
		}
		names := make([]string, 0, len(m.attrs))
		for n := range m.attrs {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, py("AttributeError", "module '%s' has no attribute '%s'; it has %s", m.name, name, strings.Join(names, ", "))
	case vBuiltin:
		if m, ok := typeMethod(v.x.(*builtin).typ, name); ok {
			return m, nil
		}
	}
	m, ok := methods[name]
	if !ok {
		return nil, py("AttributeError", "'%s' object has no attribute '%s'", typeName(v), name)
	}
	return &value{k: vBuiltin, x: &builtin{name: name, sig: m.sig, fn: func(a []*value) (*value, error) { return m.fn(v, a) }}}, nil
}

// typeMethod is for str.lower, used as a function, and dict.fromkeys.
func typeMethod(typ, name string) (*value, bool) {
	if typ == "dict" && name == "fromkeys" {
		return fn(name, "iterable, value=, /", func(a []*value) (*value, error) {
			keys, err := collect(a[0])
			if err != nil {
				return nil, err
			}
			out := &table{}
			for _, k := range keys {
				if err := out.set(k, orNone(a[1])); err != nil {
					return nil, err
				}
			}
			return dictVal(out), nil
		}), true
	}
	m, ok := map[string]map[string]method{
		"str": strMethods, "list": listMethods, "tuple": tupleMethods, "dict": dictMethods, "set": setMethods,
	}[typ][name]
	if !ok {
		return nil, false
	}
	return fn(typ+"."+name, "self, *args, **kwargs", func(a []*value) (*value, error) {
		if typeName(a[0]) != typ {
			return nil, py("TypeError", "%s.%s() needs a %s, not %s", typ, name, typ, typeName(a[0]))
		}
		var kw []kwval
		for _, r := range a[2].table().rows {
			kw = append(kw, kwval{r.k.s, r.v})
		}
		args, err := m.sig.bind(name, a[1].list, kw)
		if err != nil {
			return nil, err
		}
		return m.fn(a[0], args)
	}), true
}
