package codemode

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// formatSpec is Python's format mini-language:
// [[fill]align][sign][#][0][width][,|_][.precision][type]
type formatSpec struct {
	fill  rune
	align byte
	sign  byte
	alt   bool
	width int
	group byte
	prec  int // -1 when not given
	typ   byte
}

func parseSpec(spec string) (formatSpec, error) {
	f := formatSpec{fill: ' ', prec: -1}
	bad := py("ValueError", "invalid format specifier %s", quotePy(spec, false))
	isAlign := func(s string) bool { return s != "" && strings.Contains("<>=^", s[:1]) }
	_, first := utf8.DecodeRuneInString(spec)
	rest := spec
	filled := isAlign(spec[first:])
	if filled {
		f.fill, _ = utf8.DecodeRuneInString(spec)
		f.align, rest = spec[first], spec[first+1:]
	} else if isAlign(spec) {
		f.align, rest = spec[0], spec[1:]
	}
	take := func(set string) byte {
		if rest != "" && strings.IndexByte(set, rest[0]) >= 0 {
			c := rest[0]
			rest = rest[1:]
			return c
		}
		return 0
	}
	number := func() int {
		n := 0
		for rest != "" && isDigit(rest[0]) && n < 1<<31 {
			n = n*10 + int(rest[0]-'0')
			rest = rest[1:]
		}
		return n
	}
	f.sign = take("+- ")
	f.alt = take("#") != 0
	if !filled && take("0") != 0 {
		f.fill = '0'
		if f.align == 0 {
			f.align = '0' // like "=" for numbers, like nothing for text
		}
	}
	f.width = number()
	f.group = take(",_")
	if take(",_") != 0 {
		return f, py("ValueError", "Cannot specify both ',' and '_'.")
	}
	if take(".") != 0 {
		if rest == "" || !isDigit(rest[0]) {
			return f, py("ValueError", "Format specifier missing precision")
		}
		f.prec = number()
	}
	if len(rest) > 1 || (rest != "" && rest[0] >= utf8.RuneSelf) {
		return f, bad
	}
	if rest != "" {
		f.typ = rest[0]
	}
	return f, room(f.width+max(f.prec, 0), 2)
}

// format is format(v, spec).
func format(v *value, spec string) (string, error) {
	if spec == "" {
		return str(v)
	}
	if v.k != vStr && !isNum(v) {
		return "", py("TypeError", "unsupported format string passed to %s; convert it with str() first", typeName(v))
	}
	f, err := parseSpec(spec)
	if err != nil {
		return "", err
	}
	switch {
	case v.k == vStr:
		return f.text(v.s)
	case v.k == vFloat || (f.typ != 0 && strings.IndexByte("eEfFgG%", f.typ) >= 0):
		x, err := asFloat(v)
		if err != nil {
			return "", err
		}
		return f.float(x)
	default:
		return f.int(v)
	}
}

func (f formatSpec) unknown(typ string) error {
	return py("ValueError", "Unknown format code '%c' for object of type '%s'", f.typ, typ)
}

func (f formatSpec) text(s string) (string, error) {
	switch {
	case f.typ != 0 && f.typ != 's':
		return "", f.unknown("str")
	case f.sign != 0:
		return "", py("ValueError", "Sign not allowed in string format specifier")
	case f.alt:
		return "", py("ValueError", "Alternate form (#) not allowed in string format specifier")
	case f.group != 0:
		return "", py("ValueError", "Cannot specify '%c' with 's'.", f.group)
	case f.align == '=':
		return "", py("ValueError", "'=' alignment not allowed in string format specifier")
	}
	if f.prec >= 0 && utf8.RuneCountInString(s) > f.prec {
		s = textOf(strVal(s)).slice(0, f.prec)
	}
	return pad(s, f.width, f.fill, f.align, '<'), nil
}

func (f formatSpec) int(v *value) (string, error) {
	if f.prec >= 0 {
		return "", py("ValueError", "Precision not allowed in integer format specifier")
	}
	base, prefix, every := 10, "", 3
	switch f.typ {
	case 0, 'd', 'n':
	case 'b':
		base, prefix, every = 2, "0b", 4
	case 'o':
		base, prefix, every = 8, "0o", 4
	case 'x', 'X':
		base, prefix, every = 16, "0x", 4
	case 'c':
		if f.sign != 0 || f.alt || f.group != 0 {
			return "", py("ValueError", "Sign, '#', and grouping are not allowed with integer format specifier 'c'")
		}
		c, err := toChar(v, "OverflowError")
		if err != nil {
			return "", err
		}
		return f.number(false, "", c.s, "", 1), nil
	default:
		return "", f.unknown("int")
	}
	if f.group == ',' && every == 4 || f.group != 0 && f.typ == 'n' {
		return "", py("ValueError", "Cannot specify '%c' with '%c'.", f.group, f.typ)
	}
	digits, neg := strings.CutPrefix(intText(v, base), "-")
	if !f.alt {
		prefix = ""
	}
	if f.typ == 'X' {
		digits, prefix = strings.ToUpper(digits), strings.ToUpper(prefix)
	}
	return f.number(neg, prefix, digits, "", every), nil
}

func (f formatSpec) float(x float64) (string, error) {
	neg := math.Signbit(x) && !math.IsNaN(x)
	x = math.Abs(x)
	prec := f.prec
	if prec < 0 {
		prec = 6
	}
	var s string
	switch f.typ {
	case 0:
		if f.prec < 0 {
			if s = floatRepr(x); f.alt && !strings.Contains(s, ".") {
				s = strings.Replace(s, "e", ".e", 1)
			}
		} else {
			s = generalFloat(x, max(prec, 1), f.alt, true)
		}
	case 'g', 'G', 'n':
		s = generalFloat(x, max(prec, 1), f.alt, false)
	case 'e', 'E':
		s = strconv.FormatFloat(x, 'e', prec, 64)
		if f.alt && prec == 0 {
			s = strings.Replace(s, "e", ".e", 1)
		}
	case 'f', 'F', '%':
		if f.typ == '%' {
			x *= 100
		}
		s = strconv.FormatFloat(x, 'f', prec, 64)
		if f.alt && prec == 0 {
			s += "."
		}
	default:
		return "", f.unknown("float")
	}
	if f.group != 0 && f.typ == 'n' {
		return "", py("ValueError", "Cannot specify '%c' with 'n'.", f.group)
	}
	if math.IsNaN(x) || math.IsInf(x, 0) {
		s = strings.ToLower(strings.Trim(s, "+.")) // Go writes NaN and +Inf
	}
	if f.typ == 'E' || f.typ == 'F' || f.typ == 'G' {
		s = strings.ToUpper(s)
	}
	if f.typ == '%' {
		s += "%"
	}
	whole := len(s) - len(strings.TrimLeft(s, "0123456789"))
	return f.number(neg, "", s[:whole], s[whole:], 3), nil
}

// generalFloat is the 'g' style: digits significant digits, with an exponent
// when the number is very large or very small. point keeps a ".0" as repr does.
func generalFloat(x float64, digits int, alt, point bool) string {
	s := strconv.FormatFloat(x, 'e', digits-1, 64)
	mantissa, exponent, ok := strings.Cut(s, "e")
	if !ok {
		return s // inf, nan
	}
	exp, _ := strconv.Atoi(exponent)
	last := digits
	if point {
		last--
	}
	small := exp >= -4 && exp < last
	if small {
		mantissa = strconv.FormatFloat(x, 'f', digits-1-exp, 64)
	}
	if alt {
		if !strings.Contains(mantissa, ".") {
			mantissa += "."
		}
	} else if strings.Contains(mantissa, ".") {
		mantissa = strings.TrimRight(strings.TrimRight(mantissa, "0"), ".")
	}
	if !small {
		return mantissa + "e" + exponent
	}
	if point && !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}
	return mantissa
}

// number joins the parts of a formatted number. every is the group size.
func (f formatSpec) number(neg bool, prefix, digits, rest string, every int) string {
	sign := ""
	if neg {
		sign = "-"
	} else if f.sign == '+' || f.sign == ' ' {
		sign = string(f.sign)
	}
	head := sign + prefix
	inside := f.align == '=' || f.align == '0'
	if f.group != 0 && digits != "" {
		fill := 0
		if inside && f.fill == '0' {
			fill = f.width - len(head) - len(rest)
		}
		digits = group(digits, f.group, every, fill)
	}
	body := digits + rest
	if inside {
		return head + pad(body, f.width-len(head), f.fill, '>', '>')
	}
	return pad(head+body, f.width, f.fill, f.align, '>')
}

// group puts sep between the digits and adds zeros until the text is width long.
func group(digits string, sep byte, every, width int) string {
	var out []byte // from right to left
	for i := 0; i < len(digits) || len(out) < width; i++ {
		if i > 0 && i%every == 0 {
			out = append(out, sep)
		}
		c := byte('0')
		if i < len(digits) {
			c = digits[len(digits)-1-i]
		}
		out = append(out, c)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func pad(s string, width int, fill rune, align, normal byte) string {
	left := width - utf8.RuneCountInString(s)
	if left <= 0 {
		return s
	}
	if align != '<' && align != '>' && align != '^' {
		align = normal
	}
	before := 0
	switch align {
	case '>':
		before = left
	case '^':
		before = left / 2
	}
	return strings.Repeat(string(fill), before) + s + strings.Repeat(string(fill), left-before)
}

// strFormat is str.format.
func strFormat(tmpl string, args []*value, kwargs *table) (string, error) {
	auto, manual := 0, false
	var expand func(s string, depth int) (string, error)
	lookup := func(name string) (*value, error) {
		end := strings.IndexAny(name, ".[")
		if end < 0 {
			end = len(name)
		}
		first, rest := name[:end], name[end:]
		var v *value
		if first == "" || isDigits(first) {
			if first == "" && manual || first != "" && auto > 0 {
				return nil, py("ValueError", "cannot mix {} and {0} in one format string")
			}
			i := auto
			if first == "" {
				auto++
			} else {
				manual = true
				i, _ = strconv.Atoi(first)
			}
			if i >= len(args) {
				return nil, py("IndexError", "Replacement index %d out of range for positional args tuple", i)
			}
			v = args[i]
		} else {
			r, err := kwargs.get(strVal(first))
			if err != nil {
				return nil, err
			}
			if r == nil {
				return nil, keyError(strVal(first))
			}
			v = r.v
		}
		for rest != "" {
			var err error
			if rest[0] == '.' {
				end := strings.IndexAny(rest[1:], ".[") + 1
				if end == 0 {
					end = len(rest)
				}
				v, err = getAttr(v, rest[1:end])
				rest = rest[end:]
			} else {
				end := strings.IndexByte(rest, ']')
				if rest[0] != '[' || end < 2 {
					return nil, py("ValueError", "bad field name in format string: %s", quotePy(name, false))
				}
				key := strVal(rest[1:end])
				if isDigits(key.s) {
					if key, err = parseInt(key.s, 10); err != nil {
						return nil, err
					}
				}
				v, err = getItem(v, key)
				rest = rest[end+1:]
			}
			if err != nil {
				return nil, err
			}
		}
		return v, nil
	}
	expand = func(s string, depth int) (string, error) {
		if depth > 2 {
			return "", py("ValueError", "Max string recursion exceeded")
		}
		var b strings.Builder
		for s != "" {
			i := strings.IndexAny(s, "{}")
			if i < 0 {
				b.WriteString(s)
				break
			}
			b.WriteString(s[:i])
			if i+1 < len(s) && s[i+1] == s[i] {
				b.WriteByte(s[i])
				s = s[i+2:]
				continue
			}
			end := matchingBrace(s[i:])
			if end < 0 {
				return "", py("ValueError", "single '%c' in format string; write '%c%c' for the character itself", s[i], s[i], s[i])
			}
			field := s[i+1 : i+end]
			s = s[i+end+1:]
			name, spec, conv := field, "", byte(0)
			if at := strings.IndexAny(field, "!:"); at >= 0 {
				name = field[:at]
				if field[at] == '!' {
					if at+1 >= len(field) || (at+2 < len(field) && field[at+2] != ':') {
						return "", py("ValueError", "expected ':' after conversion specifier")
					}
					conv = field[at+1]
					at += 2
				}
				if at < len(field) {
					spec = field[at+1:]
				}
			}
			v, err := lookup(name)
			if err != nil {
				return "", err
			}
			if spec != "" {
				if spec, err = expand(spec, depth+1); err != nil {
					return "", err
				}
			}
			out, err := convert(v, conv, spec)
			if err != nil {
				return "", err
			}
			if err := room(b.Len()+len(out), 1); err != nil {
				return "", err
			}
			b.WriteString(out)
		}
		return b.String(), nil
	}
	return expand(tmpl, 1)
}

// matchingBrace returns the end of the field that starts at s[0].
func matchingBrace(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth <= 0 {
				if i == 0 {
					return -1
				}
				return i
			}
		}
	}
	return -1
}

// convert formats one field of an f-string or of str.format.
func convert(v *value, conv byte, spec string) (string, error) {
	var s string
	var err error
	switch conv {
	case 0:
		return format(v, spec)
	case 's':
		s, err = str(v)
	case 'r':
		s, err = repr(v)
	case 'a':
		w := &reprWriter{ascii: true}
		err = w.write(v)
		s = w.String()
	default:
		return "", py("ValueError", "Unknown conversion specifier '%c'", conv)
	}
	if err != nil {
		return "", err
	}
	return format(strVal(s), spec)
}

// percentFormat is the old style: "%s: %d" % (name, n).
func percentFormat(tmpl string, arg *value) (string, error) {
	args := []*value{arg}
	if arg.k == vTuple {
		args = arg.list
	}
	used := 0
	next := func() (*value, error) {
		if used >= len(args) {
			return nil, py("TypeError", "not enough arguments for format string")
		}
		used++
		return args[used-1], nil
	}
	var b strings.Builder
	for tmpl != "" {
		i := strings.IndexByte(tmpl, '%')
		if i < 0 {
			b.WriteString(tmpl)
			break
		}
		b.WriteString(tmpl[:i])
		tmpl = tmpl[i+1:]
		if strings.HasPrefix(tmpl, "%") {
			b.WriteByte('%')
			tmpl = tmpl[1:]
			continue
		}
		var v *value
		if strings.HasPrefix(tmpl, "(") {
			end := strings.IndexByte(tmpl, ')')
			if end < 0 {
				return "", py("ValueError", "incomplete format key")
			}
			if arg.k != vDict {
				return "", py("TypeError", "format requires a mapping")
			}
			got, err := getItem(arg, strVal(tmpl[1:end]))
			if err != nil {
				return "", err
			}
			v, used, tmpl = got, len(args), tmpl[end+1:]
		}
		f := formatSpec{fill: ' ', prec: -1, align: '>'}
		for ; tmpl != "" && strings.IndexByte("-+ #0", tmpl[0]) >= 0; tmpl = tmpl[1:] {
			switch tmpl[0] {
			case '-':
				f.align = '<'
			case '#':
				f.alt = true
			case '0':
				f.fill = '0'
			case '+':
				f.sign = '+'
			case ' ':
				if f.sign == 0 {
					f.sign = ' '
				}
			}
		}
		number := func(n *int) error {
			if strings.HasPrefix(tmpl, "*") {
				tmpl = tmpl[1:]
				w, err := next()
				if err != nil {
					return err
				}
				*n, err = wantInt(w, "*")
				return err
			}
			end := len(tmpl) - len(strings.TrimLeft(tmpl, "0123456789"))
			if end > 0 {
				*n, _ = strconv.Atoi(tmpl[:min(end, 10)])
			}
			tmpl = tmpl[end:]
			return nil
		}
		if err := number(&f.width); err != nil {
			return "", err
		}
		if f.width < 0 {
			f.width, f.align = -f.width, '<'
		}
		if strings.HasPrefix(tmpl, ".") {
			tmpl = tmpl[1:]
			f.prec = 0
			if err := number(&f.prec); err != nil {
				return "", err
			}
			f.prec = max(f.prec, 0)
		}
		if tmpl == "" {
			return "", py("ValueError", "incomplete format")
		}
		f.typ, tmpl = tmpl[0], tmpl[1:]
		if v == nil {
			var err error
			if v, err = next(); err != nil {
				return "", err
			}
		}
		if err := room(f.width+max(f.prec, 0)+b.Len(), 2); err != nil {
			return "", err
		}
		out, err := f.percent(v)
		if err != nil {
			return "", err
		}
		b.WriteString(out)
	}
	if used < len(args) && arg.k != vDict {
		return "", py("TypeError", "not all arguments converted during string formatting")
	}
	return b.String(), nil
}

func (f formatSpec) percent(v *value) (string, error) {
	switch f.typ {
	case 's', 'r', 'a':
		s, err := convert(v, f.typ, "")
		f.typ, f.sign, f.alt, f.fill = 's', 0, false, ' '
		if err != nil {
			return "", err
		}
		return f.text(s)
	case 'c':
		if v.k != vStr {
			c, err := toChar(v, "OverflowError")
			if err != nil {
				return "", err
			}
			v = c
		}
		if strLen(v) != 1 {
			return "", py("TypeError", "%%c requires int or char")
		}
		return pad(v.s, f.width, ' ', f.align, '>'), nil
	}
	if strings.IndexByte("diuoxXeEfFgG", f.typ) < 0 {
		return "", py("ValueError", "unsupported format character '%c'", f.typ)
	}
	if !isNum(v) || (v.k == vFloat && strings.IndexByte("oxX", f.typ) >= 0) {
		return "", py("TypeError", "%%%c format: a number is required, not %s", f.typ, typeName(v))
	}
	if f.align == '<' {
		f.fill = ' '
	} else if f.fill == '0' {
		f.align = '='
	}
	if strings.IndexByte("eEfFgG", f.typ) >= 0 {
		x, err := asFloat(v)
		if err != nil {
			return "", err
		}
		return f.float(x)
	}
	base, prefix := 10, ""
	switch f.typ {
	case 'd', 'i', 'u':
		if v.k == vFloat {
			whole, err := floatToInt(v.f)
			if err != nil {
				return "", err
			}
			v = whole
		}
	case 'o':
		base, prefix = 8, "0o"
	case 'x', 'X':
		base, prefix = 16, "0x"
	}
	digits, neg := strings.CutPrefix(intText(v, base), "-")
	digits = strings.Repeat("0", max(f.prec-len(digits), 0)) + digits
	if !f.alt {
		prefix = ""
	}
	if f.typ == 'X' {
		digits, prefix = strings.ToUpper(digits), strings.ToUpper(prefix)
	}
	return f.number(neg, prefix, digits, "", 3), nil
}

func isDigits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
