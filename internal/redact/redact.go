// Package redact removes secrets from text before it is stored or shown.
//
// It finds four things: private key blocks, tokens with a known form, the
// password in a URL, and the value next to a name that sounds secret, such as
// API_KEY=..., "password": "..." or --token .... It reads the text once and uses
// no regular expressions, so 1 MB takes a few milliseconds.
//
// It cannot find a secret that has no known form and no telling name. When it is
// not sure, it removes too much.
package redact

import (
	"slices"
	"strings"
)

// Mark replaces a secret.
const Mark = "[REDACTED]"

// Text returns s without the secrets that it can find. The input can be plain
// text or JSON, also JSON inside a JSON string.
func Text(s string) string {
	var out strings.Builder
	done := 0
	for i := 0; i < len(s); {
		var start, end int
		switch c := s[i]; {
		case c == '=' || c == ':':
			start, end = pairValue(s, i)
		case c == '-' && strings.HasPrefix(s[i:], "-----BEGIN "):
			start, end = keyBlock(s, i)
		case c == '-' && strings.HasPrefix(s[i:], "--"):
			start, end = flagValue(s, i)
		case tokenStart[c] && atWordStart(s, i):
			start, end = token(s, i)
		}
		if end <= start {
			i++
			continue
		}
		out.WriteString(s[done:start])
		out.WriteString(Mark)
		done, i = end, end
	}
	if done == 0 {
		return s
	}
	out.WriteString(s[done:])
	return out.String()
}

// keyBlock covers a private key up to its END line. Without that line the text
// was cut, and the rest is the key.
func keyBlock(s string, i int) (int, int) {
	header, _, ok := strings.Cut(s[i+len("-----BEGIN "):], "-----")
	if !ok || !strings.Contains(header, "PRIVATE KEY") || len(header) > 40 {
		return 0, 0
	}
	end := strings.Index(s[i:], "-----END ")
	if end < 0 {
		return i, len(s)
	}
	end += i + len("-----END ")
	if tail := strings.Index(s[end:], "-----"); tail >= 0 {
		return i, end + tail + len("-----")
	}
	return i, len(s)
}

// tokenForms are the starts of well-known tokens and the least number of
// characters after them. Strict ones have only letters and digits.
var tokenForms = []struct {
	prefix string
	least  int
	strict bool
}{
	{"ghp_", 20, true}, {"gho_", 20, true}, {"ghu_", 20, true}, {"ghs_", 20, false}, {"ghr_", 20, true}, {"github_pat_", 20, false},
	{"AIza", 30, false}, {"ya29.", 20, false}, {"GOCSPX-", 20, false}, {"1//0", 30, false},
	{"AKIA", 16, true}, {"ASIA", 16, true},
	{"sk-", 20, false}, {"sk_live_", 16, true}, {"rk_live_", 16, true},
	{"xoxa-", 10, false}, {"xoxb-", 10, false}, {"xoxe-", 10, false}, {"xoxe.", 10, false}, {"xoxp-", 10, false}, {"xoxr-", 10, false}, {"xoxs-", 10, false}, {"xapp-", 10, false},
	{"npm_", 30, true}, {"glpat-", 16, false}, {"hf_", 30, true},
	{"vcp_", 20, true}, {"vci_", 20, true}, {"vca_", 20, true}, {"vcr_", 20, true}, {"vck_", 20, true},
	{"sbp_", 30, false}, {"sb_secret_", 16, false},
}

// tokenStart holds the first characters of tokens, JWTs, and "Bearer".
var tokenStart = func() (set [256]bool) {
	for _, form := range tokenForms {
		set[form.prefix[0]] = true
	}
	set['e'], set['b'], set['B'] = true, true, true
	return set
}()

// Tokens calls found with the limits of each token with a known form. Unlike in
// a log, a word after "Bearer" needs a digit: source code and documents are full
// of such words.
func Tokens(s string, found func(start, end int)) {
	for i := 0; i < len(s); i++ {
		if !tokenStart[s[i]] || !atWordStart(s, i) {
			continue
		}
		start, end := token(s, i)
		if end <= start || start > i && !strings.ContainsAny(s[start:end], "0123456789") {
			continue
		}
		found(start, end)
		i = end - 1
	}
}

func token(s string, i int) (int, int) {
	rest := s[i:]
	if len(rest) > 7 && strings.EqualFold(rest[:7], "bearer ") {
		start := i + 7
		if n := run(s[start:], isBearerChar); n >= 16 {
			return start, start + n
		}
		return 0, 0
	}
	// Look at a short part first. The full length counts only after a match, so
	// that many false starts in one text do not take long.
	short := rest[:min(len(rest), 128)]
	if strings.HasPrefix(rest, "eyJ") {
		// A JWT has three parts with dots between them.
		if run(short, isAlnum) < 10 || strings.Count(rest[:run(rest[:min(len(rest), 4096)], isTokenChar)], ".") < 2 {
			return 0, 0
		}
		return i, i + run(rest, isTokenChar)
	}
	for _, form := range tokenForms {
		if !strings.HasPrefix(rest, form.prefix) {
			continue
		}
		ok := isTokenChar
		if form.strict {
			ok = isAlnum
		}
		// Without a digit it is a name, such as the CSS class sk-loading-...
		body := short[len(form.prefix):]
		body = body[:run(body, ok)]
		if len(body) >= form.least && strings.ContainsAny(body, "0123456789") {
			return i, i + len(form.prefix) + run(rest[len(form.prefix):], ok)
		}
	}
	return 0, 0
}

// pairValue looks at "name=value" or "name: value" around the sign at i.
func pairValue(s string, i int) (int, int) {
	if strings.HasPrefix(s[i:], "://") {
		return urlPassword(s, i+3)
	}
	before, after := i, i+1
	switch {
	case s[i] == '=' && i > 0 && s[i-1] == ':': // name := value
		before--
	case strings.HasPrefix(s[i:], "=>"): // "name" => value
		after++
	case strings.HasPrefix(s[i:], `=\`) && strings.HasPrefix(strings.TrimLeft(s[after:], `\`), "u003e"): // => in JSON
		after = strings.IndexByte(s[after:], 'e') + after + 1
	case strings.HasPrefix(s[i:], "==") || strings.HasPrefix(s[i:], "=~") || strings.HasPrefix(s[i:], ":=") || strings.HasPrefix(s[i:], "::"):
		return 0, 0 // a comparison, the start of :=, or a::b
	}
	name := nameBefore(s, before)
	if wholeLine(name) {
		start, quoted := openQuote(s, skipSpaces(s, after))
		if quoted == "" {
			return start, start + run(s[start:], func(c byte) bool { return c != '\n' && c != '\r' && c != '"' && c != '\'' && c != '\\' })
		}
		return start, closeQuote(s, start, quoted)
	}
	if !SecretName(name) {
		return 0, 0
	}
	return value(s, skipSpaces(s, after))
}

// flagValue looks at "--name value" at i. "--name=value" is a pair.
func flagValue(s string, i int) (int, int) {
	name := s[i+2 : min(len(s), i+66)]
	name = name[:run(name, isNameChar)]
	after := i + 2 + len(name)
	if strings.HasPrefix(name, "-") || after >= len(s) || s[after] != ' ' || !SecretName(name) {
		return 0, 0
	}
	start := skipSpaces(s, after)
	if start < len(s) && s[start] == '-' {
		return 0, 0 // the next flag
	}
	return value(s, start)
}

// value returns the limits of the quoted or bare value at i.
func value(s string, i int) (int, int) {
	start, quote := openQuote(s, i)
	if quote != "" {
		return start, closeQuote(s, start, quote)
	}
	if strings.HasPrefix(s[start:], "$(") || strings.HasPrefix(s[start:], "${") {
		return 0, 0 // the shell computes it, so it is not in the text
	}
	end := start
	for end < len(s) && !strings.ContainsRune(" \t\r\n\"'`", rune(s[end])) && !lineEscape(s, end) {
		end++
	}
	if plainWords[strings.ToLower(strings.Trim(s[start:end], "{}[](),;"))] {
		return 0, 0
	}
	return start, end
}

// plainWords are values that tell nothing: types, switches, and empty values.
var plainWords = map[string]bool{
	"": true, "true": true, "false": true, "null": true, "nil": true, "none": true, "undefined": true,
	"string": true, "str": true, "bytes": true, "number": true, "int": true, "bool": true, "boolean": true, "any": true, "required": true, "optional": true,
}

// openQuote returns the position after an opening quote and that quote, with its
// backslashes when the text is JSON inside a string.
func openQuote(s string, i int) (int, string) {
	n := i + run(s[i:], func(c byte) bool { return c == '\\' })
	if n < len(s) && (s[n] == '"' || s[n] == '\'' || n == i && s[n] == '`') {
		return n + 1, s[i : n+1]
	}
	return i, ""
}

// closeQuote returns the end of a quoted value. A quote that is not closed on
// its line ends there, so one lone quote cannot hide the rest of a file.
func closeQuote(s string, i int, quote string) int {
	own := len(quote) - 1 // backslashes that belong to the quote itself
	for i < len(s) {
		slashes := run(s[i:], func(c byte) bool { return c == '\\' })
		next := i + slashes
		if next == len(s) {
			break
		}
		switch c := s[next]; {
		case c == quote[own] && slashes >= own && (slashes-own)/(own+1)%2 == 0:
			return next - own
		case c == '\n' && slashes == 0, (c == 'n' || c == 'r') && own > 0 && slashes == own:
			return i
		}
		i = next + 1
	}
	return len(s)
}

// lineEscape reports whether \n, \r, \t, or an escaped quote starts at i. JSON
// writes the end of a line or a string like this.
func lineEscape(s string, i int) bool {
	return s[i] == '\\' && i+1 < len(s) && strings.IndexByte("nrt\"'", s[i+1]) >= 0
}

// urlPassword finds the password in scheme://user:password@host. i is after "//".
func urlPassword(s string, i int) (int, int) {
	end := i + run(s[i:], func(c byte) bool { return c > ' ' && strings.IndexByte("/?#\"'`\\<>", c) < 0 })
	at := strings.LastIndexByte(s[i:end], '@')
	colon := strings.IndexByte(s[i:end], ':')
	if colon < 0 || at <= colon+1 {
		return 0, 0
	}
	return i + colon + 1, i + at
}

// nameBefore returns the name that ends before i, without quotes.
func nameBefore(s string, i int) string {
	for i > 0 && s[i-1] == ' ' {
		i--
	}
	if i > 0 && (s[i-1] == '"' || s[i-1] == '\'') {
		i--
		for i > 0 && s[i-1] == '\\' {
			i--
		}
	}
	start := i
	for start > 0 && i-start < 64 && isNameChar(s[start-1]) {
		start--
	}
	// The n of a JSON "\n" and the u0026 of "\u0026" are not part of the name.
	if start > 0 && start < i && s[start-1] == '\\' {
		if start++; s[start-1] == 'u' {
			start = min(start+4, i)
		}
	}
	return s[start:i]
}

// wholeLine names are headers whose value has several words.
func wholeLine(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "set-cookie":
		return true
	}
	return false
}

var (
	secretWords = []string{"secret", "secrets", "token", "password", "passwords", "passwd", "passphrase", "passcode", "credential", "credentials", "apikey", "pwd", "pat", "pass", "auth"}
	// A key is secret when one of these comes before it. Others are in capitals.
	keyWords  = []string{"api", "access", "private", "secret", "signing", "signature", "encryption", "encrypt", "service", "master", "auth", "account", "admin", "role", "anon", "shared", "license", "webhook", "deploy", "ssh", "app"}
	plainKeys = []string{"public", "primary", "foreign", "sort", "cache", "partition", "publishable"}
	// After these words the name is about the secret and does not hold it.
	aboutWords = []string{"count", "type", "limit", "length", "len", "size", "budget", "usage", "url", "uri", "name", "path", "file", "field", "index", "expiry", "expires", "ttl", "endpoint", "env"}
)

// SecretName reports whether a variable or field with this name holds a secret.
func SecretName(name string) bool {
	words := splitName(name)
	if len(words) == 0 || slices.Contains(aboutWords, words[len(words)-1]) {
		return false
	}
	for i, word := range words {
		switch word {
		case "pass", "pat": // "PASS: TestLogin" is a test result
			if len(words) == 1 {
				continue
			}
		case "pwd": // PWD and OLDPWD are folders
			if name == "PWD" {
				continue
			}
		case "auth":
			if name != "_auth" { // .npmrc
				continue
			}
		case "key", "keys":
			if i == 0 || slices.Contains(plainKeys, words[i-1]) {
				continue
			}
			if name == strings.ToUpper(name) || slices.Contains(keyWords, words[i-1]) {
				return true
			}
		}
		if slices.Contains(secretWords, word) {
			return true
		}
	}
	return false
}

// splitName splits SUPABASE_KEY, api-key, and accessToken into small words.
func splitName(name string) []string {
	var words []string
	start := 0
	add := func(end int) {
		if end > start {
			words = append(words, strings.ToLower(name[start:end]))
		}
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c == '_' || c == '-':
			add(i)
			start = i + 1
		case isUpper(c) && i > start && (!isUpper(name[i-1]) || i+1 < len(name) && name[i+1] >= 'a' && name[i+1] <= 'z'):
			add(i)
			start = i
		}
	}
	add(len(name))
	return words
}

// atWordStart reports whether a word starts at i, also after a JSON "\n".
func atWordStart(s string, i int) bool {
	return i == 0 || !isAlnum(s[i-1]) && s[i-1] != '_' || i > 1 && lineEscape(s, i-2)
}

func skipSpaces(s string, i int) int {
	return i + run(s[i:], func(c byte) bool { return c == ' ' || c == '\t' })
}

// run counts how many bytes at the start of s pass the test.
func run(s string, ok func(byte) bool) int {
	n := 0
	for n < len(s) && ok(s[n]) {
		n++
	}
	return n
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || isUpper(c) || c >= '0' && c <= '9'
}

func isNameChar(c byte) bool { return isAlnum(c) || c == '_' || c == '-' }

func isTokenChar(c byte) bool { return isNameChar(c) || c == '.' }

func isBearerChar(c byte) bool { return isTokenChar(c) || strings.IndexByte("~+/=", c) >= 0 }
