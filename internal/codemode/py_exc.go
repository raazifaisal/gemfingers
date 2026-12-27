package codemode

import "fmt"

// pyExc is a Python exception. Errors of any other Go type cannot be caught by
// the script.
type pyExc struct {
	typ  string
	args []*value
	line int // where it was raised, 0 when not known yet
}

func py(typ, format string, a ...any) *pyExc {
	return &pyExc{typ: typ, args: []*value{strVal(fmt.Sprintf(format, a...))}}
}

func keyError(k *value) *pyExc { return &pyExc{typ: "KeyError", args: []*value{k}} }

// message is str(e).
func (e *pyExc) message() string {
	var text string
	var err error
	switch {
	case len(e.args) == 0:
		return ""
	case len(e.args) > 1:
		text, err = repr(tupleVal(e.args))
	case e.typ == "KeyError":
		text, err = repr(e.args[0])
	default:
		text, err = str(e.args[0])
	}
	if err != nil {
		return "<message is nested too deeply>"
	}
	return text
}

func (e *pyExc) Error() string {
	text := e.typ
	if msg := e.message(); msg != "" {
		text += ": " + msg
	}
	if e.line > 0 {
		text += fmt.Sprintf(" (line %d)", e.line)
	}
	return text
}

// typeParent is the class tree of the types a script can name.
var typeParent = map[string]string{
	"bool": "int",

	"BaseException":       "object",
	"Exception":           "BaseException",
	"ArithmeticError":     "Exception",
	"AssertionError":      "Exception",
	"AttributeError":      "Exception",
	"IndexError":          "LookupError",
	"JSONDecodeError":     "ValueError",
	"KeyError":            "LookupError",
	"LookupError":         "Exception",
	"MemoryError":         "Exception",
	"NameError":           "Exception",
	"NotImplementedError": "RuntimeError",
	"OSError":             "Exception",
	"OverflowError":       "ArithmeticError",
	"RecursionError":      "RuntimeError",
	"RuntimeError":        "Exception",
	"StopIteration":       "Exception",
	"SyntaxError":         "Exception",
	"TimeoutError":        "OSError",
	"TypeError":           "Exception",
	"UnboundLocalError":   "NameError",
	"ValueError":          "Exception",
	"ZeroDivisionError":   "ArithmeticError",
	"error":               "Exception", // re.error
}

func isSubtype(typ, want string) bool {
	for typ != "" {
		if typ == want {
			return true
		}
		typ = typeParent[typ]
	}
	return want == "object"
}

// isinstance also serves except clauses, which match the same way.
func isinstance(typ string, class *value) (bool, error) {
	if class.k == vTuple {
		for _, c := range class.list {
			if ok, err := isinstance(typ, c); ok || err != nil {
				return ok, err
			}
		}
		return false, nil
	}
	if b, ok := class.x.(*builtin); ok && b.typ != "" {
		return isSubtype(typ, b.typ), nil
	}
	return false, py("TypeError", "expected a type or a tuple of types, not %s", typeName(class))
}
