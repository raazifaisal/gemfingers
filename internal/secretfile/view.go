package secretfile

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gemfingers/internal/toolerr"
)

// Hint stands above a file with hidden values.
const Hint = "Values are hidden as [HIDDEN:NAME]. Leave a placeholder where it is and the server keeps the value."

var (
	viewKey = []byte(rand.Text())
	markRE  = regexp.MustCompile(`\[HIDDEN:[A-Za-z0-9_.~-]{1,100}\]`)
	nameRE  = regexp.MustCompile(`\[HIDDEN:([A-Za-z0-9_.-]{1,60})`)
	// nearMark also finds a placeholder that was cut or written in another way.
	nearMark = regexp.MustCompile(`\\?\[\s*HIDDEN\s*\\?:[^\]\s]{0,100}\]?`)
	// anyMark is for a file with hidden values. A model that writes from memory
	// shortens the placeholder, and that text would replace the real value.
	anyMark = regexp.MustCompile(`(?i)\\?\[\s*(?:hidden|redacted)\b[^\]\n]{0,100}\]?`)
)

const (
	firstSign = 0x100000 // Private use. One sign stands for one placeholder while a file changes.
	maxSigns  = 60_000
)

func mark(label string) string { return "[HIDDEN:" + label60(label) + "]" }

func label60(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 128 && isName(byte(r)) {
			return r
		}
		return '_'
	}, name)
	return name[:min(len(name), 60)]
}

func onlyMark(s string) bool { return s != "" && markRE.FindString(s) == s }

// Placeholder returns the first placeholder in a text that is not for a file.
func Placeholder(s string) string { return nearMark.FindString(s) }

// View is a file as Gemini sees it.
type View struct {
	Text   string
	Signed string // Like Text, with one sign for each placeholder.
	path   string
	raw    string
	format Format
	spans  []shown
	marks  []hidden
}

type shown struct{ start, end, mark int }

type hidden struct {
	text   string // The placeholder.
	value  string // The raw text behind it.
	quotes []string
}

func (v *Values) formatOf(path string) Format {
	if f := FormatOf(path); f != None {
		return f
	}
	return v.known.Load().linked[path]
}

// Secret reports whether a file holds secrets by its name, or by the name of a
// link to it. path is canonical.
func (v *Values) Secret(path string) bool { return v.formatOf(path) != None }

// spansOf says what is hidden in a file: all values of a secret file, and in any
// other file what looks like one of them.
func (v *Values) spansOf(f Format, raw string) []hit {
	k := v.known.Load()
	if f == None {
		return k.find(raw, fromFile)
	}
	var hits []hit
	if f == Loose {
		hits = k.find(raw, fromOutput)
	}
	for _, s := range parse(f, raw) {
		if !onlyMark(raw[s.start:s.end]) {
			hits = append(hits, hit{s.start, s.end, s.name})
		}
	}
	return merge(hits)
}

// quotesAt are the quotes around a part of a file, or "".
func quotesAt(raw string, start, end int) string {
	if start > 0 && end < len(raw) && raw[start-1] == raw[end] && strings.IndexByte("\"'`", raw[end]) >= 0 {
		return raw[end : end+1]
	}
	return ""
}

// View shows the file at path, whose content is raw.
func (v *Values) View(path, raw string) View {
	w := View{path: path, raw: raw, format: v.formatOf(path)}
	hits := v.spansOf(w.format, raw)
	if len(hits) == 0 {
		w.Text, w.Signed = raw, raw
		return w
	}
	texts := map[string]string{} // For each name its value, or "" when it has more than one.
	double := map[string]bool{}
	for _, h := range hits {
		name, value := label60(h.label), raw[h.start:h.end]
		if old, known := texts[name]; known && old != value {
			double[name] = true
		}
		texts[name] = value
	}
	// A placeholder of .env must not stand for the value that .env.local has under
	// the same name, so both files show a tag.
	shared, written := v.known.Load().shared, map[string]bool{}
	for _, m := range nameRE.FindAllStringSubmatch(raw, -1) {
		written[m[1]] = true
	}
	for name := range texts {
		double[name] = double[name] || shared[name] || written[name]
	}
	number := map[string]int{}
	var text, signed strings.Builder
	at := 0
	for _, h := range hits {
		name, value := label60(h.label), raw[h.start:h.end]
		if double[name] {
			// A tag and no number: an old placeholder then never gets another value.
			mac := hmac.New(sha256.New, viewKey)
			mac.Write([]byte(value))
			name += "~" + hex.EncodeToString(mac.Sum(nil)[:4])
		}
		m := "[HIDDEN:" + name + "]"
		n, known := number[m]
		if !known {
			n = len(w.marks)
			number[m] = n
			w.marks = append(w.marks, hidden{text: m, value: value})
		}
		w.marks[n].quotes = append(w.marks[n].quotes, quotesAt(raw, h.start, h.end))
		w.spans = append(w.spans, shown{h.start, h.end, n})
		text.WriteString(raw[at:h.start] + m)
		signed.WriteString(raw[at:h.start] + string(rune(firstSign+min(n, maxSigns))))
		at = h.end
	}
	text.WriteString(raw[at:])
	signed.WriteString(raw[at:])
	w.Text, w.Signed = text.String(), signed.String()
	return w
}

// Hides reports whether the view differs from the file.
func (w View) Hides() bool { return len(w.marks) > 0 }

// Names lists the placeholders of a file.
func (w View) Names() []string {
	var names []string
	for _, m := range w.marks {
		names = append(names, m.text)
	}
	return names
}

// Lines gives each line of the file with its values hidden, and the number that
// this line has in Text: there a value of several lines is only one.
func (w View) Lines() (lines []string, numbers []int) {
	next, less := 0, 0
	for from := 0; from < len(w.raw); {
		end := len(w.raw)
		if i := strings.IndexByte(w.raw[from:], '\n'); i >= 0 {
			end = from + i
		}
		numbers = append(numbers, len(lines)+1-less)
		var out strings.Builder
		at := from
		for next < len(w.spans) && w.spans[next].start < end {
			span := w.spans[next]
			out.WriteString(w.raw[at:max(at, span.start)])
			out.WriteString(w.marks[span.mark].text)
			at = min(span.end, end)
			if span.end > end {
				less++
				break
			}
			next++
		}
		out.WriteString(w.raw[at:end])
		lines = append(lines, strings.TrimSuffix(out.String(), "\r"))
		from = end + 1
	}
	return lines, numbers
}

func hasSign(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r >= firstSign })
}

// Sign puts a sign in the place of each placeholder of this file, in a text that
// Gemini sent. Any other placeholder is refused: written to a file, it would
// stand where a real value belongs.
func (w View) Sign(s string) (string, error) {
	if !w.Hides() && w.format == None {
		if m := foreign(s, w.raw); m != "" {
			return "", toolerr.Newf("Nothing was written: %s stands for a hidden value and works only in the file where you read it. In code, use the variable, for example process.env.API_KEY. In an example file, leave the value empty.", m)
		}
		return s, nil
	}
	if hasSign(s) || hasSign(w.raw) || len(w.marks) > maxSigns {
		return "", toolerr.New("Nothing was written: this file has hidden values and also characters from U+100000 on, or too many values. Ask the owner to make this change.")
	}
	number := map[string]int{}
	for n, m := range w.marks {
		number[m.text] = n
	}
	stale := ""
	s = markRE.ReplaceAllStringFunc(s, func(m string) string {
		if n, ok := number[m]; ok {
			return string(rune(firstSign + n))
		}
		if stale == "" && !strings.Contains(w.raw, m) {
			stale = m
		}
		return m
	})
	if stale == "" {
		stale = foreign(s, w.raw)
	}
	if stale == "" && w.format != None {
		for _, m := range anyMark.FindAllString(s, -1) {
			if !strings.Contains(w.raw, m) {
				stale = m
				break
			}
		}
	}
	if stale != "" {
		return "", toolerr.Newf("Nothing was written: %s stands for no value in this file now. Read the file again, and copy the placeholders as read_file shows them.", stale)
	}
	return s, nil
}

// foreign finds a placeholder that is not in the file itself. A document about
// placeholders keeps those that it has.
func foreign(s, raw string) string {
	for _, m := range nearMark.FindAllString(s, -1) {
		if !strings.Contains(raw, m) {
			return m
		}
	}
	return ""
}

// simple values mean the same with and without quotes.
func simple(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isAlnum(s[i]) && strings.IndexByte("_./:@%+=-", s[i]) < 0 {
			return false
		}
	}
	return true
}

// Real puts the values back into a signed text. Each of them must be hidden in
// the new file too, or a placeholder in a comment would show it at the next
// read, and one under the name "x" would show it at the next "cat". lost names the
// placeholders that are gone.
func (v *Values) Real(w View, signed string) (raw string, lost []string, err error) {
	if !w.Hides() {
		return signed, nil, nil
	}
	type part struct{ start, end, mark int }
	var parts []part
	var out strings.Builder
	at := 0
	for i, r := range signed {
		n := int(r) - firstSign
		if n < 0 || n >= len(w.marks) {
			continue
		}
		out.WriteString(signed[at:i])
		value := w.marks[n].value
		parts = append(parts, part{out.Len(), out.Len() + len(value), n})
		out.WriteString(value)
		at = i + len(string(r))
	}
	out.WriteString(signed[at:])
	raw = out.String()
	hits := v.spansOf(w.format, raw)
	left := map[int]bool{}
	next := 0
	for _, p := range parts {
		left[p.mark] = true
		for next < len(hits) && hits[next].end <= p.start {
			next++
		}
		at := p.start
		for i := next; i < len(hits) && hits[i].start <= at; i++ {
			at = max(at, hits[i].end)
		}
		m := w.marks[p.mark]
		if at < p.end {
			return "", nil, toolerr.Newf("Nothing was written: %s would stand where its value can be read. Keep it as the value of a name.", m.text)
		}
		if !simple(m.value) && !slices.Contains(m.quotes, quotesAt(raw, p.start, p.end)) {
			return "", nil, toolerr.Newf("Nothing was written: the value behind %s means something else with other quotes around it. Keep the quotes as read_file shows them.", m.text)
		}
	}
	if before, ok := inOutput(w.format, w.raw); ok && len(parts) > 0 {
		if after, ok := inOutput(w.format, raw); ok {
			least := map[int]int{} // For each mark what an output hides of it now.
			for _, s := range w.spans {
				n := before(s.start, s.end)
				if old, known := least[s.mark]; !known || n < old {
					least[s.mark] = n
				}
			}
			for _, p := range parts {
				if after(p.start, p.end) < least[p.mark] {
					return "", nil, toolerr.Newf("Nothing was written: the output of a command would show the value of %s under this name. Keep the name, or use one in capitals or with a word such as password, secret, or token.", w.marks[p.mark].text)
				}
			}
		}
	}
	for n, m := range w.marks {
		if !left[n] {
			lost = append(lost, m.text)
		}
	}
	return raw, lost, nil
}

// inOutput tells how much of a part of a secret file is hidden when a command
// prints the file. ok is false when nobody can say it: a normal file has no names
// of its own, and of a file with too many values not all are known.
func inOutput(f Format, raw string) (hidden func(start, end int) int, ok bool) {
	if f == None || f == Loose {
		return nil, false
	}
	pairs, all := pairsOf(f, raw)
	k := newKnown()
	for _, p := range pairs {
		k.learn(p)
	}
	k.index()
	hits := k.find(raw, fromOutput)
	return func(start, end int) (n int) {
		first, _ := slices.BinarySearchFunc(hits, start, func(h hit, start int) int { return h.end - start - 1 })
		for _, h := range hits[first:] {
			if h.start >= end {
				break
			}
			n += min(h.end, end) - max(h.start, start)
		}
		return n
	}, all && !k.full && !k.short
}

// Allow is for the moment after the checkpoint and before the write. It refuses
// a change that removes hidden values for good, and returns a note otherwise.
func (v *Values) Allow(w View, lost []string) (note string, err error) {
	if len(lost) == 0 {
		return "", nil
	}
	v.mu.Lock()
	saved := v.from.Saved
	v.mu.Unlock()
	names := strings.Join(lost[:min(len(lost), 10)], ", ")
	id := 0
	if saved != nil {
		id = saved(w.path)
	}
	if id == 0 {
		return "", toolerr.Newf("Nothing was changed: this removes the hidden value of %s, and no checkpoint holds this file. Ask the owner to make this change.", names)
	}
	// The last look can have been before this file was there.
	if pairs, _ := pairsOf(w.format, w.raw); len(pairs) > 0 {
		v.mu.Lock()
		v.forget(pairs)
		v.known.Store(v.build())
		v.mu.Unlock()
	}
	return "\nThe old value of " + names + " is no longer in " + filepath.Base(w.path) + ". Checkpoint " + strconv.Itoa(id) + " holds it.", nil
}
