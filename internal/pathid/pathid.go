// Package pathid answers one question for the whole server: do two path
// strings name the same place on disk?
//
// macOS volumes ignore letter case and Unicode form, and they reach the same
// folder through /Users and /System/Volumes/Data/Users. A plain string
// comparison misses all of these. Two rules follow, and callers must pick one:
//
//   - To allow something, compare Canonical paths exactly (Same, Within).
//     Canonical resolves symlinks and writes every existing folder the way the
//     disk spells it, so an exact match is a real match.
//   - To deny something, use MaybeSame and MaybeWithin. They also fold case and
//     Unicode form, so a name that does not exist yet is still caught. They may
//     deny too much on a case-sensitive volume, which is the safe side.
package pathid

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const maxLinks = 40

// Canonical returns an absolute path with symlinks resolved and existing
// folders spelled as they are on disk. A missing tail is kept as given.
func Canonical(path string) string {
	resolved := resolve(path, 0)
	dir, tail := deepestDir(resolved)
	spelled := trueSpelling(dir)
	if tail == "" {
		return spelled
	}
	return filepath.Join(spelled, tail)
}

// Same reports whether two Canonical paths are equal. Use it to allow.
func Same(a, b string) bool {
	if a == b {
		return true
	}
	return os.PathSeparator == '\\' && strings.EqualFold(a, b)
}

// Within reports whether a Canonical path is strictly inside parent. Use it to allow.
func Within(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil || rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// MaybeSame reports whether two paths could name the same file. Use it to deny.
func MaybeSame(a, b string) bool { return Key(a) == Key(b) }

// MaybeWithin reports whether path could be strictly inside parent. Use it to deny.
func MaybeWithin(path, parent string) bool { return Within(Key(path), Key(parent)) }

// Key folds a path for deny checks, locks, and maps.
func Key(path string) string {
	cleaned := stripDataVolume(filepath.Clean(path))
	if isASCII(cleaned) {
		return strings.ToLower(cleaned)
	}
	folded := norm.NFD.String(cases.Fold().String(norm.NFD.String(cleaned)))
	return filepath.Clean(folded)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// deepestDir splits path into its deepest existing directory and the rest.
func deepestDir(path string) (dir, tail string) {
	dir = path
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir, tail
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir, tail
		}
		tail = filepath.Join(filepath.Base(dir), tail)
		dir = parent
	}
}

// resolve follows symlinks before ".." is applied, as the kernel does, and
// keeps a missing tail under the resolved parent.
func resolve(path string, depth int) string {
	if depth > maxLinks {
		return filepath.Clean(path)
	}
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return filepath.Clean(path)
		}
		path = abs
	}
	sep := string(os.PathSeparator)
	vol := filepath.VolumeName(path)
	parts := strings.FieldsFunc(path[len(vol):], func(r rune) bool { return r == os.PathSeparator || r == '/' })
	current := vol + sep
	var pending []string
	for i, part := range parts {
		switch {
		case part == ".":
			continue
		case part == ".." && len(pending) > 0:
			pending = pending[:len(pending)-1]
			continue
		case part == "..":
			current = filepath.Dir(current)
			continue
		case len(pending) > 0:
			pending = append(pending, part)
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			pending = append(pending, part)
			continue
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current = next
			continue
		}
		target, err := os.Readlink(next)
		if err != nil {
			pending = append(pending, part)
			continue
		}
		if !filepath.IsAbs(target) {
			target = current + sep + target
		}
		if rest := parts[i+1:]; len(rest) > 0 {
			target += sep + strings.Join(rest, sep)
		}
		return resolve(target, depth+1)
	}
	return filepath.Join(append([]string{current}, pending...)...)
}
