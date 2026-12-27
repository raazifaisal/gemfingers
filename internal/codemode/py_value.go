package codemode

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type vkind int

const (
	vNone vkind = iota
	vBool
	vInt
	vFloat
	vStr
	vList
	vTuple
	vDict
	vSet
	vView
	vRange
	vSlice
	vIter
	vFunc
	vBuiltin
	vCoro
	vExc
	vModule
	vPat
	vMatch
)

// value is one Python object. The common kinds keep their data in i, f, s, and
// list. The other kinds keep theirs in x, which keeps a value small.
type value struct {
	k    vkind
	i    int64    // vInt, vBool; vStr: 1 + number of characters, once counted
	f    float64  // vFloat
	s    string   // vStr; vIter: name of its type
	list []*value // vList, vTuple
	x    any      // vInt beyond int64: *big.Int; vStr with wide characters: []rune
}

type (
	rangeObj struct{ start, stop, step int64 }
	sliceObj struct{ start, stop, step *value }
	viewObj  struct {
		kind string // keys, values, items
		t    *table
	}
	// iterator returns nil, nil after the last item.
	iterator func() (*value, error)
	userFunc struct {
		name     string
		sig      *signature
		defaults []*value
		scope    *scope
		body     []stmt
		result   expr // lambda
		env      *env
		async    bool
	}
	builtin struct {
		name string
		sig  *signature
		fn   func(a []*value) (*value, error)
		typ  string // set when it is a type, like int or ValueError
	}
	coroutine struct {
		name     string
		run      func() (*value, error)
		parallel bool // touches no script state, so gather may run it in a goroutine
		started  bool
	}
	module struct {
		name  string
		attrs map[string]*value
	}
)

var (
	none      = &value{k: vNone}
	vTrue     = &value{k: vBool, i: 1}
	vFalse    = &value{k: vBool}
	smallInts [1025]value
	asciiChar [utf8.RuneSelf]value
)

func init() {
	for i := range smallInts {
		smallInts[i] = value{k: vInt, i: int64(i) - 1}
	}
	for i := range asciiChar {
		asciiChar[i] = value{k: vStr, i: 2, s: string(rune(i))}
	}
}

func boolVal(b bool) *value {
	if b {
		return vTrue
	}
	return vFalse
}

func intVal(n int64) *value {
	if n >= -1 && n < int64(len(smallInts))-1 {
		return &smallInts[n+1]
	}
	return &value{k: vInt, i: n}
}

func floatVal(f float64) *value      { return &value{k: vFloat, f: f} }
func strVal(s string) *value         { return &value{k: vStr, s: s} }
func listVal(items []*value) *value  { return &value{k: vList, list: items} }
func tupleVal(items []*value) *value { return &value{k: vTuple, list: items} }
func dictVal(t *table) *value        { return &value{k: vDict, x: t} }
func setVal(t *table) *value         { return &value{k: vSet, x: t} }

func iterVal(typ string, next iterator) *value { return &value{k: vIter, s: typ, x: next} }

func charVal(r rune) *value {
	if r < utf8.RuneSelf {
		return &asciiChar[r]
	}
	return strVal(string(r))
}

func (v *value) table() *table { return v.x.(*table) }

// text gives the characters of a string by index.
type text struct {
	s     string
	runes []rune // nil when every character is one byte
}

func strLen(v *value) int {
	if v.i == 0 {
		v.i = int64(utf8.RuneCountInString(v.s)) + 1
	}
	return int(v.i - 1)
}

func textOf(v *value) text {
	if strLen(v) == len(v.s) {
		return text{s: v.s}
	}
	if v.x == nil {
		v.x = []rune(v.s)
	}
	return text{v.s, v.x.([]rune)}
}

func (t text) len() int {
	if t.runes == nil {
		return len(t.s)
	}
	return len(t.runes)
}

func (t text) at(i int) rune {
	if t.runes == nil {
		return rune(t.s[i])
	}
	return t.runes[i]
}

func (t text) slice(i, j int) string {
	if t.runes == nil {
		return t.s[i:j]
	}
	return string(t.runes[i:j])
}

// table is a dict, or a set when the values are nil. It keeps insertion order.
type table struct {
	rows   []row
	index  map[hashKey]int // nil while the table is short
	dead   int             // deleted rows, which have no k
	packed int             // how often deleted rows were dropped
	frozen bool            // frozenset
}

type row struct {
	key  hashKey
	k, v *value
}

const shortTable = 8

func (t *table) len() int { return len(t.rows) - t.dead }

func (t *table) find(key hashKey) int {
	if t.index != nil {
		if i, ok := t.index[key]; ok {
			return i
		}
		return -1
	}
	for i := range t.rows {
		if t.rows[i].k != nil && t.rows[i].key == key {
			return i
		}
	}
	return -1
}

func (t *table) get(k *value) (*row, error) {
	key, err := hashOf(k, 0)
	if err != nil {
		return nil, err
	}
	if i := t.find(key); i >= 0 {
		return &t.rows[i], nil
	}
	return nil, nil
}

func (t *table) set(k, v *value) error {
	key, err := hashOf(k, 0)
	if err != nil {
		return err
	}
	if i := t.find(key); i >= 0 {
		t.rows[i].v = v
		return nil
	}
	t.rows = append(t.rows, row{key, k, v})
	if t.index != nil {
		t.index[key] = len(t.rows) - 1
	} else if len(t.rows) > shortTable {
		t.pack()
	}
	return nil
}

func (t *table) del(k *value) (*row, error) {
	r, err := t.get(k)
	if r == nil {
		return nil, err
	}
	old := *r
	*r = row{}
	delete(t.index, old.key)
	t.dead++
	if t.dead > shortTable && t.dead > len(t.rows)/2 {
		t.pack()
	}
	return &old, nil
}

// pack drops deleted rows and builds the index.
func (t *table) pack() {
	rows := make([]row, 0, t.len()+shortTable)
	t.index = make(map[hashKey]int, t.len())
	for _, r := range t.rows {
		if r.k != nil {
			t.index[r.key] = len(rows)
			rows = append(rows, r)
		}
	}
	t.rows, t.dead = rows, 0
	t.packed++
}

func (t *table) clear() { *t = table{packed: t.packed + 1, frozen: t.frozen} }

func (t *table) copy() *table {
	out := &table{}
	for _, r := range t.rows {
		if r.k != nil {
			out.rows = append(out.rows, r)
		}
	}
	if len(out.rows) > shortTable {
		out.pack()
	}
	return out
}

// each walks the rows. Like Python, it stops with an error when the script adds
// or removes entries meanwhile.
func (t *table) each() func() (*row, error) {
	i, size, packed := 0, t.len(), t.packed
	return func() (*row, error) {
		if t.len() != size || t.packed != packed {
			return nil, py("RuntimeError", "the dict or set changed size during iteration; loop over list(...) of it instead")
		}
		for i < len(t.rows) {
			i++
			if r := &t.rows[i-1]; r.k != nil {
				return r, nil
			}
		}
		return nil, nil
	}
}

// hashKey is equal for two values exactly when Python calls them the same key.
type hashKey struct {
	kind byte
	n    int64
	s    string
	p    *value // objects that are only equal to themselves
}

func hashOf(v *value, depth int) (hashKey, error) {
	if err := tooDeep(depth); err != nil {
		return hashKey{}, err
	}
	switch v.k {
	case vNone:
		return hashKey{kind: 'n'}, nil
	case vStr:
		return hashKey{kind: 's', s: v.s}, nil
	case vInt, vBool:
		if b, ok := v.x.(*big.Int); ok {
			return hashKey{kind: 'b', n: int64(b.Sign()), s: string(b.Bytes())}, nil
		}
		return hashKey{kind: 'i', n: v.i}, nil
	case vFloat:
		if v.f == math.Trunc(v.f) && !math.IsInf(v.f, 0) {
			n, err := floatToInt(v.f)
			if err != nil {
				return hashKey{}, err
			}
			return hashOf(n, depth)
		}
		if math.IsNaN(v.f) {
			return hashKey{kind: 'p', p: v}, nil
		}
		return hashKey{kind: 'f', n: int64(math.Float64bits(v.f))}, nil
	case vRange:
		r := v.x.(rangeObj)
		switch rangeLen(r) { // ranges with the same items are equal
		case 0:
			r = rangeObj{}
		case 1:
			r = rangeObj{start: r.start}
		}
		return hashKey{kind: 'r', s: fmt.Sprint(rangeLen(v.x.(rangeObj)), r.start, r.step)}, nil
	case vTuple:
		var b strings.Builder
		for _, item := range v.list {
			key, err := hashOf(item, depth+1)
			if err != nil {
				return hashKey{}, err
			}
			b.WriteString(key.encode())
		}
		return hashKey{kind: 't', s: b.String()}, nil
	case vSet:
		if t := v.table(); t.frozen {
			var parts []string
			for _, r := range t.rows {
				if r.k != nil {
					parts = append(parts, r.key.encode())
				}
			}
			sort.Strings(parts)
			return hashKey{kind: 'z', s: strings.Join(parts, "")}, nil
		}
	case vList, vDict, vView, vSlice:
	default:
		return hashKey{kind: 'p', p: v}, nil
	}
	return hashKey{}, py("TypeError", "unhashable type: '%s'", typeName(v))
}

func (k hashKey) encode() string {
	return fmt.Sprintf("%c%d,%p,%d:%s", k.kind, k.n, k.p, len(k.s), k.s)
}

func truth(v *value) bool {
	switch v.k {
	case vNone:
		return false
	case vBool, vInt:
		return v.i != 0 || v.x != nil
	case vFloat:
		return v.f != 0
	case vStr:
		return v.s != ""
	case vList, vTuple:
		return len(v.list) > 0
	case vDict, vSet:
		return v.table().len() > 0
	case vView:
		return v.x.(viewObj).t.len() > 0
	case vRange:
		return rangeLen(v.x.(rangeObj)) > 0
	default:
		return true
	}
}

var kindNames = [...]string{
	vNone: "NoneType", vBool: "bool", vInt: "int", vFloat: "float", vStr: "str", vList: "list", vTuple: "tuple",
	vDict: "dict", vRange: "range", vSlice: "slice", vFunc: "function", vCoro: "coroutine", vModule: "module",
	vPat: "re.Pattern", vMatch: "re.Match",
}

func typeName(v *value) string {
	switch v.k {
	case vSet:
		if v.table().frozen {
			return "frozenset"
		}
		return "set"
	case vView:
		return "dict_" + v.x.(viewObj).kind
	case vIter:
		return v.s
	case vExc:
		return v.x.(*pyExc).typ
	case vBuiltin:
		if v.x.(*builtin).typ != "" {
			return "type"
		}
		return "builtin_function_or_method"
	}
	return kindNames[v.k]
}

func str(v *value) (string, error) {
	switch v.k {
	case vStr:
		return v.s, nil
	case vExc:
		return v.x.(*pyExc).message(), nil
	}
	return repr(v)
}

func repr(v *value) (string, error) {
	w := &reprWriter{}
	err := w.write(v)
	return w.String(), err
}

type reprWriter struct {
	strings.Builder
	open  []*value // the containers around the current item
	ascii bool
}

func (w *reprWriter) write(v *value) error {
	switch v.k {
	case vNone:
		w.WriteString("None")
	case vBool:
		if v.i != 0 {
			w.WriteString("True")
		} else {
			w.WriteString("False")
		}
	case vInt:
		w.WriteString(intText(v, 10))
	case vFloat:
		w.WriteString(floatRepr(v.f))
	case vStr:
		w.WriteString(quotePy(v.s, w.ascii))
	case vList:
		return w.items(v, "[", "]", v.list)
	case vTuple:
		if len(v.list) == 1 {
			return w.items(v, "(", ",)", v.list)
		}
		return w.items(v, "(", ")", v.list)
	case vDict:
		return w.rows(v, v.table(), "{", "}")
	case vSet:
		t := v.table()
		switch {
		case t.len() == 0:
			w.WriteString(typeName(v) + "()")
		case t.frozen:
			return w.rows(v, t, "frozenset({", "})")
		default:
			return w.rows(v, t, "{", "}")
		}
	case vView:
		view := v.x.(viewObj)
		items, err := collect(v)
		if err != nil {
			return err
		}
		return w.items(v, "dict_"+view.kind+"([", "])", items)
	case vRange:
		r := v.x.(rangeObj)
		if r.step == 1 {
			fmt.Fprintf(w, "range(%d, %d)", r.start, r.stop)
		} else {
			fmt.Fprintf(w, "range(%d, %d, %d)", r.start, r.stop, r.step)
		}
	case vSlice:
		s := v.x.(sliceObj)
		return w.items(v, "slice(", ")", []*value{orNone(s.start), orNone(s.stop), orNone(s.step)})
	case vFunc:
		w.WriteString("<function " + v.x.(*userFunc).name + ">")
	case vBuiltin:
		b := v.x.(*builtin)
		if b.typ != "" {
			w.WriteString("<class '" + b.name + "'>")
		} else {
			w.WriteString("<built-in function " + b.name + ">")
		}
	case vExc:
		e := v.x.(*pyExc)
		return w.items(v, e.typ+"(", ")", e.args)
	case vModule:
		w.WriteString("<module '" + v.x.(*module).name + "'>")
	case vPat:
		w.WriteString("re.compile(" + quotePy(v.x.(*regex).src, false) + ")")
	case vMatch:
		m := v.x.(*match)
		fmt.Fprintf(w, "<re.Match object; span=(%d, %d), match=%s>", m.at[0], m.at[1], quotePy(m.text.slice(m.at[0], m.at[1]), false))
	default:
		w.WriteString("<" + typeName(v) + " object>")
	}
	return nil
}

// enter reports false for a container that is already being written, as in
// a = []; a.append(a).
func (w *reprWriter) enter(v *value) (bool, error) {
	for _, o := range w.open {
		if o == v {
			return false, nil
		}
	}
	w.open = append(w.open, v)
	return true, tooDeep(len(w.open))
}

func (w *reprWriter) items(v *value, start, end string, items []*value) error {
	ok, err := w.enter(v)
	if err != nil {
		return err
	}
	w.WriteString(start)
	if !ok {
		w.WriteString("...")
	} else {
		defer func() { w.open = w.open[:len(w.open)-1] }()
		for i, item := range items {
			if i > 0 {
				w.WriteString(", ")
			}
			if err := w.write(item); err != nil {
				return err
			}
		}
	}
	w.WriteString(end)
	return nil
}

func (w *reprWriter) rows(v *value, t *table, start, end string) error {
	ok, err := w.enter(v)
	if err != nil {
		return err
	}
	w.WriteString(start)
	if !ok {
		w.WriteString("...")
	} else {
		defer func() { w.open = w.open[:len(w.open)-1] }()
		sep := ""
		for _, r := range t.rows {
			if r.k == nil {
				continue
			}
			w.WriteString(sep)
			sep = ", "
			if err := w.write(r.k); err != nil {
				return err
			}
			if r.v != nil {
				w.WriteString(": ")
				if err := w.write(r.v); err != nil {
					return err
				}
			}
		}
	}
	w.WriteString(end)
	return nil
}

func orNone(v *value) *value {
	if v == nil {
		return none
	}
	return v
}

func quotePy(s string, ascii bool) string {
	quote := '\''
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsPrint(r) && (!ascii || r < 0x7f):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}

func isNum(v *value) bool { return v.k == vInt || v.k == vFloat || v.k == vBool }
func isInt(v *value) bool { return v.k == vInt || v.k == vBool }

// same is how containers compare items: identical objects are equal, even nan.
func same(a, b *value, depth int) (bool, error) {
	if a == b {
		return true, nil
	}
	return equal(a, b, depth)
}

func equal(a, b *value, depth int) (bool, error) {
	if isNum(a) && isNum(b) {
		return numOrder(a, b) == 0, nil
	}
	if a == b {
		return true, nil
	}
	if err := tooDeep(depth); err != nil {
		return false, err
	}
	if isSet(a) && isSet(b) {
		x, y, err := setPair(a, b)
		if err != nil {
			return false, err
		}
		return x.len() == y.len() && subset(x, y), nil
	}
	if a.k != b.k {
		return false, nil
	}
	switch a.k {
	case vNone:
		return true, nil
	case vStr:
		return a.s == b.s, nil
	case vList, vTuple:
		if len(a.list) != len(b.list) {
			return false, nil
		}
		for i := range a.list {
			if ok, err := same(a.list[i], b.list[i], depth+1); !ok || err != nil {
				return false, err
			}
		}
		return true, nil
	case vDict:
		x, y := a.table(), b.table()
		if x.len() != y.len() {
			return false, nil
		}
		for _, r := range x.rows {
			if r.k == nil {
				continue
			}
			i := y.find(r.key)
			if i < 0 {
				return false, nil
			}
			if ok, err := same(r.v, y.rows[i].v, depth+1); !ok || err != nil {
				return false, err
			}
		}
		return true, nil
	case vRange, vPat:
		x, _ := hashOf(a, 0)
		y, _ := hashOf(b, 0)
		return x == y, nil
	}
	return false, nil
}

// ordered answers l op r for <, <=, > and >=.
func ordered(op string, l, r *value, depth int) (bool, error) {
	if err := tooDeep(depth); err != nil {
		return false, err
	}
	c := 2 // not comparable: every answer is False, as with nan
	switch {
	case isNum(l) && isNum(r):
		c = numOrder(l, r)
	case l.k == vStr && r.k == vStr:
		c = strings.Compare(l.s, r.s)
	case l.k == r.k && (l.k == vList || l.k == vTuple):
		for i := 0; i < len(l.list) && i < len(r.list); i++ {
			eq, err := same(l.list[i], r.list[i], depth+1)
			if err != nil {
				return false, err
			}
			if !eq {
				return ordered(op, l.list[i], r.list[i], depth+1)
			}
		}
		c = numOrder(intVal(int64(len(l.list))), intVal(int64(len(r.list))))
	case isSet(l) && isSet(r):
		x, y, err := setPair(l, r)
		if err != nil {
			return false, err
		}
		if op[0] == '>' {
			x, y = y, x
		}
		return subset(x, y) && (len(op) == 2 || x.len() < y.len()), nil
	default:
		return false, py("TypeError", "'%s' not supported between instances of '%s' and '%s'", op, typeName(l), typeName(r))
	}
	switch op {
	case "<":
		return c == -1, nil
	case "<=":
		return c == -1 || c == 0, nil
	case ">":
		return c == 1, nil
	default:
		return c == 1 || c == 0, nil
	}
}

// goValue converts a result that dumpJSON accepted.
func goValue(v *value) any {
	switch v.k {
	case vNone:
		return nil
	case vBool:
		return v.i != 0
	case vInt:
		if v.x != nil {
			return v.x
		}
		return int(v.i)
	case vFloat:
		return v.f
	case vList, vTuple:
		out := make([]any, len(v.list))
		for i, item := range v.list {
			out[i] = goValue(item)
		}
		return out
	case vDict:
		return goMap(v)
	default:
		return v.s
	}
}

func goMap(v *value) map[string]any {
	m := map[string]any{}
	for _, r := range v.table().rows {
		if r.k != nil {
			key, _ := jsonKey(r.k)
			m[key] = goValue(r.v)
		}
	}
	return m
}

func fromGo(v any) *value {
	switch t := v.(type) {
	case nil:
		return none
	case bool:
		return boolVal(t)
	case string:
		return strVal(t)
	case int:
		return intVal(int64(t))
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		d := &table{}
		for _, k := range keys {
			_ = d.set(strVal(k), fromGo(t[k]))
		}
		return dictVal(d)
	default:
		raw, _ := json.Marshal(v)
		out, err := loadJSON(string(raw))
		if err != nil {
			return strVal(fmt.Sprint(v))
		}
		return out
	}
}
