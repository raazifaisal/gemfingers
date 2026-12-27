package codemode

import (
	"fmt"
	"strings"
)

// Validate rejects imports, dunder names, and private attributes before execution.
// The messages match the Python worker.
func Validate(code string) error {
	return validateSource(code, 1, 0)
}

// validateFields looks into the expressions of an f-string, also those inside a
// format spec.
func validateFields(pieces []fpiece, line, depth int) error {
	for _, p := range pieces {
		if p.expr != "" {
			if err := validateSource("("+p.expr+")", line, depth+1); err != nil {
				return err
			}
		}
		if err := validateFields(p.spec, line, depth); err != nil {
			return err
		}
	}
	return nil
}

func validateSource(code string, line, depth int) error {
	if depth > maxFStrings {
		return errFStringDepth
	}
	toks, err := lexAll(code, line)
	if err != nil {
		return err
	}
	for i, tok := range toks {
		if err := validateFields(tok.f, tok.line, depth); err != nil {
			return err
		}
		if tok.k != tkIdent {
			continue
		}
		if tok.lit == "import" {
			return fmt.Errorf("imports are not allowed in execute; use tools.*, json, or re instead")
		}
		if tok.lit == "from" {
			for j := i + 1; j < len(toks); j++ {
				if toks[j].k == tkNL || toks[j].k == tkIndent || toks[j].k == tkDedent {
					continue
				}
				if toks[j].k == tkIdent && toks[j].lit == "import" {
					return fmt.Errorf("imports are not allowed in execute; use tools.*, json, or re instead")
				}
				break
			}
		}
		if strings.HasPrefix(tok.lit, "_") && i > 0 && toks[i-1].k == tkOp && toks[i-1].lit == "." {
			return fmt.Errorf("access to private attribute '%s' is not allowed in execute", tok.lit)
		}
		if strings.HasPrefix(tok.lit, "__") {
			if i > 0 && toks[i-1].k == tkIdent && toks[i-1].lit == "def" {
				return fmt.Errorf("dunder function name '%s' is not allowed in execute", tok.lit)
			}
			if i > 0 && toks[i-1].k == tkIdent && toks[i-1].lit == "class" {
				return fmt.Errorf("dunder class name '%s' is not allowed in execute", tok.lit)
			}
			return fmt.Errorf("access to dunder name '%s' is not allowed in execute", tok.lit)
		}
	}
	return nil
}

// Exec runs a restricted Python body. call handles await tools.*.
func Exec(code string, call func(name string, args map[string]any) (map[string]any, error)) (any, error) {
	return ExecLogged(code, call, nil)
}

// ExecLogged is Exec plus the print() log hook used by the worker.
func ExecLogged(code string, call func(name string, args map[string]any) (map[string]any, error), log func(string)) (any, error) {
	return ExecWithHost(code, call, nil, log)
}

// ExecWithHost runs a restricted Python body with tool, session memory, and log hooks.
func ExecWithHost(
	code string,
	call func(name string, args map[string]any) (map[string]any, error),
	mem func(op, key, rawJSON string) (string, bool, error),
	log func(string),
) (any, error) {
	if err := Validate(code); err != nil {
		return nil, err
	}
	result, err := run(code, host{call: call, mem: mem, log: log})
	if err != nil {
		return nil, err
	}
	// A result has to be JSON. This also refuses endless nesting.
	if _, err := dumpJSON(result); err != nil {
		return nil, err
	}
	return goValue(result), nil
}

// execJSON returns the result as JSON, which keeps large ints exact.
func execJSON(code string, h host) (string, error) {
	if err := Validate(code); err != nil {
		return "", err
	}
	result, err := run(code, h)
	if err != nil {
		return "", err
	}
	return dumpJSON(result)
}

func run(code string, h host) (*value, error) {
	body, names, err := parse(code)
	if err != nil {
		return nil, err
	}
	return evalProgram(body, names, h)
}
