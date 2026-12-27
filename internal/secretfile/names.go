// Package secretfile knows which files of a project hold secrets. It shows such
// a file without its values, finds these values in other text, and puts them
// back when Gemini writes the file.
//
// It stops accidents and honest reading. It does not stop a steered Gemini: a
// command such as "rev .env" prints the values in a form that nothing here knows.
package secretfile

import (
	"path/filepath"
	"strings"
)

// Format says how the values of a file are found.
type Format int

const (
	None  Format = iota // A normal file.
	Lines               // NAME=value, name: value, INI, TOML, YAML, .npmrc
	Bare                // Each line is a login: .netrc, .git-credentials
	JSON
	// Loose is a .json or .csv file that only has a word such as "secrets" in its
	// name. A translation can have such a name too, so only what looks random is hidden.
	Loose
	Key // PEM, or an unknown text of which nothing is shown.
)

// templates are parts of the name of a file that is made to be read.
var templates = map[string]bool{
	"example": true, "sample": true, "template": true, "tmpl": true, "tpl": true, "dist": true, "defaults": true, "schema": true,
}

var byName = map[string]Format{
	".envrc": Lines, ".flaskenv": Lines, ".dev.vars": Lines, ".npmrc": Lines, ".yarnrc.yml": Lines, ".pypirc": Lines,
	".netrc": Bare, ".git-credentials": Bare, "google-services.json": JSON,
	"id_rsa": Key, "id_dsa": Key, "id_ecdsa": Key, "id_ed25519": Key, "master.key": Key,
}

// FormatOf goes by the name only, so that a walk can ask about each file.
func FormatOf(name string) Format {
	base := strings.ToLower(filepath.Base(name))
	parts := strings.Split(strings.TrimPrefix(base, "."), ".")
	for _, part := range parts {
		if templates[part] {
			return None
		}
	}
	if f, ok := byName[base]; ok {
		return f
	}
	ext := ""
	if len(parts) > 1 {
		ext = parts[len(parts)-1]
	}
	switch {
	case base == ".env", strings.HasPrefix(base, ".env.") && ext != "ts" && ext != "js", strings.HasPrefix(base, ".env-"), strings.HasPrefix(base, ".env_"):
		return Lines
	case ext == "env" || ext == "tfvars":
		return Lines
	case ext == "tfstate" || strings.HasSuffix(base, ".tfstate.backup") || strings.HasSuffix(base, ".tfvars.json"):
		return JSON
	case ext == "pem" || ext == "key" || ext == "p8":
		return Key
	}
	stem := base
	if ext != "" {
		stem = strings.TrimSuffix(base, "."+ext)
	}
	word := false
	for _, w := range strings.FieldsFunc(stem, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		switch w {
		case "secret", "secrets", "credential", "credentials":
			word = true
		case "serviceaccount", "adminsdk":
			if ext == "json" {
				return JSON
			}
		}
	}
	if ext == "json" && (strings.Contains(stem, "service-account") || strings.Contains(stem, "service_account")) {
		return JSON
	}
	if word {
		switch ext {
		case "json", "csv", "tsv":
			return Loose
		case "", "yml", "yaml", "toml", "ini", "properties", "cfg", "conf", "txt":
			return Lines
		}
	}
	return None
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isAlnum(c byte) bool  { return isLetter(c) || isDigit(c) }
func isName(c byte) bool   { return isAlnum(c) || c == '_' || c == '-' || c == '.' }

// kind is 1 for a digit, 2 for a small letter, 3 for a capital, 0 for a sign.
func kind(c byte) int {
	switch {
	case isDigit(c):
		return 1
	case c >= 'a' && c <= 'z':
		return 2
	case isLetter(c):
		return 3
	}
	return 0
}

// shape counts the letters and digits of s, the changes between a letter and a
// digit, and the changes between small letters, capitals, and digits. A sign
// between two of them makes no change.
func shape(s string) (count, digits, changes int) {
	for i := 0; i < len(s); i++ {
		now := kind(s[i])
		if now == 0 {
			continue
		}
		count++
		if i == 0 || kind(s[i-1]) == 0 || kind(s[i-1]) == now {
			continue
		}
		changes++
		if now == 1 || kind(s[i-1]) == 1 {
			digits++
		}
	}
	return count, digits, changes
}

// random is true for what a program made up, whatever its name is.
func random(s string) bool {
	count, digits, _ := shape(s)
	return count >= 16 && digits >= 3
}

// mixed is a weaker test, for a value whose name says that it is secret.
func mixed(s string) bool {
	count, _, changes := shape(s)
	return count >= 16 && changes >= 5 && !strings.ContainsAny(s, " \t")
}

// lively is the test for a part of a random value. Without it, the plain part of
// "x1y2z3a4b5c6d7e8core.hooksPath" would hide that word wherever it stands. The
// digit tells such a part from a name like WaitMsBeforeAsync. It returns the length
// from which on s is such a part, or 0. A plain start of more than 64 bytes is not
// followed: 60 values with the same long start made each byte of a text cost 60
// long comparisons.
func lively(s string) int {
	digit, changes := false, 0
	for i := 1; i < min(len(s), 64); i++ {
		old, now := kind(s[i-1]), kind(s[i])
		if old == 0 || now == 0 || old == now {
			continue
		}
		changes++
		if digit = digit || old == 1 || now == 1; digit && changes >= 3 {
			return max(i+1, partMin)
		}
	}
	return 0
}

// publicID is true for the form of a commit id, a checksum, or a project id. Such
// a value is no secret when its name does not say so.
func publicID(s string) bool {
	hex := func(s string) bool { return strings.Trim(s, "0123456789abcdefABCDEF") == "" }
	if len(s) == 40 || len(s) == 64 {
		return hex(s)
	}
	parts := strings.Split(s, "-")
	if len(s) != 36 || len(parts) != 5 {
		return false
	}
	for i, n := range []int{8, 4, 4, 4, 12} {
		if len(parts[i]) != n || !hex(parts[i]) {
			return false
		}
	}
	return true
}
