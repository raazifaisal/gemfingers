package codemode

import (
	"slices"
	"strings"
	"unicode"
)

// match is the result of one search.
type match struct {
	re   *regex
	text text
	at   []int // start and end of every group, -1 when it took no part
}

// regexCache saves compiling the same pattern again in a loop.
var regexCache = map[string]*regex{}

// toRegex takes a pattern as text or already compiled.
func toRegex(v, flags *value) (*regex, error) {
	bits, err := optInt(flags, 0, "flags")
	if err != nil {
		return nil, err
	}
	if v.k == vPat {
		if bits != 0 {
			return nil, py("ValueError", "cannot process flags argument with a compiled pattern")
		}
		return v.x.(*regex), nil
	}
	src, err := wantStr(v, "the pattern")
	if err != nil {
		return nil, err
	}
	if bits&^(reIgnoreCase|reMultiline|reDotAll|reUnicode) != 0 {
		return nil, py("ValueError", "execute supports the flags re.I, re.M, and re.S only")
	}
	key := string(rune(bits)) + src
	if re := regexCache[key]; re != nil {
		return re, nil
	}
	re, err := compileRegex(src, bits)
	if err != nil {
		return nil, err
	}
	if len(regexCache) >= 128 {
		clear(regexCache)
	}
	regexCache[key] = re
	return re, nil
}

func reModule() *value {
	attrs := []*value{
		typeVal("error"),
		fn("compile", "pattern, flags=", func(a []*value) (*value, error) {
			re, err := toRegex(a[0], a[1])
			return &value{k: vPat, x: re}, err
		}),
		fn("escape", "pattern", func(a []*value) (*value, error) {
			s, err := wantStr(a[0], "the text")
			if err != nil {
				return nil, err
			}
			var b strings.Builder
			for _, r := range s {
				if strings.ContainsRune("()[]{}?*+-|^$\\.&~# \t\n\r\v\f", r) {
					b.WriteByte('\\')
				}
				b.WriteRune(r)
			}
			return strVal(b.String()), nil
		}),
	}
	for name, m := range patMethods {
		sig := "pattern, " + m.sig.text + ", flags="
		attrs = append(attrs, fn(name, sig, func(a []*value) (*value, error) {
			re, err := toRegex(a[0], a[len(a)-1])
			if err != nil {
				return nil, err
			}
			return m.fn(&value{k: vPat, x: re}, a[1:len(a)-1])
		}))
	}
	v := moduleVal("re", attrs...)
	for name, bit := range map[string]int64{
		"I": reIgnoreCase, "IGNORECASE": reIgnoreCase, "M": reMultiline, "MULTILINE": reMultiline,
		"S": reDotAll, "DOTALL": reDotAll, "U": reUnicode, "UNICODE": reUnicode,
	} {
		v.x.(*module).attrs[name] = intVal(bit)
	}
	return v
}

var patMethods, matchMethods map[string]method

func init() {
	one := func(here, whole bool) method {
		return meth("string", func(self *value, a []*value) (*value, error) {
			if _, err := wantStr(a[0], "the text"); err != nil {
				return nil, err
			}
			re, t := self.x.(*regex), textOf(a[0])
			at, err := re.find(t, 0, here, whole, false)
			if at == nil {
				return none, err
			}
			return &value{k: vMatch, x: &match{re, t, at}}, nil
		})
	}
	sub := func(count bool) method {
		return meth("repl, string, count=", func(self *value, a []*value) (*value, error) {
			s, n, err := self.x.(*regex).sub(a[0], a[1], a[2])
			if err != nil {
				return nil, err
			}
			if count {
				return tupleVal([]*value{strVal(s), intVal(int64(n))}), nil
			}
			return strVal(s), nil
		})
	}
	patMethods = map[string]method{
		"search":    one(false, false),
		"match":     one(true, false),
		"fullmatch": one(true, true),
		"sub":       sub(false),
		"subn":      sub(true),
		"finditer": meth("string", func(self *value, a []*value) (*value, error) {
			next, err := self.x.(*regex).each(a[0])
			if err != nil {
				return nil, err
			}
			return iterVal("callable_iterator", func() (*value, error) {
				m, err := next()
				if m == nil {
					return nil, err
				}
				return &value{k: vMatch, x: m}, nil
			}), nil
		}),
		"findall": meth("string", func(self *value, a []*value) (*value, error) {
			next, err := self.x.(*regex).each(a[0])
			if err != nil {
				return nil, err
			}
			items := []*value{}
			for {
				m, err := next()
				if m == nil {
					return listVal(items), err
				}
				groups := m.groups(strVal(""))
				switch len(groups) {
				case 0:
					items = append(items, m.group(0, nil))
				case 1:
					items = append(items, groups[0])
				default:
					items = append(items, tupleVal(groups))
				}
			}
		}),
		"split": meth("string, maxsplit=", func(self *value, a []*value) (*value, error) {
			next, err := self.x.(*regex).each(a[0])
			if err != nil {
				return nil, err
			}
			left, err := optInt(a[1], 0, "maxsplit")
			if err != nil {
				return nil, err
			}
			items, t, end := []*value{}, textOf(a[0]), 0
			for count := 0; left == 0 || count < left; count++ {
				m, err := next()
				if err != nil {
					return nil, err
				}
				if m == nil {
					break
				}
				items = append(append(items, strVal(t.slice(end, m.at[0]))), m.groups(none)...)
				end = m.at[1]
			}
			return listVal(append(items, strVal(t.slice(end, t.len())))), nil
		}),
	}
	span := func(pick func(start, end int) *value) method {
		return meth("group=, /", func(self *value, a []*value) (*value, error) {
			m := self.x.(*match)
			g := 0
			if a[0] != nil {
				var err error
				if g, err = m.index(a[0]); err != nil {
					return nil, err
				}
			}
			return pick(m.at[2*g], m.at[2*g+1]), nil
		})
	}
	matchMethods = map[string]method{
		"start": span(func(i, _ int) *value { return intVal(int64(i)) }),
		"end":   span(func(_, j int) *value { return intVal(int64(j)) }),
		"span":  span(func(i, j int) *value { return tupleVal([]*value{intVal(int64(i)), intVal(int64(j))}) }),
		"group": meth("*groups", func(self *value, a []*value) (*value, error) {
			m, items := self.x.(*match), []*value{}
			for _, which := range a[0].list {
				g, err := m.index(which)
				if err != nil {
					return nil, err
				}
				items = append(items, m.group(g, none))
			}
			switch len(items) {
			case 0:
				return m.group(0, none), nil
			case 1:
				return items[0], nil
			}
			return tupleVal(items), nil
		}),
		"groups": meth("default=", func(self *value, a []*value) (*value, error) {
			return tupleVal(self.x.(*match).groups(orNone(a[0]))), nil
		}),
		"groupdict": meth("default=", func(self *value, a []*value) (*value, error) {
			m, d := self.x.(*match), &table{}
			for _, name := range m.re.order {
				_ = d.set(strVal(name), m.group(m.re.names[name], orNone(a[0])))
			}
			return dictVal(d), nil
		}),
	}
}

// index finds a group by number or name.
func (m *match) index(v *value) (int, error) {
	if isInt(v) && v.x == nil && v.i >= 0 && v.i <= int64(m.re.groups) {
		return int(v.i), nil
	}
	if g := m.re.names[v.s]; v.k == vStr && g > 0 {
		return g, nil
	}
	name, err := repr(v)
	if err != nil {
		return 0, err
	}
	return 0, py("IndexError", "no such group: %s", name)
}

// group returns the text of group g, or absent when it took no part.
func (m *match) group(g int, absent *value) *value {
	if m.at[2*g] < 0 {
		return absent
	}
	return strVal(m.text.slice(m.at[2*g], m.at[2*g+1]))
}

func (m *match) groups(absent *value) []*value {
	out := make([]*value, m.re.groups)
	for i := range out {
		out[i] = m.group(i+1, absent)
	}
	return out
}

// each walks all matches. After an empty match the next one may not be empty at
// the same place.
func (re *regex) each(s *value) (func() (*match, error), error) {
	if _, err := wantStr(s, "the text"); err != nil {
		return nil, err
	}
	t, pos, grow := textOf(s), 0, false
	return func() (*match, error) {
		if pos > t.len() {
			return nil, nil
		}
		at, err := re.find(t, pos, false, false, grow)
		if at == nil {
			pos = t.len() + 1
			return nil, err
		}
		pos, grow = at[1], at[0] == at[1]
		return &match{re, t, at}, nil
	}, nil
}

func (re *regex) sub(repl, s, count *value) (string, int, error) {
	next, err := re.each(s)
	if err != nil {
		return "", 0, err
	}
	limit, err := optInt(count, 0, "count")
	if err != nil {
		return "", 0, err
	}
	expand := func(m *match) (string, error) {
		v, err := callVal(repl, []*value{{k: vMatch, x: m}}, nil)
		if err != nil {
			return "", err
		}
		return wantStr(v, "the result of the replacement function")
	}
	if repl.k == vStr {
		if expand, err = re.template(repl.s); err != nil {
			return "", 0, err
		}
	}
	var b strings.Builder
	t, end, n := textOf(s), 0, 0
	for ; limit <= 0 || n < limit; n++ {
		m, err := next()
		if err != nil {
			return "", 0, err
		}
		if m == nil {
			break
		}
		text, err := expand(m)
		if err != nil {
			return "", 0, err
		}
		if err := room(b.Len()+len(text), 1); err != nil {
			return "", 0, err
		}
		b.WriteString(t.slice(end, m.at[0]))
		b.WriteString(text)
		end = m.at[1]
	}
	return b.String() + t.slice(end, t.len()), n, nil
}

// template reads a replacement text with \1, \g<name>, and escapes.
func (re *regex) template(src string) (func(m *match) (string, error), error) {
	type piece struct {
		text  string
		group int // -1 for text
	}
	var pieces []piece
	text := func(s string) { pieces = append(pieces, piece{s, -1}) }
	group := func(g int) error {
		if g > re.groups {
			return py("error", "invalid group reference %d", g)
		}
		pieces = append(pieces, piece{"", g})
		return nil
	}
	for src != "" {
		i := strings.IndexByte(src, '\\')
		if i < 0 {
			text(src)
			break
		}
		text(src[:i])
		src = src[i+1:]
		if src == "" {
			return nil, py("error", "bad escape (end of pattern)")
		}
		c := rune(src[0])
		octal := len(src) >= 3 && strings.Trim(src[:3], "01234567") == ""
		switch {
		case strings.HasPrefix(src, "g<"):
			end := strings.IndexByte(src, '>')
			if end < 0 {
				return nil, py("error", "missing >, unterminated name")
			}
			name := src[2:end]
			g, ok := re.names[name]
			if isDigits(name) {
				n, err := parseInt(name, 10)
				if err != nil {
					return nil, err
				}
				g, ok = int(min(n.i, 1<<30)), n.x == nil
			}
			if !ok {
				return nil, py("IndexError", "unknown group name %s", quotePy(name, false))
			}
			if err := group(g); err != nil {
				return nil, err
			}
			src = src[end+1:]
		case c == '0' || octal:
			n := 0
			for i := 0; i < 3 && src != "" && src[0] >= '0' && src[0] <= '7'; i++ {
				n = n*8 + int(src[0]-'0')
				src = src[1:]
			}
			if n > 0o377 {
				return nil, py("error", "octal escape value outside of range 0-0o377")
			}
			text(string(rune(n)))
		case isDigit(src[0]):
			n := int(src[0] - '0')
			src = src[1:]
			if src != "" && isDigit(src[0]) {
				n = n*10 + int(src[0]-'0')
				src = src[1:]
			}
			if err := group(n); err != nil {
				return nil, err
			}
		case strings.ContainsRune(`abfnrtv\`, c):
			text(string("\a\b\f\n\r\t\v\\"[strings.IndexRune(`abfnrtv\`, c)]))
			src = src[1:]
		case c < 128 && unicode.IsLetter(c):
			return nil, py("error", "bad escape \\%c", c)
		default:
			text(`\`)
		}
	}
	pieces = slices.DeleteFunc(pieces, func(p piece) bool { return p.group < 0 && p.text == "" })
	return func(m *match) (string, error) {
		var b strings.Builder
		for _, p := range pieces {
			if p.group < 0 {
				b.WriteString(p.text)
			} else {
				b.WriteString(m.group(p.group, strVal("")).s)
			}
		}
		return b.String(), nil
	}, nil
}
