package codemode

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A regular expression engine with the rules of Python's re. Go's regexp gives
// other answers without an error for $, \b, \w, and empty matches, so a script
// written for Python would get wrong results. A match tries the alternatives in
// order and goes back when one fails, with its own stack instead of recursion.

const (
	reIgnoreCase = 2
	reMultiline  = 8
	reDotAll     = 16
	reUnicode    = 32

	maxProgram = 200_000 // instructions, after repeats are written out
)

type opcode int

const (
	opSet      opcode = iota // one character in set
	opRepeat                 // set, x to y times (y < 0: no end)
	opSplit                  // try x first, then y
	opJump                   // to x
	opSave                   // position into slot x
	opLoop                   // to x, unless nothing was matched since slot y
	opBackref                // the text of group x again
	opLook                   // the program up to x matches here; y characters back for lookbehind
	opBegin                  // ^ \A
	opEnd                    // $ \Z
	opBoundary               // \b
	opMatch
)

type inst struct {
	op   opcode
	x, y int
	set  *charset
	not  bool // lazy opRepeat, \B, negative lookaround
	flag int  // opBegin, opEnd: every line; opEnd: only the very end is 0; opBackref: ignore case
}

// charset is a set of characters.
type charset struct {
	not    bool
	fold   bool
	ranges []rune // pairs
	is     []func(rune) bool
	ascii  [128]bool // the answers for the common characters
}

func (c *charset) has(r rune) bool {
	if r < 128 {
		return c.ascii[r]
	}
	return c.look(r)
}

func (c *charset) look(r rune) bool {
	in := c.plain(r)
	if !in && c.fold {
		for f := unicode.SimpleFold(r); f != r && !in; f = unicode.SimpleFold(f) {
			in = c.plain(f)
		}
	}
	return in != c.not
}

func (c *charset) plain(r rune) bool {
	for i := 0; i < len(c.ranges); i += 2 {
		if c.ranges[i] <= r && r <= c.ranges[i+1] {
			return true
		}
	}
	return slices.ContainsFunc(c.is, func(is func(rune) bool) bool { return is(r) })
}

func (c *charset) ready() *charset {
	for r := range c.ascii {
		c.ascii[r] = c.look(rune(r))
	}
	return c
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

func classOf(c rune) func(rune) bool {
	is := map[rune]func(rune) bool{'d': unicode.IsDigit, 'w': isWord, 's': isSpace}[c|0x20]
	if is == nil || unicode.IsLower(c) {
		return is
	}
	return func(r rune) bool { return !is(r) }
}

type regex struct {
	src    string
	flags  int
	prog   []inst
	groups int // without group 0
	names  map[string]int
	order  []string // names as they appear
	slots  int
}

// reParser writes the program while it reads the pattern.
type reParser struct {
	src    []rune
	i      int
	flags  int
	prog   []inst
	re     *regex
	closed map[int]bool
	depth  int
	marks  int // slots for opLoop, given out after the groups are known
}

type reError string

func compileRegex(src string, flags int) (re *regex, err error) {
	p := &reParser{src: []rune(src), flags: flags, closed: map[int]bool{}}
	p.re = &regex{src: src, names: map[string]int{}}
	defer func() {
		switch e := recover().(type) {
		case nil:
		case reError:
			re, err = nil, py("error", "%s at position %d of the pattern", string(e), min(p.i, len(p.src)))
		default:
			panic(e)
		}
	}()
	p.alternatives()
	if p.i < len(p.src) {
		p.fail("unbalanced parenthesis")
	}
	p.emit(inst{op: opMatch})
	re = p.re
	re.prog, re.flags = p.prog, p.flags|reUnicode
	re.slots = 2 * (re.groups + 1)
	for i := range re.prog {
		// The marks of loops live after the groups.
		if in := &re.prog[i]; in.op == opSave && in.x < 0 {
			in.x = re.slots - in.x - 1
		} else if in.op == opLoop {
			in.y = re.slots - in.y - 1
		}
	}
	re.slots += p.marks
	return re, nil
}

func (p *reParser) fail(format string, a ...any) { panic(reError(fmt.Sprintf(format, a...))) }

func (p *reParser) emit(in inst) int {
	if len(p.prog) >= maxProgram {
		p.fail("the pattern is too large; use smaller repeat counts")
	}
	p.prog = append(p.prog, in)
	return len(p.prog) - 1
}

func (p *reParser) more() bool { return p.i < len(p.src) }

func (p *reParser) accept(s string) bool {
	if strings.HasPrefix(string(p.src[p.i:min(p.i+len(s), len(p.src))]), s) {
		p.i += len(s)
		return true
	}
	return false
}

func (p *reParser) next() rune {
	if !p.more() {
		p.fail("unexpected end of pattern")
	}
	p.i++
	return p.src[p.i-1]
}

func (p *reParser) alternatives() {
	if p.depth++; p.depth > 200 {
		p.fail("too many nested groups")
	}
	defer func() { p.depth-- }()
	start := len(p.prog)
	p.sequence()
	var ends []int
	for p.accept("|") {
		p.insert(start, inst{op: opSplit, x: start + 1})
		ends = append(ends, p.emit(inst{op: opJump}))
		p.prog[start].y = len(p.prog)
		start = len(p.prog)
		p.sequence()
	}
	for _, at := range ends {
		p.prog[at].x = len(p.prog)
	}
}

// insert puts one instruction at position at and moves the targets behind it.
func (p *reParser) insert(at int, in inst) {
	p.emit(inst{})
	copy(p.prog[at+1:], p.prog[at:])
	p.prog[at] = in
	shift(p.prog[at+1:], at, 1)
}

func shift(prog []inst, from, by int) {
	for i := range prog {
		in := &prog[i]
		switch in.op {
		case opSplit:
			if in.y >= from {
				in.y += by
			}
			fallthrough
		case opJump, opLoop, opLook:
			if in.x >= from {
				in.x += by
			}
		}
	}
}

func (p *reParser) sequence() {
	for p.more() && p.src[p.i] != '|' && p.src[p.i] != ')' {
		start := len(p.prog)
		group := p.src[p.i] == '('
		if !p.item() {
			continue // flags or a comment
		}
		lo, hi, ok := p.quantifier()
		if !ok {
			continue
		}
		if !group && p.prog[start].op >= opBegin && p.prog[start].op <= opBoundary {
			p.fail("nothing to repeat")
		}
		lazy := p.accept("?")
		if _, _, again := p.quantifier(); again {
			p.fail("multiple repeat")
		}
		p.repeat(start, lo, hi, lazy)
	}
}

func (p *reParser) quantifier() (lo, hi int, ok bool) {
	switch {
	case p.accept("*"):
		return 0, -1, true
	case p.accept("+"):
		return 1, -1, true
	case p.accept("?"):
		return 0, 1, true
	}
	start := p.i
	if !p.accept("{") {
		return 0, 0, false
	}
	number := func(def int) int {
		from := p.i
		for p.more() && p.src[p.i] >= '0' && p.src[p.i] <= '9' {
			p.i++
		}
		if from == p.i {
			return def
		}
		n, err := strconv.Atoi(string(p.src[from:p.i]))
		if err != nil || n > 1<<31 {
			p.fail("the repetition number is too large")
		}
		return n
	}
	lo = number(-1)
	hi = lo
	if p.accept(",") {
		hi = number(-1)
		lo = max(lo, 0)
	}
	if lo < 0 || !p.accept("}") {
		p.i = start // an ordinary {
		return 0, 0, false
	}
	if hi >= 0 && hi < lo {
		p.fail("min repeat greater than max repeat")
	}
	return lo, hi, true
}

// repeat makes the instructions from start on run lo to hi times.
func (p *reParser) repeat(start, lo, hi int, lazy bool) {
	body := slices.Clone(p.prog[start:])
	if len(body) == 1 && body[0].op == opSet {
		p.prog[start] = inst{op: opRepeat, x: lo, y: hi, set: body[0].set, not: lazy}
		return
	}
	p.prog = p.prog[:start]
	add := func() {
		from := len(p.prog)
		for _, in := range body {
			p.emit(in)
		}
		shift(p.prog[from:], start, from-start)
	}
	split := func() int {
		at := p.emit(inst{op: opSplit})
		if lazy {
			p.prog[at].y = at + 1
		} else {
			p.prog[at].x = at + 1
		}
		return at
	}
	end := func(at int) {
		if lazy {
			p.prog[at].x = len(p.prog)
		} else {
			p.prog[at].y = len(p.prog)
		}
	}
	for range lo {
		add()
	}
	if hi < 0 {
		at := split()
		p.marks++
		p.emit(inst{op: opSave, x: -p.marks})
		add()
		p.emit(inst{op: opLoop, x: at, y: -p.marks})
		end(at)
		return
	}
	var ats []int
	for range hi - lo {
		ats = append(ats, split())
		add()
	}
	for _, at := range ats {
		end(at)
	}
}

// item reads one thing that can be repeated.
func (p *reParser) item() bool {
	switch c := p.next(); c {
	case '.':
		set := &charset{not: true}
		if p.flags&reDotAll == 0 {
			set.ranges = []rune{'\n', '\n'}
		}
		p.emit(inst{op: opSet, set: set.ready()})
	case '^':
		p.emit(inst{op: opBegin, flag: p.flags & reMultiline})
	case '$':
		p.emit(inst{op: opEnd, flag: 1 | p.flags&reMultiline})
	case '(':
		return p.group()
	case '[':
		p.class()
	case '*', '+', '?':
		p.fail("nothing to repeat")
	case '\\':
		p.escape()
	default:
		if c == '{' {
			p.i--
			if _, _, ok := p.quantifier(); ok {
				p.fail("nothing to repeat")
			}
			p.i++
		}
		p.char(c)
	}
	return true
}

func (p *reParser) char(c rune) {
	set := &charset{ranges: []rune{c, c}, fold: p.flags&reIgnoreCase != 0}
	p.emit(inst{op: opSet, set: set.ready()})
}

func (p *reParser) group() bool {
	flags, group := p.flags, 0
	switch {
	case !p.accept("?"):
		p.re.groups++
		group = p.re.groups
	case p.accept(":"):
	case p.accept("P<"):
		name := p.name('>')
		if p.re.names[name] != 0 {
			p.fail("redefinition of group name %s", quotePy(name, false))
		}
		p.re.groups++
		group = p.re.groups
		p.re.names[name] = group
		p.re.order = append(p.re.order, name)
	case p.accept("P="):
		name := p.name(')')
		if p.re.names[name] == 0 {
			p.fail("unknown group name %s", quotePy(name, false))
		}
		p.backref(p.re.names[name])
		return true
	case p.accept("#"):
		for p.next() != ')' {
		}
		return false
	case p.accept("="), p.accept("!"):
		p.look(p.src[p.i-1] == '!', false)
		return true
	case p.accept("<="), p.accept("<!"):
		p.look(p.src[p.i-1] == '!', true)
		return true
	default:
		start := p.i
		for on := true; ; {
			c := p.next()
			if c == ')' {
				if start != 2 {
					p.fail("flags like (?i) must be at the start of the pattern")
				}
				return false
			}
			if c == ':' {
				break
			}
			bit := map[rune]int{'i': reIgnoreCase, 'm': reMultiline, 's': reDotAll, 'u': reUnicode}[c]
			switch {
			case c == '-' && on:
				on = false
			case bit == 0:
				p.fail("(?%c is not supported in execute", c)
			case on:
				p.flags |= bit
			default:
				p.flags &^= bit
			}
		}
	}
	if group > 0 {
		p.emit(inst{op: opSave, x: 2 * group})
	}
	p.alternatives()
	if !p.accept(")") {
		p.fail("missing ), unterminated subpattern")
	}
	if group > 0 {
		p.emit(inst{op: opSave, x: 2*group + 1})
		p.closed[group] = true
	}
	p.flags = flags
	return true
}

func (p *reParser) name(end rune) string {
	from := p.i
	for p.next() != end {
	}
	name := string(p.src[from : p.i-1])
	for i, r := range name {
		if !isIdentRune(r) && (i == 0 || !unicode.IsDigit(r)) {
			name = ""
		}
	}
	if name == "" {
		p.fail("bad character in group name")
	}
	return name
}

func (p *reParser) backref(group int) {
	if group > p.re.groups {
		p.fail("invalid group reference %d", group)
	}
	if !p.closed[group] {
		p.fail("cannot refer to an open group")
	}
	p.emit(inst{op: opBackref, x: group, flag: p.flags & reIgnoreCase})
}

func (p *reParser) look(not, behind bool) {
	at := p.emit(inst{op: opLook, not: not})
	p.alternatives()
	if !p.accept(")") {
		p.fail("missing ), unterminated subpattern")
	}
	p.emit(inst{op: opMatch})
	if behind {
		lo, hi := p.width(at+1, len(p.prog)-1)
		if lo != hi {
			p.fail("look-behind requires fixed-width pattern")
		}
		p.prog[at].y = lo
	}
	p.prog[at].x = len(p.prog)
}

// width is the least and the most characters that the instructions can match.
func (p *reParser) width(from, to int) (int, int) {
	const many = 1 << 40
	lo, hi := 0, 0
	for at := from; at < to; at++ {
		a, b := 0, 0
		switch in := p.prog[at]; in.op {
		case opSet:
			a, b = 1, 1
		case opRepeat:
			if a, b = in.x, in.y; b < 0 {
				b = many
			}
		case opBackref:
			b = many
		case opLook:
			at = in.x - 1
		case opLoop:
			if hi > 0 { // the loop repeats something
				b = many
			}
		case opSplit:
			// The first way ends in a jump to the common end, if there are two.
			second := max(in.x, in.y)
			end := second
			if jump := p.prog[second-1]; jump.op == opJump {
				end = jump.x
				second--
			}
			a, b = p.width(at+1, second)
			c, d := 0, 0
			if end > second {
				c, d = p.width(second+1, end)
			}
			a, b = min(a, c), max(b, d)
			at = end - 1
		}
		lo, hi = lo+a, min(hi+b, many)
	}
	return lo, hi
}

func (p *reParser) escape() {
	c := p.next()
	switch c {
	case 'A':
		p.emit(inst{op: opBegin})
	case 'Z':
		p.emit(inst{op: opEnd})
	case 'b', 'B':
		p.emit(inst{op: opBoundary, not: c == 'B'})
	case 'd', 'w', 's', 'D', 'W', 'S':
		p.emit(inst{op: opSet, set: (&charset{is: []func(rune) bool{classOf(c)}}).ready()})
	default:
		if c >= '1' && c <= '9' {
			from := p.i - 1
			if p.more() && p.src[p.i] >= '0' && p.src[p.i] <= '9' {
				p.i++
				if p.octal(from) {
					return
				}
			}
			n, _ := strconv.Atoi(string(p.src[from:p.i]))
			p.backref(n)
			return
		}
		p.char(p.charEscape(c))
	}
}

// octal reads \123, which has three octal digits and is not a group.
func (p *reParser) octal(from int) bool {
	if from+3 > len(p.src) {
		return false
	}
	n, err := strconv.ParseUint(string(p.src[from:from+3]), 8, 9)
	if err != nil {
		return false
	}
	if n > 0o377 {
		p.fail("octal escape value outside of range 0-0o377")
	}
	p.i = from + 3
	p.char(rune(n))
	return true
}

func (p *reParser) charEscape(c rune) rune {
	switch c {
	case 'a':
		return '\a'
	case 'f':
		return '\f'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case 'v':
		return '\v'
	case '0':
		n := rune(0)
		for range 2 {
			if p.more() && p.src[p.i] >= '0' && p.src[p.i] <= '7' {
				n = n*8 + p.next() - '0'
			}
		}
		return n
	case 'x', 'u', 'U':
		size := map[rune]int{'x': 2, 'u': 4, 'U': 8}[c]
		if p.i+size <= len(p.src) {
			if n, err := strconv.ParseUint(string(p.src[p.i:p.i+size]), 16, 32); err == nil && n <= unicode.MaxRune {
				p.i += size
				return rune(n)
			}
		}
		p.fail("incomplete escape \\%c", c)
	}
	if c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c)) {
		p.fail("bad escape \\%c", c)
	}
	return c
}

// class reads [...].
func (p *reParser) class() {
	set := &charset{fold: p.flags&reIgnoreCase != 0, not: p.accept("^")}
	// one reads a character, or a class like \d, for which is is not nil.
	one := func() (r rune, is func(rune) bool) {
		if r = p.next(); r != '\\' {
			return r, nil
		}
		switch r = p.next(); {
		case strings.ContainsRune("dwsDWS", r):
			return 0, classOf(r)
		case r == 'b':
			return '\b', nil
		case r >= '0' && r <= '7':
			n := r - '0'
			for range 2 {
				if p.more() && p.src[p.i] >= '0' && p.src[p.i] <= '7' {
					n = n*8 + p.next() - '0'
				}
			}
			if n > 0o377 {
				p.fail("octal escape value outside of range 0-0o377")
			}
			return n, nil
		}
		return p.charEscape(r), nil
	}
	for first := true; first || !p.accept("]"); first = false {
		lo, is := one()
		if is != nil {
			set.is = append(set.is, is)
		}
		if p.i+1 < len(p.src) && p.src[p.i] == '-' && p.src[p.i+1] != ']' {
			p.i++
			hi, end := one()
			if is != nil || end != nil || hi < lo {
				p.fail("bad character range")
			}
			set.ranges = append(set.ranges, lo, hi)
		} else if is == nil {
			set.ranges = append(set.ranges, lo, lo)
		}
	}
	p.emit(inst{op: opSet, set: set.ready()})
}

// machine runs a program on one text.
type machine struct {
	re    *regex
	text  text
	slots []int
	stack []choice
}

// choice is a place to go back to. With slot >= 0 it only restores a slot.
type choice struct {
	pc, pos int
	slot    int
	left    int // opRepeat: how many characters the way back may still give or take
}

// find returns the slots of the first match that starts at from or later. With
// whole the match must end at the end of the text; with here it must start at
// from; with grow it may not be empty at from.
func (re *regex) find(t text, from int, here, whole, grow bool) ([]int, error) {
	m := &machine{re: re, text: t, slots: make([]int, re.slots)}
	n := t.len()
	first := re.prog[0]
	for start := from; start <= n; start++ {
		if first.op == opSet && !here {
			for start < n && !first.set.has(t.at(start)) {
				start++
			}
		}
		for i := range m.slots {
			m.slots[i] = -1
		}
		m.stack = m.stack[:0]
		minEnd := -1
		if grow && start == from {
			minEnd = start + 1
		}
		end, err := m.run(0, start, minEnd, whole)
		if err != nil {
			return nil, err
		}
		if end >= 0 {
			m.slots[0], m.slots[1] = start, end
			return m.slots[:2*(re.groups+1)], nil
		}
		if here {
			break
		}
	}
	return nil, nil
}

// run returns where the match ends, or -1.
func (m *machine) run(pc, pos, minEnd int, whole bool) (int, error) {
	t, n, base := m.text, m.text.len(), len(m.stack)
	for {
		ok := true
		switch in := &m.re.prog[pc]; in.op {
		case opSet:
			if ok = pos < n && in.set.has(t.at(pos)); ok {
				pos++
			}
		case opRepeat:
			most := n - pos
			if in.y >= 0 {
				most = min(most, in.y)
			}
			count := 0
			want := most
			if in.not {
				want = min(in.x, most)
			}
			for count < want && in.set.has(t.at(pos+count)) {
				count++
			}
			if ok = count >= in.x; !ok {
				break
			}
			pos += count
			if in.not && most > count {
				m.stack = append(m.stack, choice{pc, pos, -1, most - count})
			} else if !in.not && count > in.x {
				m.stack = append(m.stack, choice{pc, pos, -1, count - in.x})
			}
		case opSplit:
			m.stack = append(m.stack, choice{in.y, pos, -1, 0})
			pc = in.x
			continue
		case opJump:
			pc = in.x
			continue
		case opSave:
			m.stack = append(m.stack, choice{0, m.slots[in.x], in.x, 0})
			m.slots[in.x] = pos
		case opLoop:
			if m.slots[in.y] != pos {
				pc = in.x
				continue
			}
		case opBackref:
			i, j := m.slots[2*in.x], m.slots[2*in.x+1]
			ok = i >= 0 && j >= i && j-i <= n-pos
			for k := i; ok && k < j; k++ {
				ok = sameChar(t.at(k), t.at(pos+k-i), in.flag != 0)
			}
			if ok {
				pos += j - i
			}
		case opLook:
			end := -1
			height := len(m.stack)
			if pos >= in.y {
				var err error
				if end, err = m.run(pc+1, pos-in.y, -1, false); err != nil {
					return -1, err
				}
			}
			ok = (end >= 0) != in.not
			if end >= 0 {
				// Keep what groups matched, but do not look for another way.
				kept := m.stack[:height]
				for _, c := range m.stack[height:] {
					if c.slot >= 0 {
						kept = append(kept, c)
					}
				}
				m.stack = kept
			}
			if ok {
				pc = in.x
				continue
			}
		case opBegin:
			ok = pos == 0 || (in.flag != 0 && t.at(pos-1) == '\n')
		case opEnd:
			ok = pos == n || (in.flag != 0 && t.at(pos) == '\n' && (pos == n-1 || in.flag&reMultiline != 0))
		case opBoundary:
			before := pos > 0 && isWord(t.at(pos-1))
			after := pos < n && isWord(t.at(pos))
			ok = (before != after) != in.not && n > 0
		case opMatch:
			if pos >= minEnd && (!whole || pos == n) {
				return pos, nil
			}
			ok = false
		}
		if ok {
			pc++
			continue
		}
		// Go back to the last choice.
		for {
			if len(m.stack) == base {
				return -1, nil
			}
			c := &m.stack[len(m.stack)-1]
			if c.slot >= 0 {
				m.slots[c.slot] = c.pos
				m.stack = m.stack[:len(m.stack)-1]
				continue
			}
			if c.left == 0 {
				pc, pos = c.pc, c.pos
				m.stack = m.stack[:len(m.stack)-1]
				break
			}
			in := &m.re.prog[c.pc]
			c.left--
			if in.not {
				if !in.set.has(t.at(c.pos)) {
					m.stack = m.stack[:len(m.stack)-1]
					continue
				}
				c.pos++
			} else {
				c.pos--
			}
			pc, pos = c.pc+1, c.pos
			if c.left == 0 {
				m.stack = m.stack[:len(m.stack)-1]
			}
			break
		}
	}
}

func sameChar(a, b rune, fold bool) bool {
	if a == b || !fold {
		return a == b
	}
	for f := unicode.SimpleFold(a); f != a; f = unicode.SimpleFold(f) {
		if f == b {
			return true
		}
	}
	return false
}
