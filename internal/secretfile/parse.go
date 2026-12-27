package secretfile

import (
	"encoding/json"
	"io"
	"slices"
	"strings"

	"gemfingers/internal/redact"
)

// span is one hidden part of a file. value is what a program gets from it. bare
// is true when the name is only our word for it, such as "line": then it does not
// tell whether the value is a secret, and it counts as one.
type span struct {
	start, end int
	name       string
	value      string
	bare       bool
}

const bom = "\ufeff"

// parse finds the values of a file. What it does not understand is hidden.
func parse(f Format, s string) (spans []span) {
	skip := 0
	if strings.HasPrefix(s, bom) {
		skip = len(bom)
		s = s[skip:]
	}
	switch f {
	case None:
		return nil
	case Lines:
		spans = lineSpans(s)
	case Bare:
		spans = bareSpans(s)
	case JSON:
		var ok bool
		if spans, ok = jsonSpans(s); !ok {
			spans = whole(s)
		}
	case Loose:
		spans = looseSpans(s)
	default:
		spans = keySpans(s)
	}
	for i := range spans {
		spans[i].start += skip
		spans[i].end += skip
	}
	return spans
}

func whole(s string) []span {
	end := trimEnd(s, 0, len(s))
	if end == 0 {
		return nil
	}
	return []span{{0, end, "file", s[:end], true}}
}

func keySpans(s string) (out []span) {
	pem := false
	for at := 0; ; {
		i := strings.Index(s[at:], "-----BEGIN ")
		if i < 0 {
			break
		}
		i += at
		eol := strings.IndexByte(s[i:], '\n')
		if eol < 0 || !pem && strings.TrimSpace(s[:i]) != "" { // Something stands before the first block.
			return whole(s)
		}
		pem = true
		header, body := s[i:i+eol], i+eol+1
		end := strings.Index(s[body:], "-----END ")
		if end < 0 {
			return whole(s)
		}
		end += body
		public := strings.Contains(header, "CERTIFICATE") || strings.Contains(header, "PUBLIC KEY") || strings.Contains(header, "PARAMETERS")
		if last := trimEnd(s, body, end); !public && last > body {
			out = append(out, span{body, last, "private-key", s[body:last], true})
		}
		at = end
	}
	if !pem {
		return whole(s)
	}
	return out
}

func trimEnd(s string, start, end int) int {
	for end > start && strings.IndexByte(" \t\r\n", s[end-1]) >= 0 {
		end--
	}
	return end
}

// jsonSpans hides texts inside their quotes, numbers, and true and false. Names,
// null, and empty texts stay. ok is false when s is not JSON.
func jsonSpans(s string) (out []span, ok bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	type level struct {
		object, key bool // key: a name comes next.
		name        string
	}
	stack := []level{{name: "value"}}
	for {
		from := int(dec.InputOffset())
		tok, err := dec.Token()
		if err == io.EOF {
			return out, len(stack) == 1
		}
		if err != nil {
			return nil, false
		}
		end := int(dec.InputOffset())
		for from < end && strings.IndexByte(" \t\r\n,:", s[from]) >= 0 {
			from++
		}
		top := &stack[len(stack)-1]
		if d, isDelim := tok.(json.Delim); isDelim {
			if d == '{' || d == '[' {
				stack = append(stack, level{object: d == '{', key: d == '{', name: top.name})
			} else {
				stack = stack[:len(stack)-1]
				top = &stack[len(stack)-1]
				top.key = top.object
			}
			continue
		}
		if top.key {
			top.name, top.key = tok.(string), false
			continue
		}
		top.key = top.object
		if text, isText := tok.(string); isText {
			if text != "" {
				out = append(out, span{from + 1, end - 1, top.name, text, false})
			}
		} else if tok != nil {
			out = append(out, span{from, end, top.name, s[from:end], false})
		}
	}
}

// looseSpans hides only the words that look random.
func looseSpans(s string) (out []span) {
	texts, ok := jsonSpans(s)
	if !ok {
		texts = []span{{0, len(s), "value", s, false}}
	}
	for _, text := range texts {
		words(s[text.start:text.end], func(start, end int) {
			if word := s[text.start+start : text.start+end]; random(word) || mixed(word) {
				out = append(out, span{text.start + start, text.start + end, text.name, word, true})
			}
		})
	}
	return out
}

const wordEnds = " \t\r\n\"'`,;{}()[]&?:@|<>\\"

// words calls found with the limits of each part of s that can be a secret of its
// own. In JSON a line ends with \n, so the letter after a backslash is no part.
func words(s string, found func(start, end int)) {
	for i := 0; i < len(s); {
		if strings.IndexByte(wordEnds, s[i]) >= 0 {
			if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("nrt", s[i+1]) >= 0 {
				i++
			}
			i++
			continue
		}
		start := i
		for i < len(s) && strings.IndexByte(wordEnds, s[i]) < 0 {
			i++
		}
		found(start, i)
	}
}

// separator finds the first "=", or ":" before a space or the line end.
func separator(line string) int {
	for i := 0; i < len(line); i++ {
		if line[i] == '=' || line[i] == ':' && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t') {
			return i
		}
	}
	return -1
}

// lastName is the name directly before a separator: _authToken in
// //registry.npmjs.org/:_authToken. ok is false when the text before the
// separator is more than a name, because it would be shown.
func lastName(s string) (name string, ok bool) {
	s = strings.TrimRight(s, " \t+?:")
	if len(s) > 1 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		s = s[1 : len(s)-1]
	}
	i := len(s)
	for i > 0 && isName(s[i-1]) {
		i--
	}
	name = s[i:]
	for _, c := range []byte(s[:i]) {
		if !isName(c) && c != '/' && c != ':' && c != '@' {
			return name, false
		}
	}
	return name, name != "" && len(s) <= 80 && !strings.Contains(s, "://") && !random(s) && !mixedName(name)
}

// mixedName tells a line of base64 from a name such as googleClientSecretV2.
func mixedName(name string) bool {
	count, digits, changes := shape(name)
	return count >= 24 && digits >= 2 && changes >= count/3
}

type lineScan struct {
	s      string
	out    []span
	last   string // The last name. A line without one belongs to it.
	budget int    // How far quotes may be followed in total: a file of open quotes would take very long.
}

func (l *lineScan) add(start, end int, name, value string, bare bool) {
	if end = trimEnd(l.s, start, end); end > start {
		l.out = append(l.out, span{start, end, name, value, bare})
	}
}

// eol is the end of the line at i, without its line break.
func (l *lineScan) eol(i int) int {
	if n := strings.IndexByte(l.s[i:], '\n'); n >= 0 {
		return i + n
	}
	return len(l.s)
}

func lineSpans(s string) []span {
	l := &lineScan{s: s, last: "line", budget: 4*len(s) + 64<<10}
	for at := 0; at < len(s); {
		at = l.line(at)
	}
	return l.out
}

// line looks at the line at "at" and returns where to go on.
func (l *lineScan) line(at int) int {
	s, eol := l.s, l.eol(at)
	next := eol + 1
	start := at
	for start < eol && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	indent := start - at
	line := strings.TrimRight(s[start:eol], " \t\r")
	switch {
	case line == "" || strings.Trim(line, "-.{}[](),") == "":
		return next
	case line[0] == '#' || line[0] == ';' || strings.HasPrefix(line, "//") && !strings.Contains(line, "="):
		l.comment(start, start+len(line))
		return next
	case line[0] == '[' && line[len(line)-1] == ']' && !strings.ContainsAny(line, "=,") && !random(line):
		return next
	case strings.HasPrefix(line, "-----BEGIN "):
		end := l.keyEnd(start)
		l.add(start, end, l.last, s[start:end], l.last == "line")
		return l.eol(end) + 1
	}
	for _, word := range []string{"export ", "set ", "- "} {
		for strings.HasPrefix(line, word) {
			rest := strings.TrimLeft(line[len(word):], " \t")
			if word == "- " {
				indent += len(line) - len(rest)
			}
			start += len(line) - len(rest)
			line = rest
		}
	}
	if line == "" || line == "-" {
		return next
	}
	sep := separator(line)
	if q := line[0]; sep >= 0 && (q == '"' || q == '\'') {
		if close := strings.IndexByte(line[1:], q); close < 0 || close+1 > sep { // The sign is inside a value.
			sep = -1
		}
	}
	name, ok := "", false
	if sep >= 0 {
		name, ok = lastName(line[:sep])
	}
	if ok && strings.Trim(line[sep:], "=") == "" && len(line)-sep > 1 { // The end of base64, not a value.
		ok = false
	}
	if !ok {
		l.add(start, start+len(line), l.last, line, l.last == "line")
		return next
	}
	l.last = name
	v, end := start+sep+1, start+len(line)
	for v < end && (s[v] == ' ' || s[v] == '\t' || s[v] == '>' && s[v-1] == '=') {
		v++
	}
	if strings.Trim(s[v:end], "{}[](),") == "" { // Nothing, or the start of a list.
		return next
	}
	switch c := s[v]; {
	case c == '|' || c == '>':
		return l.block(v, end, next, indent, name)
	case c == '"' || c == '\'' || c == '`':
		return l.quoted(v, end, next, name)
	case strings.Contains(s[v:end], "-----BEGIN ") && !strings.Contains(s[v:end], "-----END "):
		end = l.keyEnd(v)
		l.add(v, end, name, s[v:end], false)
		return l.eol(end) + 1
	}
	for end > v && s[end-1] == '\\' && next < len(s) { // The value goes on in the next line.
		stop := l.eol(next)
		end, next = trimEnd(s, v, stop), stop+1
	}
	l.add(v, end, name, s[v:end], false)
	return next
}

// keyEnd is the end of the line with the END of a key, or of the file.
func (l *lineScan) keyEnd(start int) int {
	end := strings.Index(l.s[start:], "-----END ")
	if end < 0 {
		return len(l.s)
	}
	return l.eol(start + end)
}

// block hides a YAML text: everything that is indented more than its name.
func (l *lineScan) block(v, end, next, indent int, name string) int {
	s, from, to := l.s, next, next
	for to < len(s) {
		eol := l.eol(to)
		line := s[to:eol]
		if text := strings.TrimLeft(line, " \t"); strings.TrimSpace(text) != "" && len(line)-len(text) <= indent {
			break
		}
		to = min(eol+1, len(s))
	}
	for from < to && strings.IndexByte(" \t\r\n", s[from]) >= 0 {
		from++
	}
	if to <= from {
		l.add(v, end, name, s[v:end], false)
		return next
	}
	if header := strings.TrimLeft(s[v+1:end], "+-0123456789"); header != "" { // Not the sign of a block.
		l.add(v, end, name, s[v:end], false)
	}
	l.add(from, to, name, s[from:to], false)
	return to
}

func (l *lineScan) quoted(v, end, next int, name string) int {
	s, quote := l.s, l.s[v]
	close := l.closing(v+1, quote)
	if close == tooFar {
		l.add(v, len(s), name, s[v:], false)
		return len(s)
	}
	if close < 0 {
		l.add(v, end, name, s[v+1:end], false)
		return next
	}
	tail := l.eol(close)
	rest := strings.TrimSpace(s[close+1 : tail])
	if rest != "" && rest != "," && rest != ";" && rest[0] != '#' {
		l.add(v, tail, name, s[v:tail], false)
		return tail + 1
	}
	if close > v+1 {
		value := s[v+1 : close]
		if quote == '"' {
			value = unescape.Replace(value)
		}
		l.out = append(l.out, span{v + 1, close, name, value, false})
	}
	if rest != "" && rest[0] == '#' {
		l.comment(close+1+strings.IndexByte(s[close+1:tail], '#'), trimEnd(s, close+1, tail))
	}
	return tail + 1
}

var unescape = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r", `\t`, "\t", `\"`, `"`)

// otherForms finds what programs get when it is not the value of the span: the raw
// text, that text without a comment at its end, and what a shell makes of it. The
// shell knows only the variables of the lines before, other programs know all of
// them, so there are two of the last form.
func otherForms(raw string, spans []span) func(s span) [4]string {
	budget := maxText // For the text of variables: a few lines can double it again and again.
	plain := func(s span) (text string, quote string) {
		text, quote = raw[s.start:s.end], quotesAt(raw, s.start, s.end)
		if quote == "" {
			for i := 1; i < len(text); i++ {
				if text[i] == '#' && (text[i-1] == ' ' || text[i-1] == '\t') {
					return strings.TrimRight(text[:i], " \t"), quote
				}
			}
		}
		return text, quote
	}
	all := map[string]string{}
	early := make(map[int]string, len(spans)) // By the start of the span.
	for _, s := range spans {
		text, quote := plain(s)
		early[s.start] = inShell(text, quote, all, &budget)
		if !s.bare {
			all[s.name] = early[s.start]
		}
	}
	return func(s span) (forms [4]string) {
		text, quote := plain(s)
		for i, form := range []string{raw[s.start:s.end], text, early[s.start], inShell(text, quote, all, &budget)} {
			if form != s.value && !slices.Contains(forms[:i], form) {
				forms[i] = form
			}
		}
		return forms
	}
}

// inShell reads a value as a shell does. A variable that is not in vars is empty.
func inShell(text, quote string, vars map[string]string, budget *int) string {
	if quote == "'" || !strings.ContainsAny(text, "\\$") {
		return text
	}
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && i+1 < len(text):
			i++
			if quote != "" && strings.IndexByte("\\$`\"\n", text[i]) < 0 { // Between quotes, only these lose it.
				out.WriteByte(c)
			}
			if text[i] != '\n' {
				out.WriteByte(text[i])
			}
		case c == '$':
			value, length := variable(text[i+1:], vars)
			if length == 0 {
				out.WriteByte(c)
			} else if *budget -= len(value); *budget >= 0 {
				out.WriteString(value)
			}
			i += length
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

// variable reads NAME, {NAME} or {NAME:-default} at the start of s. length is 0
// when there is none.
func variable(s string, vars map[string]string) (value string, length int) {
	name := func(s string) string {
		n := 0
		for n < len(s) && (s[n] == '_' || isLetter(s[n]) || n > 0 && isDigit(s[n])) {
			n++
		}
		if n == 0 && s != "" && isDigit(s[0]) { // $1 is an argument, and there is none.
			n = 1
		}
		return s[:n]
	}
	if !strings.HasPrefix(s, "{") {
		found := name(s)
		return vars[found], len(found)
	}
	found := name(s[1:])
	end := strings.IndexByte(s[:min(len(s), 4<<10)], '}')
	if found == "" || end < 0 {
		return "", 0
	}
	if value = vars[found]; value == "" {
		_, value, _ = strings.Cut(s[1+len(found):end], "-")
	}
	return value, end + 1
}

const tooFar = -2

// closing finds the end of a quoted value, also some lines later. It is -1 when
// there is none, and tooFar when the file has more open quotes than we follow.
func (l *lineScan) closing(i int, quote byte) int {
	for limit := min(len(l.s), i+64<<10); i < limit; i++ {
		if l.budget--; l.budget < 0 {
			return tooFar
		}
		if l.s[i] == '\\' && quote == '"' {
			i++
		} else if l.s[i] == quote {
			return i
		}
	}
	return -1
}

// comment hides a value that is commented out, and what looks like a secret. The
// rest of a comment stays readable.
func (l *lineScan) comment(start, end int) {
	s := l.s
	for start < end && strings.IndexByte("#;/ \t", s[start]) >= 0 {
		start++
	}
	body := s[start:end]
	if sep := separator(body); sep > 0 {
		head := strings.TrimPrefix(strings.TrimSpace(body[:sep]), "export ")
		name := head[strings.LastIndexAny(head, " \t")+1:]
		plain, ok := lastName(name)
		assigned := name == head && (body[sep] == '=' || !strings.ContainsAny(strings.TrimSpace(body[sep+1:]), " \t"))
		if ok && (assigned || redact.SecretName(plain)) {
			v := start + sep + 1
			for v < end && (s[v] == ' ' || s[v] == '\t') {
				v++
			}
			l.add(v, end, plain, strings.Trim(s[v:end], `"'`), false)
			end = start + sep
		}
	}
	words(s[start:end], func(from, to int) {
		if word := s[start+from : start+to]; random(word) || mixed(word) {
			l.add(start+from, start+to, "comment", word, true)
		}
	})
}

// bareSpans is for logins without names. The words of a line still say which one
// is the password.
func bareSpans(s string) (out []span) {
	l := &lineScan{s: s}
	for at := 0; at < len(s); at = l.eol(at) + 1 {
		start, end := at, trimEnd(s, at, l.eol(at))
		for start < end && strings.IndexByte("# \t", s[start]) >= 0 { // An old login can be commented out.
			start++
		}
		if start < end {
			l.add(start, end, "line", s[start:end], true)
		}
	}
	return l.out
}
