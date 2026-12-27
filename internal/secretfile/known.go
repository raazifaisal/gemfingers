package secretfile

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"

	"gemfingers/internal/redact"
)

const (
	gram    = 8  // A value must have at least 8 bytes to be hidden away from its name.
	partMin = 12 // The shortest part of a random value that is hidden.

	maxPatterns = 8_000
	maxText     = 512 << 10
	maxBeside   = 4_000
	maxSame     = 500 // For one name. Each place with this name costs so many comparisons.
)

// ownWords are names in texts of the server that look random. A command could
// write one into a file .env.x to make it disappear from a result.
// TestNoTextOfTheServerCanBeHidden finds those that are missing here.
var ownWords = []string{"WaitMsBeforeAsync", "NotImplementedError", "UnboundLocalError", "ZeroDivisionError"}

// pair is one value of a secret file.
type pair struct {
	name, value string
	bare        bool      // See span.
	loose       bool      // It comes from a file that can be a translation.
	other       [4]string // See otherForms.
}

// netrcName is the name of a password in .netrc, with the blank that stands there
// in the place of "=".
const netrcName = "password "

func (p pair) secret() bool { return p.bare || secretName(p.name) }

// aboutLast ends the name of a value that only tells about a secret.
var aboutLast = []string{"header", "issuer", "audience", "provider", "algorithm", "alg", "prefix", "id", "version", "days", "hours", "minutes", "seconds", "rounds", "enabled", "region", "host", "port", "mode"}

func secretName(name string) bool {
	low := strings.ToLower(name)
	if dot := strings.LastIndexByte(low, '.'); dot >= 0 {
		name, low = name[dot+1:], low[dot+1:]
	}
	for _, w := range aboutLast {
		if strings.HasSuffix(low, "_"+w) || strings.HasSuffix(low, "-"+w) {
			return false
		}
	}
	return redact.SecretName(name) || strings.HasSuffix(low, "_sk") || strings.HasSuffix(low, "_pin") || strings.HasSuffix(low, "_otp") || strings.HasSuffix(low, "_dsn") || low == "dsn"
}

var plainWords = func() map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(`true false yes no on off null none nil undefined enabled disabled default auto
		development production staging testing test dev prod local debug info warn warning error verbose trace silent
		localhost postgres postgresql mysql mariadb mongodb redis root admin administrator user username password passwd pass secret
		changeme required optional`) {
		set[w] = true
	}
	return set
}()

// harmless values stay visible in the output of commands, also next to their name.
func harmless(v string) bool {
	low := strings.ToLower(strings.TrimSpace(v))
	switch {
	case low == "" || plainWords[low]:
		return true
	case len(low) <= 12 && strings.Trim(low, "0123456789.,:-+smhdkgb%_ ") == "":
		return true
	case strings.HasPrefix(low, "/") || strings.HasPrefix(low, "./") || strings.HasPrefix(low, "~"):
		return !random(v)
	}
	return false
}

// long values are no usual words. They count next to any name: "kind: Secret" is
// in many files, "webhook: correcthorsebatterystaple" is not.
func long(v string) bool {
	count, _, _ := shape(v)
	return count >= 16 && !strings.ContainsAny(v, " \t\n")
}

type pattern struct {
	text  string
	label string
	part  bool // A part that looks random is enough.
	keep  int  // So many bytes at the end stay visible.
}

type place struct{ pat, off, next int32 }

// known is what one look at the secret files gave. It never changes, so readers
// need no lock.
type known struct {
	own    []string // Never a secret, and no part of one.
	pats   []pattern
	seen   map[string]bool
	text   int
	beside map[string][]string // For each name its values, in every form.
	count  int                 // Of beside.
	full   bool                // Something had no place.
	short  bool                // Long values under usual names had no place. Nobody is warned.
	linked map[string]Format   // Files whose link has the name of a secret file.
	shared map[string]bool     // Names that have more than one value in the files. See View.

	// An open hash table of all 8-byte windows of the patterns, with a filter in
	// front of it.
	shift  uint
	keys   []uint64
	first  []int32
	places []place
	filter []uint64
}

func newKnown(own ...string) *known {
	return &known{own: append(slices.Clone(ownWords), own...), seen: map[string]bool{}, beside: map[string][]string{}}
}

func (k *known) quiet(s string) bool {
	return slices.ContainsFunc(k.own, func(o string) bool { return strings.Contains(o, s) })
}

// forms are the ways in which programs print a value.
func forms(s string) []string {
	list := []string{s}
	add := func(f string) {
		if !slices.Contains(list, f) {
			list = append(list, f)
		}
	}
	if quoted, err := json.Marshal(s); err == nil {
		add(string(quoted[1 : len(quoted)-1]))
	}
	var plain strings.Builder
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if enc.Encode(s) == nil {
		text := strings.TrimSuffix(plain.String(), "\n")
		add(text[1 : len(text)-1])
	}
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	return list
}

func (k *known) everywhere(text, label string, part bool, keep int) {
	if len(text) < gram || k.quiet(text) {
		return
	}
	for _, form := range forms(text) {
		if k.seen[form] {
			continue
		}
		if len(k.pats) >= maxPatterns || k.text+len(form) > maxText {
			k.full = true
			return
		}
		k.seen[form] = true
		k.text += len(form)
		k.pats = append(k.pats, pattern{form, label, part, keep})
	}
}

// learn takes in one value. Only what looks random, and the login of an address,
// is hidden everywhere. Everything else is hidden next to its own name: a command
// can write any text into a file .env.x, and a password can be a usual word.
func (k *known) learn(p pair) {
	k.learnForm(p, p.value)
	for _, form := range p.other {
		k.learnForm(p, form)
	}
}

func (k *known) learnForm(p pair, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	named := p.name == netrcName || secretName(p.name) || p.name == strings.ToUpper(p.name) && !harmless(value)
	if !p.loose && !p.bare && (named || long(value) && !harmless(value)) {
		limit := maxBeside
		if !named { // A .tfstate has hundreds of these. They take no place from a password.
			limit /= 2
		}
		switch list := k.beside[p.name]; {
		case slices.Contains(list, value):
		case k.count >= limit || len(list) >= maxSame:
			k.short, k.full = true, k.full || named
		default:
			k.count++
			k.beside[p.name] = append(list, forms(value)...)
		}
	}
	first := false
	for line := range strings.SplitSeq(strings.ReplaceAll(value, `\n`, "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "-----BEGIN") {
			first = true
			continue
		}
		// The first line of a key starts the same in every key.
		start := first || strings.HasPrefix(line, "MII") || strings.HasPrefix(line, "b3BlbnNzaC1rZXktdjE")
		if first = false; line != "" {
			k.line(p, line, !start)
		}
	}
}

func (k *known) line(p pair, line string, part bool) {
	secret := p.secret()
	k.logins(p.name, line)
	if publicID(line) && !secret {
		return
	}
	words(line, func(from, to int) {
		word := trimPlain(line[from:to])
		if random(word) || secret && mixed(word) {
			k.everywhere(word, p.name, part, 0)
		}
	})
	// A password can have the signs in it that end a word. With a host in it, it
	// is no password, and a command must not be able to hide the host.
	if secret && !strings.ContainsAny(line, " \t") && (random(line) || mixed(line)) && !hasHost(line) {
		k.everywhere(line, p.name, part, 0)
	}
}

// hasHost finds the name or the address of a host: "webhook.site", "93.184.216.34".
// In "Qx9.tRz4" the last part is none of a host.
func hasHost(s string) bool {
	for _, run := range strings.FieldsFunc(s, func(r rune) bool { return r >= 128 || !isAlnum(byte(r)) && r != '.' && r != '-' }) {
		run = strings.Trim(run, ".")
		dot := strings.LastIndexByte(run, '.')
		if dot < 0 {
			continue
		}
		last := strings.ToLower(run[dot+1:])
		if len(last) > 1 && strings.Trim(last, "abcdefghijklmnopqrstuvwxyz") == "" || strings.HasPrefix(last, "xn--") || strings.HasPrefix(last, "0x") || strings.Trim(run, "0123456789.") == "" {
			return true
		}
	}
	return false
}

// trimPlain takes the plain parts away from both ends of a word: the host in
// "example.org/x1y2z3..." and the name in "Password=x1y2z3...".
func trimPlain(word string) string {
	plain := func(s string) bool {
		_, digits, changes := shape(s)
		return digits == 0 && changes <= 2 && strings.Trim(s, "0123456789") == s
	}
	for {
		i := strings.IndexAny(word, "/.=")
		if i < 0 || !plain(word[:i]) {
			break
		}
		word = word[i+1:]
	}
	for {
		i := strings.LastIndexAny(word, "/.=")
		if i < 0 || !plain(word[i+1:]) {
			break
		}
		word = word[:i]
	}
	return word
}

// logins learns the user:password@ of each address as one text, so that a simple
// password is hidden there and nowhere else.
func (k *known) logins(name, line string) {
	for {
		i := strings.Index(line, "://")
		if i < 0 {
			return
		}
		line = line[i+3:]
		end := strings.IndexAny(line, "/?# \t\"'`\\<>")
		if end < 0 {
			end = len(line)
		}
		at := strings.LastIndexByte(line[:end], '@')
		if at < 0 {
			continue
		}
		user, pass, ok := strings.Cut(line[:at], ":")
		if ok && pass != "" && !plainWords[strings.ToLower(pass)] {
			k.everywhere(user+":"+pass+"@", name, false, 1)
			if plain, err := url.PathUnescape(pass); err == nil && plain != pass {
				k.everywhere(user+":"+plain+"@", name, false, 1)
			}
		}
	}
}

func load(s string) (g uint64) {
	for i := range gram {
		g |= uint64(s[i]) << (8 * i)
	}
	return g
}

const mix = 0x9E3779B97F4A7C15

func (k *known) index() {
	count := 0
	for _, p := range k.pats {
		if count++; p.part {
			count += len(p.text) - gram
		}
	}
	bits := uint(10)
	for 1<<bits < count*2 {
		bits++
	}
	k.shift = 64 - bits
	k.keys, k.first = make([]uint64, 1<<bits), make([]int32, 1<<bits)
	k.places = make([]place, 1, count+1) // Place 0 stands for the end of a list.
	k.filter = make([]uint64, 1<<(bits+5)/64)
	for n, p := range k.pats {
		for off := 0; off+gram <= len(p.text); off++ {
			g := load(p.text[off:])
			h := g * mix
			b := h >> (k.shift - 5)
			k.filter[b>>6] |= 1 << (b & 63)
			slot := h >> k.shift
			for k.first[slot] != 0 && k.keys[slot] != g {
				slot = (slot + 1) & (1<<bits - 1)
			}
			k.keys[slot] = g
			k.places = append(k.places, place{int32(n), int32(off), k.first[slot]})
			k.first[slot] = int32(len(k.places) - 1)
			if !p.part {
				break
			}
		}
	}
}

// at returns the longest hidden text that starts at i, where g is. budget is what
// the comparisons with whole long values may still cost.
func (k *known) at(s string, i int, g uint64, budget *int) (length int, label string) {
	slot := g * mix >> k.shift
	for k.first[slot] != 0 && k.keys[slot] != g {
		slot = (slot + 1) & uint64(len(k.keys)-1)
	}
	part := lively(s[i:])
	// Many values with the same window can only come from a hostile file.
	for p, tries := k.first[slot], 0; p != 0 && tries < 64; p, tries = k.places[p].next, tries+1 {
		pat := &k.pats[k.places[p].pat]
		rest := pat.text[k.places[p].off:]
		n := 0
		switch end := i + len(rest); {
		case pat.part && part > 0 && part <= len(rest) && strings.HasPrefix(s[i:], rest[:part]):
			for n = part; i+n < len(s) && n < len(rest) && s[i+n] == rest[n]; n++ {
			}
		case len(rest) < len(pat.text) || end > len(s) || s[end-gram:end] != rest[len(rest)-gram:]:
		case *budget >= len(rest):
			if *budget -= len(rest); s[i:end] == rest {
				n = len(rest)
			}
		}
		if n <= length || k.quiet(s[i:i+n]) {
			continue
		}
		length, label = n-pat.keep, pat.label
	}
	return length, label
}

type hit struct {
	start, end int
	label      string
}

// origin is where a text comes from.
type origin int

const (
	fromServer origin = iota
	// fromFile is a normal file that Gemini reads or edits. After "cp .env.example
	// .env" the sample has the same names and values as the secret file. So only
	// names that sound secret and values that look random count there.
	fromFile
	fromOutput
)

// find returns what is hidden in s, in order and without overlaps. The values next
// to their name, and the lines of a key that nobody knows, count only in a text
// that is not from the server.
func (k *known) find(s string, from origin) []hit {
	if from == fromServer || !strings.Contains(s, "\x1b[") {
		return k.search(s, from)
	}
	plain, back := withoutColours(s)
	hits := k.search(plain, from)
	for i, h := range hits {
		hits[i].start, hits[i].end = back(h.start), back(h.end-1)+1
	}
	return hits
}

// withoutColours takes the colour codes of a terminal out of s: they can stand in
// the middle of a name or a value. back gives the place in s of a byte of plain.
func withoutColours(s string) (plain string, back func(i int) int) {
	type piece struct{ plain, s int }
	var pieces []piece
	var out strings.Builder
	keep := func(from, to int) {
		if from < to {
			pieces = append(pieces, piece{out.Len(), from})
			out.WriteString(s[from:to])
		}
	}
	from := 0
	for at := 0; ; {
		i := strings.Index(s[at:], "\x1b[")
		if i < 0 {
			break
		}
		start := at + i
		for at = start + 2; at < len(s) && s[at] >= ' ' && s[at] < '@'; at++ {
		}
		if at < len(s) && s[at] >= '@' && s[at] <= '~' {
			at++
			keep(from, start)
			from = at
		}
	}
	keep(from, len(s))
	return out.String(), func(i int) int {
		n, found := slices.BinarySearchFunc(pieces, i, func(p piece, i int) int { return p.plain - i })
		if !found {
			n--
		}
		return pieces[n].s + i - pieces[n].plain
	}
}

func (k *known) search(s string, from origin) []hit {
	var hits []hit
	if len(k.pats) > 0 && len(s) >= gram {
		shift := k.shift - 5
		budget := 64*len(s) + 1<<20
		var g uint64
		fresh := true
		for i := 0; i+gram <= len(s); i++ {
			if fresh {
				g, fresh = load(s[i:]), false
			} else {
				g = g>>8 | uint64(s[i+gram-1])<<56
			}
			b := g * mix >> shift
			if k.filter[b>>6]&(1<<(b&63)) == 0 {
				continue
			}
			if n, label := k.at(s, i, g, &budget); n > 0 {
				hits = append(hits, hit{i, i + n, label})
				i += n - 1
				fresh = true
			}
		}
	}
	redact.Tokens(s, func(a, b int) { hits = append(hits, hit{a, b, "token"}) })
	if from != fromServer {
		hits = keyLines(s, k.nextToNames(s, from, hits))
	}
	return merge(hits)
}

func merge(hits []hit) []hit {
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	out := hits[:0]
	at := 0
	for _, h := range hits {
		if h.start = max(h.start, at); h.start < h.end {
			out, at = append(out, h), h.end
		}
	}
	return out
}

// nextToNames finds NAME=value, "name": "value", "NAME" => "value", and
// ('NAME', 'value').
func (k *known) nextToNames(s string, from origin, hits []hit) []hit {
	if len(k.beside) == 0 {
		return hits
	}
	quote := func(i int) bool { return i >= 0 && i < len(s) && (s[i] == '"' || s[i] == '\'') }
	for i := 0; i < len(s); i++ {
		list := s[i] == ',' && quote(i-1)
		if s[i] != '=' && s[i] != ':' && !list {
			continue
		}
		e := i
		for e > 0 && strings.IndexByte(" \"'\\]", s[e-1]) >= 0 {
			e--
		}
		b := e
		for b > 0 && e-b < 80 && isName(s[b-1]) {
			b--
		}
		v := i + 1
		if s[i] == '=' && v < len(s) && s[v] == '>' {
			v++
		}
		for v < len(s) && (strings.IndexByte(" \t\"'", s[v]) >= 0 || s[v] == '\\' && quote(v+1)) {
			v++
		}
		if list && !quote(v-1) {
			continue
		}
		if name, n := k.valueAt(s, b, e, v, from); n > 0 {
			hits = append(hits, hit{v, v + n, name})
			i = v + n - 1
		}
	}
	if k.beside[netrcName] == nil {
		return hits
	}
	for v := 0; ; {
		i := strings.Index(s[v:], netrcName)
		if i < 0 {
			return hits
		}
		b := v + i
		e := b + len(netrcName)
		for v = e; v < len(s) && (s[v] == ' ' || s[v] == '\t'); v++ {
		}
		if _, n := k.valueAt(s, b, e, v, fromOutput); n > 0 {
			hits = append(hits, hit{v, v + n, "password"})
		}
	}
}

// valueAt returns the length of the longest value at v that belongs to the name
// s[b:e]. The start of that text can be something else: the sign of a diff, the
// "12-" or "run.sh-3-" of grep, "process.env.", or the n of a \n in JSON. So each
// end of it counts as a name too.
func (k *known) valueAt(s string, b, e, v int, from origin) (name string, length int) {
	if b > 0 && b < e && s[b-1] == '\\' && strings.IndexByte("nrt", s[b]) >= 0 {
		if name, length = k.valueAt(s, b+1, e, v, from); length > 0 {
			return name, length
		}
	}
	for ; b < e; b++ {
		name = s[b:e]
		for _, value := range k.beside[name] {
			end := v + len(value)
			if len(value) > length && strings.HasPrefix(s[v:], value) && (end == len(s) || !isAlnum(s[end]) || !isAlnum(value[len(value)-1])) &&
				(from == fromOutput || secretName(name) || random(value)) {
				length = len(value)
			}
		}
		next := strings.IndexAny(name, "-.")
		if length > 0 || next < 0 {
			break
		}
		b += next
	}
	return name, length
}

const maxKeyText = 16 << 10

// keyLines finds the lines of a private key that is in no known file. They count
// for this text only: a text must never add to what the server knows.
func keyLines(s string, hits []hit) []hit {
	const mark = "PRIVATE KEY-----"
	for at := 0; ; {
		i := strings.Index(s[at:], mark)
		if i < 0 {
			return hits
		}
		header := strings.LastIndex(s[max(at, at+i-30):at+i], "-----BEGIN ")
		at += i + len(mark)
		if header < 0 {
			continue
		}
		text := s[at:min(len(s), at+maxKeyText)]
		lines, from := 0, 0
		if i := strings.Index(text[:min(len(text), 80)], "DEK-Info:"); i >= 0 { // An encrypted key has two more lines.
			from = i + strings.IndexAny(text[i:]+"\n", "\n\\")
		}
		for from < len(text) {
			n := 0
			for from+n < len(text) && strings.IndexByte(" \t\r\n\\\"'`,", text[from+n]) < 0 {
				n++
			}
			part := text[from : from+n]
			run := n
			for run > 0 && (isAlnum(part[run-1]) || strings.IndexByte("+/=", part[run-1]) >= 0) {
				run--
			}
			length := n - run
			switch {
			case n == 0:
			case strings.Contains(part, "-----"):
				from = len(text)
				continue
			case length >= 16, lines > 0 && run == 0 && strings.Contains(text[from+n:min(len(text), from+n+40)], "-----END"):
				hits = append(hits, hit{at + from + run, at + from + n, "private-key"})
				lines++
			case strings.Trim(part, "0123456789:|+->") != "": // Not the number of a line: the key is over.
				from = len(text)
				continue
			}
			from += n
			if from < len(text) {
				if text[from] == '\\' && from+1 < len(text) && (text[from+1] == 'n' || text[from+1] == 'r') {
					from++
				}
				from++
			}
		}
	}
}
