package codemode

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func jsonModule() *value {
	return moduleVal("json",
		fn("loads", "s", func(a []*value) (*value, error) {
			s, err := wantStr(a[0], "the JSON object")
			if err != nil {
				return nil, err
			}
			return loadJSON(s)
		}),
		fn("dumps", "obj, *, ensure_ascii=, allow_nan=, indent=, separators=, default=, sort_keys=", func(a []*value) (*value, error) {
			w := jsonWriter{comma: ", ", colon: ": ", nan: a[2] == nil || truth(a[2]), wide: a[1] != nil && !truth(a[1])}
			w.sort = a[6] != nil && truth(a[6])
			if a[3] != nil && a[3].k != vNone {
				w.lines, w.comma = true, ","
				if w.indent = a[3].s; a[3].k != vStr {
					n, err := wantInt(a[3], "indent")
					if err != nil {
						return nil, err
					}
					if err := room(n, 1); err != nil {
						return nil, err
					}
					w.indent = strings.Repeat(" ", max(n, 0))
				}
			}
			if a[4] != nil && a[4].k != vNone {
				seps, err := collect(a[4])
				if err != nil {
					return nil, err
				}
				if len(seps) != 2 || seps[0].k != vStr || seps[1].k != vStr {
					return nil, py("ValueError", "separators must be two strings, like (',', ':')")
				}
				w.comma, w.colon = seps[0].s, seps[1].s
			}
			if a[5] != nil && a[5].k != vNone {
				w.other = a[5]
			}
			if err := w.write(a[0], 1); err != nil {
				return nil, err
			}
			return strVal(w.String()), nil
		}),
		typeVal("JSONDecodeError"),
	)
}

// dumpJSON is the compact form that leaves the worker.
func dumpJSON(v *value) (string, error) {
	w := jsonWriter{comma: ",", colon: ":", wide: true}
	err := w.write(v, 1)
	return w.String(), err
}

type jsonWriter struct {
	strings.Builder
	comma, colon, indent string
	lines                bool // indent was given
	nan                  bool // write nan and inf the way Python does
	wide                 bool // keep characters outside ASCII
	sort                 bool
	other                *value // called for values that JSON does not have
	open                 []*value
}

func (w *jsonWriter) newline(depth int) {
	if w.lines {
		w.WriteByte('\n')
		for range depth {
			w.WriteString(w.indent)
		}
	}
}

func (w *jsonWriter) write(v *value, depth int) error {
	if err := tooDeep(depth); err != nil {
		return err
	}
	switch v.k {
	case vNone:
		w.WriteString("null")
	case vBool:
		fmt.Fprint(w, v.i != 0)
	case vInt:
		w.WriteString(intText(v, 10))
	case vFloat:
		if math.IsNaN(v.f) || math.IsInf(v.f, 0) {
			if !w.nan {
				return py("ValueError", "Out of range float values are not JSON compliant: %s", floatRepr(v.f))
			}
			w.WriteString(map[string]string{"nan": "NaN", "inf": "Infinity", "-inf": "-Infinity"}[floatRepr(v.f)])
			return nil
		}
		w.WriteString(floatRepr(v.f))
	case vStr:
		w.quote(v.s)
	case vList, vTuple, vDict:
		for _, o := range w.open {
			if o == v {
				return py("ValueError", "Circular reference detected")
			}
		}
		w.open = append(w.open, v)
		defer func() { w.open = w.open[:len(w.open)-1] }()
		if v.k == vDict {
			return w.dict(v.table(), depth)
		}
		if len(v.list) == 0 {
			w.WriteString("[]")
			return nil
		}
		w.WriteByte('[')
		for i, item := range v.list {
			if i > 0 {
				w.WriteString(w.comma)
			}
			w.newline(depth)
			if err := w.write(item, depth+1); err != nil {
				return err
			}
		}
		w.newline(depth - 1)
		w.WriteByte(']')
	default:
		if w.other != nil {
			got, err := callVal(w.other, []*value{v}, nil)
			if err != nil {
				return err
			}
			return w.write(got, depth+1)
		}
		return py("TypeError", "Object of type %s is not JSON serializable; convert it first, for example with list() or str()", typeName(v))
	}
	return nil
}

func (w *jsonWriter) dict(t *table, depth int) error {
	if t.len() == 0 {
		w.WriteString("{}")
		return nil
	}
	rows := t.copy().rows
	if w.sort {
		var failed error
		sort.SliceStable(rows, func(i, j int) bool {
			less, err := ordered("<", rows[i].k, rows[j].k, 0)
			if err != nil {
				failed = err
			}
			return less
		})
		if failed != nil {
			return failed
		}
	}
	w.WriteByte('{')
	for i, r := range rows {
		key, err := jsonKey(r.k)
		if err != nil {
			return err
		}
		if i > 0 {
			w.WriteString(w.comma)
		}
		w.newline(depth)
		w.quote(key)
		w.WriteString(w.colon)
		if err := w.write(r.v, depth+1); err != nil {
			return err
		}
	}
	w.newline(depth - 1)
	w.WriteByte('}')
	return nil
}

func jsonKey(k *value) (string, error) {
	switch k.k {
	case vStr:
		return k.s, nil
	case vNone:
		return "null", nil
	case vBool:
		return fmt.Sprint(k.i != 0), nil
	case vInt, vFloat:
		return repr(k)
	}
	return "", py("TypeError", "keys must be str, int, float, bool or None, not %s", typeName(k))
}

func (w *jsonWriter) quote(s string) {
	w.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			w.WriteByte('\\')
			w.WriteRune(r)
		case r == '\b':
			w.WriteString(`\b`)
		case r == '\f':
			w.WriteString(`\f`)
		case r == '\n':
			w.WriteString(`\n`)
		case r == '\r':
			w.WriteString(`\r`)
		case r == '\t':
			w.WriteString(`\t`)
		case r >= 0x20 && (r < 0x7f || w.wide):
			w.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(w, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(w, `\u%04x`, r)
		}
	}
	w.WriteByte('"')
}

func loadJSON(s string) (*value, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	v, err := readJSON(dec, 0)
	if err == nil && loneSurrogate(v, s) {
		err = fmt.Errorf("half of a surrogate pair, which execute cannot store")
	}
	if err == nil {
		if _, more := dec.Token(); more != io.EOF {
			err = fmt.Errorf("extra data")
		}
	}
	if exc, ok := err.(*pyExc); ok {
		return nil, exc
	}
	if err != nil {
		at := min(int(dec.InputOffset()), len(s))
		return nil, py("JSONDecodeError", "not valid JSON near line %d (char %d): %v", 1+strings.Count(s[:at], "\n"), utf8.RuneCountInString(s[:at]), err)
	}
	return v, nil
}

func readJSON(dec *json.Decoder, depth int) (*value, error) {
	if err := tooDeep(depth); err != nil {
		return nil, err
	}
	tok, err := dec.Token()
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '[' {
			items := []*value{}
			for dec.More() {
				item, err := readJSON(dec, depth+1)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			_, err := dec.Token()
			return listVal(items), err
		}
		d := &table{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			item, err := readJSON(dec, depth+1)
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			_ = d.set(strVal(name), item) // a str always has a hash
		}
		_, err := dec.Token()
		return dictVal(d), err
	case string:
		return strVal(t), nil
	case bool:
		return boolVal(t), nil
	case json.Number:
		if strings.ContainsAny(string(t), ".eE") {
			f, _ := t.Float64() // out of range gives inf, as in Python
			return floatVal(f), nil
		}
		b, ok := new(big.Int), false
		if len(t) <= maxIntBits/2 {
			_, ok = b.SetString(string(t), 10)
		}
		if !ok {
			return nil, tooBig()
		}
		return bigVal(b)
	}
	return none, nil
}

// loneSurrogate reports that Go replaced an escape like "\ud800" by U+FFFD.
func loneSurrogate(v *value, source string) bool {
	const replaced = "\ufffd"
	if !strings.Contains(source, `\ud`) && !strings.Contains(source, `\uD`) {
		return false
	}
	out, _ := dumpJSON(v)
	return strings.Contains(out, replaced) && !strings.Contains(source, replaced) && !strings.Contains(strings.ToLower(source), `\ufffd`)
}
