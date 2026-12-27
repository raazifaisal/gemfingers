package guard

import (
	"regexp"
	"runtime"
	"strings"
)

// The rules in check.go read quotes, but not comments and here documents. There
// an apostrophe is normal text: "It's" in two notes hides every command between
// them. So this file takes both out of a line first.

type hereDoc struct {
	end   string
	plain bool // The end word has quotes, so the shell replaces nothing in the text.
	tabs  bool // "<<-" leaves out tabs at the start of a line.
	text  string
}

// splitHereDocs returns a script without its comments and here documents, also
// those inside $(…). When it cannot read the script to its end, the script stays
// as it is.
func splitHereDocs(command string) (rest string, docs []hereDoc) {
	s := &docScanner{text: command}
	if !s.script(false) {
		return command, nil
	}
	return s.out.String(), s.docs
}

type docScanner struct {
	text string
	at   int
	out  strings.Builder
	docs []hereDoc
	read int // So many of them have their text.
}

func (s *docScanner) has(prefix string) bool { return strings.HasPrefix(s.text[s.at:], prefix) }

func (s *docScanner) copyTo(end int) {
	s.out.WriteString(s.text[s.at:end])
	s.at = end
}

// script reads to the end, or inside $(…) to its ")".
func (s *docScanner) script(inside bool) bool {
	depth := 0
	for s.at < len(s.text) {
		ok := true
		switch ch := s.text[s.at]; {
		case ch == '#' && (s.at == 0 || strings.IndexByte(" \t\n;&|", s.text[s.at-1]) >= 0):
			for s.at < len(s.text) && s.text[s.at] != '\n' {
				s.at++
			}
		case s.has("<<<"):
			s.copyTo(s.at + 3)
		case s.has("<<"):
			ok = s.begin()
		case ch == '\n':
			s.copyTo(s.at + 1)
			for ; ok && s.read < len(s.docs); s.read++ {
				doc := &s.docs[s.read]
				doc.text, s.at, ok = doc.read(s.text, s.at)
			}
		case ch == ')' && inside && depth == 0:
			s.copyTo(s.at + 1)
			return true
		case ch == '(':
			depth++
			s.copyTo(s.at + 1)
		case ch == ')':
			depth--
			s.copyTo(s.at + 1)
		default:
			ok = s.quoted()
		}
		if !ok {
			return false
		}
	}
	return !inside
}

// begin reads "<<" and the end word. The text starts after this line.
func (s *docScanner) begin() bool {
	doc := hereDoc{tabs: s.has("<<-")}
	start := s.at + 2
	if doc.tabs {
		start++
	}
	for start < len(s.text) && (s.text[start] == ' ' || s.text[start] == '\t') {
		start++
	}
	word, end, ok := readWord(s.text, start)
	doc.end, doc.plain = word, strings.ContainsAny(s.text[start:max(start, end)], `'"\`)
	s.docs, s.at = append(s.docs, doc), end
	return ok && end > start
}

// quoted copies one character, or a whole part that is quoted or in $(…).
func (s *docScanner) quoted() bool {
	end, err := s.at+1, error(nil)
	switch ch := s.text[s.at]; {
	case ch == '\\':
		end = min(s.at+2, len(s.text))
	case ch == '\'':
		length := strings.IndexByte(s.text[end:], ch)
		if length < 0 {
			return false
		}
		end += length + 1
	case ch == '`':
		_, end, err = readBacktick(s.text, end, false)
	case s.has("$'"):
		_, end, err = decodeANSI(s.text, s.at+2, true)
	case s.has("$(("):
		_, end, err = readDollarParen(s.text, s.at+2)
	case s.has("$("):
		s.copyTo(s.at + 2)
		return s.script(true)
	case ch == '"':
		return s.doubleQuoted()
	}
	if err == nil {
		s.copyTo(end)
	}
	return err == nil
}

func (s *docScanner) doubleQuoted() bool {
	s.copyTo(s.at + 1)
	for s.at < len(s.text) {
		switch ch := s.text[s.at]; {
		case ch == '"':
			s.copyTo(s.at + 1)
			return true
		case ch == '\\' || ch == '`' || s.has("$("):
			if !s.quoted() {
				return false
			}
		default:
			s.copyTo(s.at + 1)
		}
	}
	return false
}

// read returns the lines up to the end word, and where the next line starts.
func (d hereDoc) read(command string, start int) (text string, next int, ok bool) {
	for next = start; next < len(command); {
		line, _, more := strings.Cut(command[next:], "\n")
		from := next
		next += len(line)
		if more {
			next++
		}
		if d.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == d.end {
			return command[start:from], next, true
		}
	}
	return "", 0, false
}

var runsAShell = regexp.MustCompile(`(^|[^\w.-])((ba|z|da|k|fi|s)?sh|eval|source|xargs)($|[^\w.-])`)

// docsReason judges the texts of here documents, which can be scripts. line is
// the script that they belong to.
func docsReason(docs []hereDoc, line string, depth int, where scope) string {
	where.strict = where.strict && runsAShell.MatchString(line) // Else it is the text of a file.
	for _, doc := range docs {
		text, inner := doc.text, []hereDoc(nil)
		if doc.plain {
			text, inner = splitHereDocs(text)
		} else { // Neither quotes nor a "#" stop $(…) here.
			text = strings.NewReplacer("'", "", `"`, "").Replace(text)
		}
		if depth > maxDepth {
			return tooDeep
		}
		reason, parsed := inspectNormalized(text, text, depth, where, runtime.GOOS)
		if !parsed && doc.plain && !runsAShell.MatchString(line) {
			reason = "" // A note with an apostrophe.
		}
		if reason == "" {
			reason = docsReason(inner, text, depth+1, where)
		}
		if reason != "" {
			return reason
		}
	}
	return ""
}
