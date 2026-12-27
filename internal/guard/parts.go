package guard

import "strings"

// part is one command of a command line, or an operator between two of them.
type part struct {
	op         string // "&&", "||", "|", "&", ";" (also for a new line), "(", or ")".
	words      []string
	start, end int
	toFile     bool     // It reads or writes a file other than /dev/null.
	over       []string // The files that it writes from their start, as in "> file".
}

// splitParts splits a command line and keeps the operators, which pipelines
// drops. A quoted ";" is a word here. It gives up at everything that it does not
// follow exactly, such as here documents, functions, and arrays.
func splitParts(command string) ([]part, bool) {
	var parts []part
	depth, open := 0, false // open: the last part is a command that can still grow.
	grow := func(start int) *part {
		if !open {
			parts, open = append(parts, part{start: start}), true
		}
		return &parts[len(parts)-1]
	}
	for i := 0; i < len(command); {
		switch ch := command[i]; {
		case ch == ' ' || ch == '\t':
			i++
		case strings.HasPrefix(command[i:], "\\\n"):
			i += 2
		case ch == '#':
			for i < len(command) && command[i] != '\n' {
				i++
			}
		case ch == '<' || ch == '>' || strings.HasPrefix(command[i:], "&>"):
			end, file, over, ok := redirect(command, i)
			if !ok {
				return nil, false
			}
			p := grow(i)
			p.end, p.toFile = end, p.toFile || file
			if over != "" {
				p.over = append(p.over, over)
			}
			i = end
		case strings.IndexByte("\n;&|()", ch) >= 0:
			op := command[i : i+1]
			for _, long := range []string{"&&", "||", ";;", "|&"} {
				if strings.HasPrefix(command[i:], long) {
					op = long
				}
			}
			i += len(op)
			switch op {
			case "\n":
				if !open && len(parts) > 0 && strings.Contains("&&||", parts[len(parts)-1].op) {
					continue // The command goes on in the next line.
				}
				op = ";"
			case "|&":
				op = "|"
			case "(":
				depth++
				if open {
					return nil, false
				}
			case ")":
				depth--
			}
			if op == ";;" || depth < 0 {
				return nil, false
			}
			parts, open = append(parts, part{op: op}), false
		default:
			word, end, ok := readWord(command, i)
			if !ok {
				return nil, false
			}
			p := grow(i)
			p.end = end
			if end == len(command) || !strings.ContainsRune("<>", rune(command[end])) || strings.Trim(word, "0123456789") != "" {
				p.words = append(p.words, word)
			} // Else it is the number of a redirect, as in 2>file.
			i = end
		}
	}
	return parts, depth == 0
}

// redirect reads an operator such as ">" and its target. file is false when it
// goes to /dev/null or to another output. over is the file when it does not only add to it.
func redirect(command string, i int) (end int, file bool, over string, ok bool) {
	start := i
	for i < len(command) && strings.IndexByte("<>&|", command[i]) >= 0 {
		i++
	}
	op := command[start:i]
	for i < len(command) && (command[i] == ' ' || command[i] == '\t') {
		i++
	}
	if strings.Contains(op, "<<") || i == len(command) || strings.IndexByte("\n;()#", command[i]) >= 0 {
		return 0, false, "", false
	}
	target, end, ok := readWord(command, i)
	other := strings.HasSuffix(op, "&") && strings.Trim(target, "0123456789-") == ""
	file = target != "/dev/null" && !other
	if file && strings.Contains(op, ">") && !strings.Contains(op, ">>") {
		over = target
	}
	return end, file, over, ok
}

// readWord reads one word without its quotes. "$" and "`" stay in the text, also
// when they are quoted, so that nobody takes the word for a plain name.
func readWord(command string, i int) (word string, end int, ok bool) {
	var out strings.Builder
	quoted := false // Between double quotes.
	for i < len(command) {
		ch := command[i]
		switch {
		case ch == '\r':
			return "", 0, false
		case ch == '"':
			quoted = !quoted
			i++
		case ch == '\'' && !quoted:
			length := strings.IndexByte(command[i+1:], '\'')
			if length < 0 {
				return "", 0, false
			}
			out.WriteString(command[i+1 : i+1+length])
			i += length + 2
		case ch == '\\':
			if i+1 == len(command) {
				return "", 0, false
			}
			if next := command[i+1]; next != '\n' {
				if quoted && strings.IndexByte("$`\"\\", next) < 0 {
					out.WriteByte(ch)
				}
				out.WriteByte(next)
			}
			i += 2
		case ch == '`' || ch == '$' && i+1 < len(command) && strings.IndexByte("({'\"", command[i+1]) >= 0:
			text, stop, ok := expansion(command, i, quoted)
			if !ok {
				return "", 0, false
			}
			out.WriteString(text)
			i = stop
		case !quoted && strings.IndexByte(" \t\n;&|()<>", ch) >= 0:
			return out.String(), i, true
		default:
			out.WriteByte(ch)
			i++
		}
	}
	return out.String(), i, !quoted
}

// expansion copies `…`, $(…), or ${…} as it is. The name of the present folder,
// $(pwd), becomes ${PWD}.
func expansion(command string, i int, quoted bool) (text string, end int, ok bool) {
	var inner string
	var err error
	switch {
	case command[i] == '`':
		inner, end, err = readBacktick(command, i+1, quoted)
	case command[i+1] == '(':
		inner, end, err = readDollarParen(command, i+2)
	case command[i+1] == '{':
		length := strings.IndexByte(command[i:], '}')
		if length < 0 || strings.ContainsAny(command[i+2:i+length], "{\"'`\\\n") {
			return "", 0, false
		}
		return command[i : i+length+1], i + length + 1, true
	case quoted && command[i+1] == '"': // "…$" is a normal sign at the end.
		return "$", i + 1, true
	default: // $'…' and $"…"
		return "", 0, false
	}
	if strings.TrimSpace(inner) == "pwd" {
		return "${PWD}", end, err == nil
	}
	return "$(" + strings.TrimSpace(inner) + ")", end, err == nil
}
