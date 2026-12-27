package codemode

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// method is a function with its object as first argument.
type method struct {
	sig *signature
	fn  func(self *value, a []*value) (*value, error)
}

func meth(sig string, f func(self *value, a []*value) (*value, error)) method {
	return method{parseSignature(sig), f}
}

var strMethods map[string]method

func init() {
	change := func(f func(s string) string) method {
		return meth("", func(v *value, _ []*value) (*value, error) { return strVal(f(v.s)), nil })
	}
	// test is true when the text is not empty and every character passes.
	test := func(ok func(r rune) bool) method {
		return meth("", func(v *value, _ []*value) (*value, error) {
			return boolVal(v.s != "" && strings.IndexFunc(v.s, func(r rune) bool { return !ok(r) }) < 0), nil
		})
	}
	// oneCase is for isupper and islower, which ignore characters without case.
	oneCase := func(yes, no func(r rune) bool) method {
		return meth("", func(v *value, _ []*value) (*value, error) {
			return boolVal(strings.IndexFunc(v.s, yes) >= 0 && strings.IndexFunc(v.s, func(r rune) bool { return no(r) || unicode.IsTitle(r) }) < 0), nil
		})
	}
	strip := func(left, right bool) method {
		return meth("chars=, /", func(v *value, a []*value) (*value, error) {
			drop := isSpace
			if a[0] != nil && a[0].k != vNone {
				chars, err := wantStr(a[0], "strip arg")
				if err != nil {
					return nil, err
				}
				drop = func(r rune) bool { return strings.ContainsRune(chars, r) }
			}
			s := v.s
			if left {
				s = strings.TrimLeftFunc(s, drop)
			}
			if right {
				s = strings.TrimRightFunc(s, drop)
			}
			return strVal(s), nil
		})
	}
	find := func(name string, last, must bool) method {
		return meth("sub, start=, end=, /", func(v *value, a []*value) (*value, error) {
			sub, err := wantStr(a[0], name+"() argument")
			if err != nil {
				return nil, err
			}
			t := textOf(v)
			i, j, err := bounds(t.len(), a[1], a[2])
			if err != nil {
				return nil, err
			}
			at := -1
			if i <= j {
				part := t.slice(i, j)
				if last {
					at = strings.LastIndex(part, sub)
				} else {
					at = strings.Index(part, sub)
				}
				if at >= 0 {
					at = i + utf8.RuneCountInString(part[:at])
				}
			}
			if at < 0 && must {
				return nil, py("ValueError", "substring not found")
			}
			return intVal(int64(at)), nil
		})
	}
	affix := func(name string, has func(s, affix string) bool) method {
		return meth("prefix, start=, end=, /", func(v *value, a []*value) (*value, error) {
			options := []*value{a[0]}
			if a[0].k == vTuple {
				options = a[0].list
			}
			t := textOf(v)
			i, j, err := bounds(t.len(), a[1], a[2])
			if err != nil {
				return nil, err
			}
			for _, o := range options {
				s, err := wantStr(o, name+"() argument")
				if err != nil {
					return nil, py("TypeError", "%s() argument must be str or a tuple of str, not %s", name, typeName(o))
				}
				if i <= j && has(t.slice(i, j), s) {
					return vTrue, nil
				}
			}
			return vFalse, nil
		})
	}
	cut := func(f func(s, affix string) string) method {
		return meth("affix, /", func(v *value, a []*value) (*value, error) {
			s, err := wantStr(a[0], "the argument")
			return strVal(f(v.s, s)), err
		})
	}
	partition := func(index func(s, sep string) int, last bool) method {
		return meth("sep, /", func(v *value, a []*value) (*value, error) {
			sep, err := wantStr(a[0], "separator")
			if err != nil {
				return nil, err
			}
			if sep == "" {
				return nil, py("ValueError", "empty separator")
			}
			parts := []string{v.s, "", ""}
			if i := index(v.s, sep); i >= 0 {
				parts = []string{v.s[:i], sep, v.s[i+len(sep):]}
			} else if last {
				parts = []string{"", "", v.s}
			}
			return tupleVal(strVals(parts)), nil
		})
	}
	just := func(align byte) method {
		return meth("width, fillchar=, /", func(v *value, a []*value) (*value, error) {
			width, err := wantInt(a[0], "width")
			if err != nil {
				return nil, err
			}
			fill := ' '
			if a[1] != nil {
				if a[1].k != vStr || strLen(a[1]) != 1 {
					return nil, py("TypeError", "the fill character must be exactly one character long")
				}
				fill = textOf(a[1]).at(0)
			}
			if err := room(width, utf8.RuneLen(fill)); err != nil {
				return nil, err
			}
			if left := width - strLen(v); align == '^' && left > 0 && left&width&1 == 1 {
				// CPython puts the odd space on the left when width is odd.
				return strVal(string(fill) + pad(v.s, width-1, fill, '^', '^')), nil
			}
			return strVal(pad(v.s, width, fill, align, align)), nil
		})
	}

	strMethods = map[string]method{
		"upper":      change(upper),
		"lower":      change(lower),
		"casefold":   change(func(s string) string { return cases.Fold().String(s) }),
		"capitalize": change(func(s string) string { return titleCase(s, func(rune) bool { return false }) }),
		"title": change(func(s string) string {
			return titleCase(s, func(prev rune) bool { return !hasCase(prev) })
		}),
		"swapcase": change(func(s string) string {
			var b strings.Builder
			for _, r := range s {
				if unicode.IsUpper(r) {
					b.WriteString(lower(string(r)))
				} else {
					b.WriteString(upper(string(r)))
				}
			}
			return b.String()
		}),

		"isalpha":   test(unicode.IsLetter),
		"isalnum":   test(func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }),
		"isdecimal": test(unicode.IsDigit),
		"isdigit": test(func(r rune) bool {
			return unicode.IsDigit(r) || strings.ContainsRune("²³¹⁰⁴⁵⁶⁷⁸⁹₀₁₂₃₄₅₆₇₈₉", r)
		}),
		"isnumeric": test(unicode.IsNumber),
		"isspace":   test(isSpace),
		"isupper":   oneCase(unicode.IsUpper, unicode.IsLower),
		"islower":   oneCase(unicode.IsLower, unicode.IsUpper),
		"isascii": meth("", func(v *value, _ []*value) (*value, error) {
			return boolVal(strLen(v) == len(v.s)), nil
		}),
		"isidentifier": meth("", func(v *value, _ []*value) (*value, error) {
			for i, r := range v.s {
				if !isIdentRune(r) && (i == 0 || !unicode.IsDigit(r)) {
					return vFalse, nil
				}
			}
			return boolVal(v.s != ""), nil
		}),

		"strip":  strip(true, true),
		"lstrip": strip(true, false),
		"rstrip": strip(false, true),
		"find":   find("find", false, false),
		"rfind":  find("rfind", true, false),
		"index":  find("index", false, true),
		"rindex": find("rindex", true, true),

		"startswith":   affix("startswith", strings.HasPrefix),
		"endswith":     affix("endswith", strings.HasSuffix),
		"removeprefix": cut(strings.TrimPrefix),
		"removesuffix": cut(strings.TrimSuffix),
		"partition":    partition(strings.Index, false),
		"rpartition":   partition(strings.LastIndex, true),

		"ljust":  just('<'),
		"rjust":  just('>'),
		"center": just('^'),
		"zfill": meth("width, /", func(v *value, a []*value) (*value, error) {
			width, err := wantInt(a[0], "width")
			if err != nil {
				return nil, err
			}
			if err := room(width, 1); err != nil {
				return nil, err
			}
			sign, digits := "", v.s
			if digits != "" && (digits[0] == '-' || digits[0] == '+') {
				sign, digits = digits[:1], digits[1:]
			}
			return strVal(sign + pad(digits, width-len(sign), '0', '>', '>')), nil
		}),

		"split":  meth("sep=, maxsplit=", func(v *value, a []*value) (*value, error) { return split(v.s, a, false) }),
		"rsplit": meth("sep=, maxsplit=", func(v *value, a []*value) (*value, error) { return split(v.s, a, true) }),
		"splitlines": meth("keepends=", func(v *value, a []*value) (*value, error) {
			return listVal(strVals(splitLines(v.s, a[0] != nil && truth(a[0])))), nil
		}),
		"join": meth("iterable, /", func(v *value, a []*value) (*value, error) {
			items, err := collect(a[0])
			if err != nil {
				return nil, err
			}
			parts, size := make([]string, len(items)), 0
			for i, item := range items {
				if parts[i], err = wantStr(item, "every item of join()"); err != nil {
					return nil, err
				}
				size += len(v.s) + len(item.s)
			}
			if err := room(size, 1); err != nil {
				return nil, err
			}
			return strVal(strings.Join(parts, v.s)), nil
		}),
		"replace": meth("old, new, count=, /", func(v *value, a []*value) (*value, error) {
			old, err := wantStr(a[0], "replace() argument 1")
			if err != nil {
				return nil, err
			}
			with, err := wantStr(a[1], "replace() argument 2")
			if err != nil {
				return nil, err
			}
			count, err := optInt(a[2], -1, "count")
			if err != nil {
				return nil, err
			}
			if grow := len(with) - len(old); grow > 0 && len(v.s) > 1024 {
				if err := room(strings.Count(v.s, old), grow); err != nil {
					return nil, err
				}
			}
			return strVal(strings.Replace(v.s, old, with, count)), nil
		}),
		"count": meth("sub, start=, end=, /", func(v *value, a []*value) (*value, error) {
			sub, err := wantStr(a[0], "count() argument")
			if err != nil {
				return nil, err
			}
			t := textOf(v)
			i, j, err := bounds(t.len(), a[1], a[2])
			if err != nil || i > j {
				return intVal(0), err
			}
			return intVal(int64(strings.Count(t.slice(i, j), sub))), nil
		}),
		"expandtabs": meth("tabsize=", func(v *value, a []*value) (*value, error) {
			size, err := optInt(a[0], 8, "tabsize")
			if err != nil {
				return nil, err
			}
			if err := room(strings.Count(v.s, "\t"), max(size, 0)); err != nil {
				return nil, err
			}
			var b strings.Builder
			col := 0
			for _, r := range v.s {
				switch {
				case r == '\t' && size <= 0:
				case r == '\t':
					n := size - col%size
					b.WriteString(strings.Repeat(" ", n))
					col += n
				default:
					b.WriteRune(r)
					if col++; r == '\n' || r == '\r' {
						col = 0
					}
				}
			}
			return strVal(b.String()), nil
		}),
		"format": meth("*args, **kwargs", func(v *value, a []*value) (*value, error) {
			s, err := strFormat(v.s, a[0].list, a[1].table())
			return strVal(s), err
		}),
	}
}

// isSpace is str.isspace, which knows more characters than unicode.IsSpace.
func isSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// upper and lower know the rare characters that become two or that depend on
// their place in a word.
func upper(s string) string {
	if isASCII(s) {
		return strings.ToUpper(s)
	}
	return cases.Upper(language.Und).String(s)
}

func lower(s string) string {
	if isASCII(s) {
		return strings.ToLower(s)
	}
	return cases.Lower(language.Und).String(s)
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func hasCase(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }

// titleCase makes the first character upper case, and every other one lower
// case unless starts says that a new word begins after prev.
func titleCase(s string, starts func(prev rune) bool) string {
	var out strings.Builder
	word := 0 // where the lower case part of the current word starts
	prev := rune(-1)
	for i, r := range s {
		if prev < 0 || starts(prev) {
			out.WriteString(lower(s[word:i]))
			word = i + utf8.RuneLen(r)
			if t := unicode.ToTitle(r); t != r || !unicode.IsLower(r) {
				out.WriteRune(t)
			} else { // ß becomes Ss
				up := []rune(upper(string(r)))
				out.WriteString(string(up[:1]) + lower(string(up[1:])))
			}
		}
		prev = r
	}
	return out.String() + lower(s[min(word, len(s)):])
}

func strVals(parts []string) []*value {
	out := make([]*value, len(parts))
	for i, p := range parts {
		out[i] = strVal(p)
	}
	return out
}

func split(s string, a []*value, fromRight bool) (*value, error) {
	left, err := optInt(a[1], -1, "maxsplit")
	if err != nil {
		return nil, err
	}
	var parts []string
	if a[0] == nil || a[0].k == vNone {
		words := strings.FieldsFunc(s, isSpace)
		if left < 0 || left >= len(words) {
			return listVal(strVals(words)), nil
		}
		// The last piece keeps the text as it is, spaces included.
		if fromRight {
			for i := range left {
				s = strings.TrimSuffix(strings.TrimRightFunc(s, isSpace), words[len(words)-1-i])
			}
			parts = append(parts, strings.TrimRightFunc(s, isSpace))
			return listVal(strVals(append(parts, words[len(words)-left:]...))), nil
		}
		for i := range left {
			s = strings.TrimPrefix(strings.TrimLeftFunc(s, isSpace), words[i])
		}
		return listVal(strVals(append(words[:left:left], strings.TrimLeftFunc(s, isSpace)))), nil
	}
	sep, err := wantStr(a[0], "separator")
	if err != nil {
		return nil, err
	}
	if sep == "" {
		return nil, py("ValueError", "empty separator")
	}
	if left < 0 {
		return listVal(strVals(strings.Split(s, sep))), nil
	}
	if !fromRight {
		return listVal(strVals(strings.SplitN(s, sep, min(left, len(s))+1))), nil
	}
	for ; left > 0; left-- {
		i := strings.LastIndex(s, sep)
		if i < 0 {
			break
		}
		parts = append(parts, s[i+len(sep):])
		s = s[:i]
	}
	parts = append(parts, s)
	slices.Reverse(parts)
	return listVal(strVals(parts)), nil
}

func splitLines(s string, keep bool) []string {
	out := []string{}
	for s != "" {
		end, size := len(s), 0
		if i := strings.IndexAny(s, "\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029"); i >= 0 {
			_, size = utf8.DecodeRuneInString(s[i:])
			if strings.HasPrefix(s[i:], "\r\n") {
				size = 2
			}
			end = i
		}
		if keep {
			out = append(out, s[:end+size])
		} else {
			out = append(out, s[:end])
		}
		s = s[end+size:]
	}
	return out
}
