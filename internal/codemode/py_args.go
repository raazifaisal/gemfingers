package codemode

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
)

// signature says which arguments a function takes, so that a wrong one is an
// error and never ignored. It is written like in Python, with "=" after a name
// that may be left out: "iterable, /, *, key=, reverse=".
type signature struct {
	text     string
	names    []string
	optional []bool
	posOnly  int // names before "/"
	places   int // names that a positional argument can fill
	rest     int // slot for *args, or -1
	named    int // slot for **kwargs, or -1
}

type kwval struct {
	name string
	v    *value
}

func parseSignature(text string) *signature {
	s := &signature{text: text, rest: -1, named: -1, places: -1}
	for _, part := range strings.Split(text, ",") {
		name := strings.TrimSpace(part)
		switch {
		case name == "":
			continue
		case name == "/":
			s.posOnly = len(s.names)
			continue
		case name == "*":
			s.places = len(s.names)
			continue
		case strings.HasPrefix(name, "**"):
			s.named = len(s.names)
		case strings.HasPrefix(name, "*"):
			s.places, s.rest = len(s.names), len(s.names)
		}
		s.names = append(s.names, strings.TrimSuffix(name, "="))
		s.optional = append(s.optional, strings.HasSuffix(name, "=") || name[0] == '*')
	}
	if s.places < 0 {
		s.places = len(s.names)
		if s.named >= 0 {
			s.places = s.named
		}
	}
	return s
}

// bind puts every argument in its slot. A slot that was left out stays nil.
func (s *signature) bind(name string, args []*value, kw []kwval) ([]*value, error) {
	fail := func(format string, a ...any) ([]*value, error) {
		return nil, py("TypeError", "%s() %s; it is %s(%s)", name, fmt.Sprintf(format, a...), name, s.text)
	}
	out := make([]*value, len(s.names))
	n := copy(out[:s.places], args)
	if s.rest >= 0 {
		out[s.rest] = tupleVal(args[n:])
	} else if n < len(args) {
		return fail("takes %d positional arguments but %d were given", s.places, len(args))
	}
	extra := &table{}
	for _, k := range kw {
		i := slices.Index(s.names, k.name)
		switch {
		case i >= s.posOnly && s.optionalName(i):
			if out[i] != nil {
				return fail("got multiple values for argument '%s'", k.name)
			}
			out[i] = k.v
		case s.named < 0:
			return fail("got an unexpected keyword argument '%s'", k.name)
		default:
			if old, _ := extra.get(strVal(k.name)); old != nil {
				return fail("got multiple values for keyword argument '%s'", k.name)
			}
			_ = extra.set(strVal(k.name), k.v)
		}
	}
	if s.named >= 0 {
		out[s.named] = dictVal(extra)
	}
	for i, v := range out {
		if v == nil && !s.optional[i] {
			return fail("missing required argument '%s'", s.names[i])
		}
	}
	return out, nil
}

// optionalName reports whether slot i has a real name, unlike *args.
func (s *signature) optionalName(i int) bool { return i >= 0 && i != s.rest && i != s.named }

func fn(name, sig string, f func(a []*value) (*value, error)) *value {
	return &value{k: vBuiltin, x: &builtin{name: name, sig: parseSignature(sig), fn: f}}
}

func moduleVal(name string, attrs ...*value) *value {
	m := &module{name: name, attrs: map[string]*value{}}
	for _, a := range attrs {
		m.attrs[a.x.(*builtin).name] = a
	}
	return &value{k: vModule, x: m}
}

// The want functions check the type of one argument.

func wantStr(v *value, what string) (string, error) {
	if v.k != vStr {
		return "", py("TypeError", "%s must be str, not %s", what, typeName(v))
	}
	return v.s, nil
}

func wantInt(v *value, what string) (int, error) {
	if !isInt(v) {
		return 0, py("TypeError", "%s must be an integer, not %s", what, typeName(v))
	}
	if v.x != nil || v.i != int64(int(v.i)) {
		return 0, py("OverflowError", "%s is too large", what)
	}
	return int(v.i), nil
}

// optInt is wantInt for an argument that may be left out or None.
func optInt(v *value, def int, what string) (int, error) {
	if v == nil || v.k == vNone {
		return def, nil
	}
	return wantInt(v, what)
}

// clampInt is for slice bounds, where a huge number means "to the end".
func clampInt(v *value, def int) (int, error) {
	if v == nil || v.k == vNone {
		return def, nil
	}
	if !isInt(v) {
		return 0, py("TypeError", "slice indices must be integers or None, not %s", typeName(v))
	}
	if b, ok := v.x.(*big.Int); ok {
		if b.Sign() < 0 {
			return math.MinInt, nil
		}
		return math.MaxInt, nil
	}
	return int(min(max(v.i, math.MinInt), math.MaxInt)), nil
}

// bounds turns the optional start and end of a method into a range of 0..n.
func bounds(n int, start, end *value) (int, int, error) {
	i, err := clampInt(start, 0)
	if err != nil {
		return 0, 0, err
	}
	j, err := clampInt(end, n)
	if err != nil {
		return 0, 0, err
	}
	at := func(i int) int {
		if i < 0 {
			i = max(i+n, 0)
		}
		return i
	}
	return at(i), min(at(j), n), nil
}

func toChar(v *value, outside string) (*value, error) {
	n, err := wantInt(v, "the character code")
	if err != nil {
		return nil, err
	}
	if n != int(int32(n)) {
		return nil, py("OverflowError", "the character code is too large")
	}
	if n < 0 || n > 0x10ffff {
		return nil, py(outside, "character code %d is not in range(0x110000)", n)
	}
	if n >= 0xd800 && n < 0xe000 {
		return nil, py("ValueError", "character code %d is half of a surrogate pair, which execute cannot store", n)
	}
	return charVal(rune(n)), nil
}
