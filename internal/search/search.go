// Package search implements list_dir, grep_search, and find_by_name.
package search

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gemfingers/internal/files"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

const (
	maxList          = 500
	maxHits          = 100
	maxGrepFileBytes = 10 * 1024 * 1024
)

var skipDirs = map[string]struct{}{
	".git": {}, "node_modules": {}, ".venv": {}, "__pycache__": {}, "dist": {},
}

// Allow returns the canonical form of a path that may be visited, or an error.
// Files are opened by that form, which contains no links.
type Allow func(path string) (string, error)

func (allow Allow) ok(path string) bool {
	_, err := allow(path)
	return err == nil
}

// found is one entry of a walk. clean is the canonical form of path.
type found struct {
	path, clean string
	info        fs.FileInfo
}

// missed counts what a search left out, so that "No matches" does not stand for
// a file that nobody looked at. Paths that Allow refuses are not counted, because
// the reply must not give them away.
type missed struct{ large, binary, files, folders int }

// note is the line about m for the end of a reply, or "".
func (m missed) note() string {
	var parts []string
	add := func(n int, one, more string) {
		if n == 1 {
			parts = append(parts, "1 "+one)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %s", n, more))
		}
	}
	add(m.large, "file larger than 10 MB", "files larger than 10 MB")
	add(m.binary, "binary file", "binary files")
	add(m.files, "file that could not be read", "files that could not be read")
	add(m.folders, "folder that could not be read", "folders that could not be read")
	if len(parts) == 0 {
		return ""
	}
	note := "\nNot searched: " + strings.Join(parts, ", ") + "."
	if m.large > 0 {
		note += " Search large files with grep in run_command."
	}
	return note
}

// unread counts a file that could not be opened or read. A link that leads
// nowhere, a link to a folder, and a pipe have no text of their own.
func (m *missed) unread(err error) {
	var refused *toolerr.Error
	if !errors.Is(err, fs.ErrNotExist) && !errors.As(err, &refused) {
		m.files++
	}
}

// ListDir lists one directory inside root. Names are sorted. Directories gain a trailing slash.
func ListDir(root, path string, allow Allow) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", toolerr.New("path is not a directory")
	}
	entries, err := files.ReadDir(root, path)
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var names []string
	for _, entry := range entries {
		full := filepath.Join(path, entry.Name())
		if !allow.ok(full) {
			continue
		}
		suffix := ""
		if st, err := os.Stat(full); err == nil && st.IsDir() {
			suffix = "/"
		}
		names = append(names, entry.Name()+suffix)
	}
	shown := names
	extra := ""
	if len(names) > maxList {
		shown = names[:maxList]
		extra = fmt.Sprintf("\n... %d more entries omitted", len(names)-maxList)
	}
	return fmt.Sprintf("%d entries in %s\n%s%s", len(names), path, strings.Join(shown, "\n"), extra), nil
}

// GrepSearch searches the contents of the files under path, which is inside root.
func GrepSearch(root, path, query string, caseInsensitive, isRegex bool, allow Allow) (string, error) {
	if query == "" {
		return "", toolerr.New("Query must not be empty")
	}
	pattern := query
	if !isRegex {
		pattern = regexp.QuoteMeta(query)
	}
	if caseInsensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", toolerr.Newf("invalid regular expression: %s", err.Error())
	}
	var hits []string
	var left missed
	err = walk(path, false, allow, &left, func(entry found) error {
		if entry.info.IsDir() {
			return nil
		}
		file, info, err := files.Open(root, entry.clean)
		if err != nil {
			left.unread(err)
			return nil
		}
		defer file.Close()
		if info.Size() > maxGrepFileBytes {
			left.large++
			return nil
		}
		head := make([]byte, 2048)
		n, _ := file.Read(head)
		head = head[:n]
		if bytes.IndexByte(head, 0) >= 0 {
			left.binary++
			return nil
		}
		rest, err := io.ReadAll(file)
		if err != nil {
			left.unread(err)
			return nil
		}
		raw := append(head, rest...)
		text := decodeReplace(raw)
		// The search is in the real text. A hit shows the line as read_file does.
		var shown []string
		var numbers []int
		last := 0
		for i, line := range splitKeep(text) {
			if re.MatchString(line) {
				if shown == nil {
					shown, numbers = secretfile.For(root).View(entry.clean, text).Lines()
				}
				if numbers[i] == last { // The same hidden value goes on.
					continue
				}
				last = numbers[i]
				hits = append(hits, fmt.Sprintf("%s:%d:%s", entry.path, last, clipRunes(shown[i], 240)))
				if len(hits) >= maxHits {
					return errStop
				}
			}
		}
		return nil
	})
	if err != nil && err != errStop && err != errMissing {
		return "", err
	}
	if err == errMissing {
		return "", toolerr.New("path does not exist")
	}
	note := left.note()
	if info, err := os.Stat(path); err == nil && !info.IsDir() && note != "" {
		return "", toolerr.New(strings.TrimSpace(note))
	}
	if len(hits) == 0 {
		return "No matches" + note, nil
	}
	if len(hits) >= maxHits {
		return fmt.Sprintf("%d matches, search stopped early\n%s", len(hits), strings.Join(hits, "\n")) + note, nil
	}
	return fmt.Sprintf("%d matches\n%s", len(hits), strings.Join(hits, "\n")) + note, nil
}

// FindByName matches a glob against each file and directory name.
func FindByName(path, pattern string, allow Allow) (string, error) {
	if pattern == "" {
		return "", toolerr.New("Pattern must not be empty")
	}
	var matches []string
	var left missed
	err := walk(path, true, allow, &left, func(entry found) error {
		ok, err := filepath.Match(pattern, entry.info.Name())
		if err != nil {
			return toolerr.Newf("invalid pattern: %s", err.Error())
		}
		if ok {
			matches = append(matches, entry.path)
			if len(matches) >= maxHits {
				return errStop
			}
		}
		return nil
	})
	if err == errMissing {
		return "", toolerr.New("path does not exist")
	}
	if err != nil && err != errStop {
		return "", err
	}
	if len(matches) == 0 {
		return "No matches" + left.note(), nil
	}
	note := ""
	if len(matches) >= maxHits {
		note = " search stopped early"
	}
	return fmt.Sprintf("%d matches%s\n%s", len(matches), note, strings.Join(matches, "\n")) + left.note(), nil
}

var errStop = fmt.Errorf("stop")
var errMissing = fmt.Errorf("missing")

// walk visits the files at or below root, and the folders if includeDirs is set.
// It counts in left what it cannot look at.
func walk(root string, includeDirs bool, allow Allow, left *missed, visit func(found) error) error {
	info, err := os.Stat(root)
	if err != nil {
		return errMissing
	}
	if !info.IsDir() {
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			if clean, err := allow(root); err == nil {
				return visit(found{root, clean, info})
			}
		}
		return nil
	}
	return filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if current == root {
				return toolerr.Newf("%s could not be read", root)
			}
			if !errors.Is(walkErr, fs.ErrNotExist) {
				left.folders++
			}
			return nil
		}
		if current == root {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if _, skip := skipDirs[name]; skip {
				return filepath.SkipDir
			}
			clean, err := allow(current)
			if err != nil {
				return filepath.SkipDir
			}
			if includeDirs {
				info, err := entry.Info()
				if err != nil {
					return nil // The walk goes on and fails at this folder.
				}
				return visit(found{current, clean, info})
			}
			return nil
		}
		// Symlinks to directories are names, not descended into, matching os.walk.
		if _, skip := skipDirs[name]; skip {
			return nil
		}
		clean, err := allow(current)
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			left.unread(err)
			return nil
		}
		return visit(found{current, clean, info})
	})
}

func decodeReplace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

func splitKeep(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for count := 0; count < n && i < len(s); count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}
