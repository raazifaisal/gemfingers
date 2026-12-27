package codemode

import (
	"math"
	"math/big"
	"strconv"
	"strings"
)

// Numbers. An int stays an int64 while it fits and becomes a big.Int when it
// does not, so no result ever wraps around.

func bigOf(v *value) *big.Int {
	if b, ok := v.x.(*big.Int); ok {
		return b
	}
	return big.NewInt(v.i)
}

func bigVal(b *big.Int) (*value, error) {
	if b.IsInt64() {
		return intVal(b.Int64()), nil
	}
	if b.BitLen() > maxIntBits {
		return nil, tooBig()
	}
	return &value{k: vInt, x: b}, nil
}

func tooBig() error {
	return py("OverflowError", "the integer needs more than %d bits, the limit in execute", maxIntBits)
}

func intText(v *value, base int) string {
	if b, ok := v.x.(*big.Int); ok {
		return b.Text(base)
	}
	return strconv.FormatInt(v.i, base)
}

func asFloat(v *value) (float64, error) {
	if v.k == vFloat {
		return v.f, nil
	}
	b, ok := v.x.(*big.Int)
	if !ok {
		return float64(v.i), nil
	}
	f, _ := new(big.Float).SetInt(b).Float64()
	if math.IsInf(f, 0) {
		return 0, py("OverflowError", "int too large to convert to float")
	}
	return f, nil
}

// floatToInt drops the fraction, like int(f).
func floatToInt(f float64) (*value, error) {
	switch {
	case math.IsNaN(f):
		return nil, py("ValueError", "cannot convert float NaN to integer")
	case math.IsInf(f, 0):
		return nil, py("OverflowError", "cannot convert float infinity to integer")
	case math.Abs(f) < 1<<62:
		return intVal(int64(f)), nil
	}
	b, _ := big.NewFloat(f).Int(nil)
	return bigVal(b)
}

// numOrder returns -1, 0, or 1, and 2 when one side is nan. It is exact: an int
// is not rounded to a float first.
func numOrder(l, r *value) int {
	if isInt(l) && isInt(r) {
		if l.x != nil || r.x != nil {
			return bigOf(l).Cmp(bigOf(r))
		}
		return compare(l.i, r.i)
	}
	if math.IsNaN(l.f) || math.IsNaN(r.f) {
		return 2
	}
	if l.k == vFloat && r.k == vFloat {
		return compare(l.f, r.f)
	}
	exact := func(v *value) *big.Float {
		if v.k == vFloat {
			return big.NewFloat(v.f)
		}
		return new(big.Float).SetInt(bigOf(v))
	}
	return exact(l).Cmp(exact(r))
}

func compare[T int64 | float64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// arith applies a binary operator to two numbers. It returns nil, nil for an
// operator that they do not have, like 1.5 & 1.
func arith(op string, l, r *value) (*value, error) {
	if l.k == vFloat || r.k == vFloat {
		a, err := asFloat(l)
		if err != nil {
			return nil, err
		}
		b, err := asFloat(r)
		if err != nil {
			return nil, err
		}
		return floatArith(op, a, b)
	}
	if l.k == vBool && r.k == vBool && (op == "&" || op == "|" || op == "^") {
		return boolVal(smallArith(op, l.i, r.i).i != 0), nil
	}
	if l.x == nil && r.x == nil {
		if v := smallArith(op, l.i, r.i); v != nil {
			return v, nil
		}
	}
	return bigArith(op, bigOf(l), bigOf(r))
}

// smallArith returns nil when the result does not fit or needs another look.
func smallArith(op string, a, b int64) *value {
	switch op {
	case "+":
		if c := a + b; (c > a) == (b > 0) {
			return intVal(c)
		}
	case "-":
		if c := a - b; (c < a) == (b > 0) {
			return intVal(c)
		}
	case "*":
		if a == 0 || b == 0 {
			return intVal(0)
		}
		if c := a * b; c/b == a && a != math.MinInt64 && b != math.MinInt64 {
			return intVal(c)
		}
	case "//":
		if b > 0 || b < -1 {
			q := a / b
			if a%b != 0 && (a < 0) != (b < 0) {
				q--
			}
			return intVal(q)
		}
	case "%":
		if b > 0 || b < -1 {
			m := a % b
			if m != 0 && (m < 0) != (b < 0) {
				m += b
			}
			return intVal(m)
		}
	case "&":
		return intVal(a & b)
	case "|":
		return intVal(a | b)
	case "^":
		return intVal(a ^ b)
	case ">>":
		if b >= 0 {
			return intVal(a >> min(b, 63))
		}
	case "<<":
		if b >= 0 && b < 63 && a<<b>>b == a {
			return intVal(a << b)
		}
	}
	return nil
}

func bigArith(op string, a, b *big.Int) (*value, error) {
	c := new(big.Int)
	switch op {
	case "+":
		c.Add(a, b)
	case "-":
		c.Sub(a, b)
	case "*":
		if a.BitLen()+b.BitLen() > maxIntBits+1 {
			return nil, tooBig()
		}
		c.Mul(a, b)
	case "/":
		return intDivide(a, b)
	case "//", "%":
		if b.Sign() == 0 {
			return nil, py("ZeroDivisionError", "integer division or modulo by zero")
		}
		m := new(big.Int)
		c.QuoRem(a, b, m)
		if m.Sign() != 0 && m.Sign() != b.Sign() {
			c.Sub(c, big.NewInt(1))
			m.Add(m, b)
		}
		if op == "%" {
			c = m
		}
	case "**":
		return intPower(a, b)
	case "&":
		c.And(a, b)
	case "|":
		c.Or(a, b)
	case "^":
		c.Xor(a, b)
	case "<<", ">>":
		switch {
		case b.Sign() < 0:
			return nil, py("ValueError", "negative shift count")
		case a.Sign() == 0:
		case op == ">>" && (!b.IsInt64() || b.Int64() > int64(a.BitLen())):
			c.SetInt64(int64(min(a.Sign(), 0)))
		case op == ">>":
			c.Rsh(a, uint(b.Int64()))
		case !b.IsInt64() || b.Int64() > maxIntBits:
			return nil, tooBig()
		default:
			c.Lsh(a, uint(b.Int64()))
		}
	default:
		return nil, nil
	}
	return bigVal(c)
}

// intDivide rounds once, also when the ints do not fit a float.
func intDivide(a, b *big.Int) (*value, error) {
	if b.Sign() == 0 {
		return nil, py("ZeroDivisionError", "division by zero")
	}
	if a.Sign() == 0 {
		return floatVal(math.Copysign(0, float64(b.Sign()))), nil
	}
	f, _ := new(big.Rat).SetFrac(a, b).Float64()
	if math.IsInf(f, 0) {
		return nil, py("OverflowError", "integer division result too large for a float")
	}
	return floatVal(f), nil
}

func intPower(a, b *big.Int) (*value, error) {
	if b.Sign() < 0 {
		x, err := asFloat(&value{k: vInt, x: a})
		if err != nil {
			return nil, err
		}
		y, err := asFloat(&value{k: vInt, x: b})
		if err != nil {
			return nil, err
		}
		return floatPower(x, y)
	}
	if n := int64(a.BitLen()) - 1; n > 0 && (!b.IsInt64() || b.Int64() > maxIntBits/n) {
		return nil, tooBig()
	}
	return bigVal(new(big.Int).Exp(a, b, nil))
}

// powerMod is pow(a, b, m).
func powerMod(a, b, m *value) (*value, error) {
	if !isInt(a) || !isInt(b) || !isInt(m) {
		return nil, py("TypeError", "pow() 3rd argument not allowed unless all arguments are integers")
	}
	base, exp, mod := bigOf(a), bigOf(b), bigOf(m)
	if mod.Sign() == 0 {
		return nil, py("ValueError", "pow() 3rd argument cannot be 0")
	}
	abs := new(big.Int).Abs(mod)
	c := new(big.Int)
	if exp.Sign() < 0 {
		if c.ModInverse(base, abs) == nil {
			return nil, py("ValueError", "base is not invertible for the given modulus")
		}
		base, exp, c = c, new(big.Int).Neg(exp), new(big.Int)
	}
	c.Exp(base, exp, abs)
	return bigArith("%", c, mod)
}

func floatArith(op string, a, b float64) (*value, error) {
	switch op {
	case "+":
		return floatVal(a + b), nil
	case "-":
		return floatVal(a - b), nil
	case "*":
		return floatVal(a * b), nil
	case "/":
		if b == 0 {
			return nil, py("ZeroDivisionError", "float division by zero")
		}
		return floatVal(a / b), nil
	case "//", "%":
		if b == 0 {
			return nil, py("ZeroDivisionError", "float modulo or floor division by zero")
		}
		q, m := floatDivmod(a, b)
		if op == "//" {
			return floatVal(q), nil
		}
		return floatVal(m), nil
	case "**":
		return floatPower(a, b)
	}
	return nil, nil
}

// floatDivmod follows CPython step by step, so the last digit agrees.
func floatDivmod(a, b float64) (float64, float64) {
	mod := math.Mod(a, b)
	div := (a - mod) / b
	if mod == 0 {
		mod = math.Copysign(0, b)
	} else if (b < 0) != (mod < 0) {
		mod += b
		div--
	}
	if div == 0 {
		return math.Copysign(0, a/b), mod
	}
	floor := math.Floor(div)
	if div-floor > 0.5 {
		floor++
	}
	return floor, mod
}

func floatPower(x, y float64) (*value, error) {
	whole := y == math.Trunc(y)
	finite := !math.IsInf(x, 0) && !math.IsNaN(x)
	if x == 0 && y < 0 {
		return nil, py("ZeroDivisionError", "0.0 cannot be raised to a negative power")
	}
	if x < 0 && finite && !whole && !math.IsNaN(y) {
		return nil, py("ValueError", "a negative number to a fractional power is a complex number, which execute does not support")
	}
	var z float64
	if whole && finite && math.Abs(y) < 1<<31 {
		z = wholePower(x, int64(y))
	} else {
		z = math.Pow(x, y)
	}
	if math.IsInf(z, 0) && finite && !math.IsInf(y, 0) {
		return nil, py("OverflowError", "the result of ** is too large for a float")
	}
	return floatVal(z), nil
}

// wholePower rounds once at the end; math.Pow can be off in the last digit.
func wholePower(x float64, n int64) float64 {
	const precision = 160
	result := new(big.Float).SetPrec(precision).SetInt64(1)
	base := new(big.Float).SetPrec(precision).SetFloat64(x)
	for left := max(n, -n); left > 0; left >>= 1 {
		if left&1 == 1 {
			result.Mul(result, base)
		}
		base.Mul(base, base)
	}
	if n < 0 {
		result.Quo(big.NewFloat(1), result)
	}
	f, _ := result.Float64()
	return f
}

func roundNumber(v, digits *value) (*value, error) {
	if !isNum(v) {
		return nil, py("TypeError", "type %s doesn't define __round__ method", typeName(v))
	}
	if digits == nil || digits.k == vNone {
		if v.k == vFloat {
			return floatToInt(math.RoundToEven(v.f))
		}
		return arith("+", v, intVal(0))
	}
	n, err := wantInt(digits, "ndigits")
	if err != nil {
		return nil, err
	}
	if v.k == vFloat {
		return roundFloat(v.f, n)
	}
	if n >= 0 {
		return arith("+", v, intVal(0))
	}
	b := bigOf(v)
	if n < -b.BitLen() {
		return intVal(0), nil
	}
	unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-n)), nil)
	return bigVal(roundTo(b, unit))
}

// roundTo rounds b to a multiple of unit, a tie to the even one.
func roundTo(b, unit *big.Int) *big.Int {
	q, m := new(big.Int).DivMod(b, unit, new(big.Int))
	twice := m.Lsh(m, 1).Cmp(unit)
	if twice > 0 || (twice == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}
	return q.Mul(q, unit)
}

func roundFloat(f float64, n int) (*value, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) || n > 323 {
		return floatVal(f), nil
	}
	if n < -308 {
		return floatVal(math.Copysign(0, f)), nil
	}
	if n < 0 {
		// A fraction is exact, so f is rounded once.
		sign := f
		r := new(big.Rat).SetFloat64(f)
		unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-n)), nil)
		num := roundTo(r.Num(), unit.Mul(unit, r.Denom()))
		f, _ := r.SetFrac(num, new(big.Int).Set(r.Denom())).Float64()
		if math.IsInf(f, 0) {
			return nil, py("OverflowError", "rounded value too large to represent")
		}
		return floatVal(math.Copysign(f, sign)), nil
	}
	out, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'f', n, 64), 64)
	return floatVal(out), nil
}

// parseInt reads the text of int(text, base). Base 0 reads a Python literal.
func parseInt(s string, base int) (*value, error) {
	digits := strings.TrimFunc(s, isSpace)
	neg := strings.HasPrefix(digits, "-")
	if neg || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}
	real := base
	if real == 0 {
		real = 10
	}
	if len(digits) > 1 && digits[0] == '0' {
		prefix := map[byte]int{'x': 16, 'o': 8, 'b': 2}[digits[1]|0x20]
		switch {
		case prefix != 0 && (base == 0 || base == prefix):
			real = prefix
			digits = strings.TrimPrefix(digits[2:], "_")
		case base == 0 && strings.Trim(digits, "0_") != "":
			digits = "" // 08 is not a literal
		}
	}
	if len(digits) > maxIntBits/2 {
		return nil, tooBig()
	}
	b, ok := new(big.Int), false
	if joined, fine := dropUnderscores(digits); fine && joined[0] != '-' && joined[0] != '+' {
		_, ok = b.SetString(joined, real)
	}
	if !ok {
		return nil, py("ValueError", "invalid literal for int() with base %d: %s", base, quotePy(s, false))
	}
	if neg {
		b.Neg(b)
	}
	return bigVal(b)
}

// dropUnderscores accepts one underscore between two digits.
func dropUnderscores(s string) (string, bool) {
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return "", false
	}
	return strings.ReplaceAll(s, "_", ""), true
}

func parseFloat(s string) (*value, error) {
	t := strings.ToLower(strings.TrimFunc(s, isSpace))
	parts := strings.FieldsFunc(t, func(r rune) bool { return strings.ContainsRune("+-.e", r) })
	for _, part := range parts {
		if _, ok := dropUnderscores(part); !ok {
			t = ""
		}
	}
	if !strings.ContainsAny(t, "xp") {
		f, err := strconv.ParseFloat(strings.ReplaceAll(t, "_", ""), 64)
		if err == nil || math.IsInf(f, 0) {
			return floatVal(f), nil
		}
	}
	return nil, py("ValueError", "could not convert string to float: %s", quotePy(s, false))
}

// floatRepr is the shortest text that reads back as f.
func floatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}
