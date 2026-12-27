// Package files implements the read, write, and edit behavior of the Python tools.
package files

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

const (
	MaxLines      = 800
	MaxBytes      = 46_080
	MaxFileBytes  = 100 * 1024 * 1024
	MaxImageBytes = 5 * 1024 * 1024
)

var bom = []byte{0xef, 0xbb, 0xbf}

var imageMIMEs = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// Absolute requires an absolute path and cleans it without resolving symlinks.
func Absolute(raw string) (string, error) {
	if !filepath.IsAbs(raw) {
		return "", toolerr.New("Path must be an absolute path")
	}
	return filepath.Clean(raw), nil
}

// ReadFile returns numbered text without secret values. path must be canonical
// and inside root.
func ReadFile(root, path string, startLine, endLine, byteOffset *int) (string, error) {
	text, _, err := Read(root, path, startLine, endLine, byteOffset)
	return text, err
}

// Read is ReadFile that also gives the same lines as they are in the file, with
// their line ends and without header and numbers. plain is nil for a binary file.
func Read(root, path string, startLine, endLine, byteOffset *int) (text string, plain *string, err error) {
	if startLine != nil && *startLine < 1 {
		return "", nil, toolerr.Newf("invalid StartLine %d: must be at least 1", *startLine)
	}
	if endLine != nil && *endLine < 1 {
		return "", nil, toolerr.Newf("invalid EndLine %d: must be at least 1", *endLine)
	}
	if startLine != nil && endLine != nil && *startLine > *endLine {
		return "", nil, toolerr.Newf("invalid line range: StartLine %d is greater than EndLine %d", *startLine, *endLine)
	}
	if byteOffset != nil && *byteOffset < 0 {
		return "", nil, toolerr.Newf("invalid ByteOffset %d: must be non-negative", *byteOffset)
	}
	file, info, err := Open(root, path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil, toolerr.New("file does not exist")
		}
		return "", nil, err
	}
	defer file.Close()
	data, err := readAll(file, info, path)
	if err != nil {
		return "", nil, err
	}
	if len(data) == 0 {
		return "File is empty", new(string), nil
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return fmt.Sprintf("Binary file, %d bytes. It was not inlined.", len(data)), nil, nil
	}
	view := secretfile.For(root).View(path, decodeReplace(data))
	lines := splitLines(view.Text)
	start := 0
	if startLine != nil {
		start = *startLine - 1
	}
	end := len(lines)
	if endLine != nil {
		end = *endLine
	}
	if start > len(lines) {
		start = len(lines)
	}
	if end > len(lines) {
		end = len(lines)
	}
	if end < start {
		end = start
	}
	chosen := lines[start:end]
	more := len(chosen) > MaxLines // Lines are left for the next call.
	if more {
		chosen = chosen[:MaxLines]
	}
	numbered := make([]string, len(chosen))
	for i, line := range chosen {
		numbered[i] = fmt.Sprintf("%d: %s", start+1+i, line)
	}
	body := strings.Join(numbered, "\n")
	offset := 0
	if byteOffset != nil {
		offset = min(*byteOffset, len(body))
	}
	first := start + 1 + strings.Count(body[:offset], "\n")
	atStart := offset == 0 || body[offset-1] == '\n'
	body = body[offset:]
	inside := false // The reply ends inside a line.
	if len(body) > MaxBytes {
		// The line break after the last full line may be one byte over the limit.
		if cut := strings.LastIndexByte(body[:MaxBytes+1], '\n'); cut >= 0 {
			body, more = body[:cut], true
		} else {
			body, inside = string(trimUTF8([]byte(body[:MaxBytes]), MaxBytes)), true
		}
	}
	last := first + strings.Count(body, "\n")
	header, own := fmt.Sprintf("0 lines from %s (%d total)", path, len(lines)), ""
	if body != "" {
		own, _, _ = strings.Cut(body, "\n")
		if atStart {
			own = strings.TrimPrefix(own, fmt.Sprintf("%d: ", first))
		}
		if !inside {
			from := afterLines(view.Text, first-1)
			to := from + afterLines(view.Text[from:], last-first+1)
			own += view.Text[from+len(lines[first-1]) : to]
		}
		own = decodeReplace([]byte(own))
		header = fmt.Sprintf("Lines %d-%d of %d from %s", first, last, len(lines), path)
	}
	switch {
	case inside:
		header += fmt.Sprintf(". Truncated inside line %d; call read_file again with StartLine %d and ByteOffset %d to continue.", last, start+1, offset+len(body))
	case more && offset > 0:
		header += fmt.Sprintf(". Truncated; call read_file again with StartLine %d and without ByteOffset to continue.", last+1)
	case more:
		header += fmt.Sprintf(". Truncated; call read_file again with StartLine %d to continue.", last+1)
	}
	if view.Hides() && secretfile.Placeholder(body) != "" {
		header += "\n" + secretfile.Hint
	}
	return header + "\n" + decodeReplace([]byte(body)), &own, nil
}

// ReadImage returns mime and bytes when path is a supported image within the size limit.
func ReadImage(root, path string) (string, []byte, bool, error) {
	mime, ok := imageMIMEs[strings.ToLower(filepath.Ext(path))]
	if !ok {
		return "", nil, false, nil
	}
	file, info, err := Open(root, path)
	if err != nil {
		return "", nil, false, nil // ReadFile reports the reason.
	}
	defer file.Close()
	if info.Size() <= 0 || info.Size() > MaxImageBytes {
		return "", nil, false, nil
	}
	data, err := readAll(file, info, path)
	if err != nil {
		return "", nil, false, err
	}
	if !matchesImageMagic(mime, data) {
		return "", nil, false, nil
	}
	return mime, data, true, nil
}

func matchesImageMagic(mime string, data []byte) bool {
	switch mime {
	case "image/png":
		return bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case "image/jpeg":
		return bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff})
	case "image/gif":
		return bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))
	case "image/webp":
		return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
	default:
		return false
	}
}

// WriteFile creates, replaces, or appends to a regular file. path must be
// canonical and inside root. Parent folders are created. before runs once,
// just before the first change on disk, and its error stops the call.
func WriteFile(root, path, content string, overwrite, appendFile bool, before func() error) (string, error) {
	if overwrite && appendFile {
		return "", toolerr.New("Overwrite and Append cannot both be true")
	}
	t, err := openTarget(root, path)
	if err != nil {
		return "", err
	}
	defer t.close()
	exists := t.file != nil
	if exists && !overwrite && !appendFile {
		return "", toolerr.New("file already exists. Set Overwrite or Append to true")
	}
	values, same := secretfile.For(root), exists && appendFile && content == ""
	// No tool shows a file over the limit, so a placeholder cannot come from there.
	if exists && overwrite && (t.info.Size() <= MaxFileBytes || values.Secret(path)) {
		content, same, err = t.newContent(values, content)
	} else {
		err = t.checkNew(values, content, appendFile)
	}
	if err != nil {
		return "", err
	}
	if same {
		return fmt.Sprintf("No change: %s already has this content (%d bytes). Nothing was written.", path, t.info.Size()), nil
	}
	if err := before(); err != nil {
		return "", err
	}
	size, note := int64(len(content)), ""
	if exists && appendFile {
		size, note, err = t.add([]byte(content))
	} else {
		note, err = t.save([]byte(content))
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %s (%d bytes)%s", path, size, sentence(note)), nil
}

// sentence separates a note from the text before it.
func sentence(note string) string {
	if note == "" {
		return ""
	}
	return "." + note
}

// EditFile replaces exact target text. Target must match once unless
// replaceAll. root, path, and before are the same as for WriteFile.
func EditFile(root, path, target, replacement string, replaceAll bool, before func() error) (string, error) {
	if target == "" {
		return "", toolerr.New("Target must not be empty")
	}
	t, err := openTarget(root, path)
	if err != nil {
		return "", err
	}
	defer t.close()
	if t.file == nil {
		return "", toolerr.New("file does not exist")
	}
	raw, err := t.read()
	if err != nil {
		return "", err
	}
	prefix := []byte(nil)
	body := raw
	if bytes.HasPrefix(raw, bom) {
		prefix = bom
		body = raw[len(bom):]
	}
	text, err := decodeStrict(body, path)
	if err != nil {
		return "", err
	}
	// The search runs on the text that Gemini has seen, with one sign for each
	// hidden value. So a match cannot cut a value, and a guess at one finds nothing.
	values := secretfile.For(root)
	view := values.View(path, text)
	if target, err = view.Sign(target); err != nil {
		return "", err
	}
	if replacement, err = view.Sign(replacement); err != nil {
		return "", err
	}
	original := view.Signed
	if crlfOnly(strings.NewReader(original)) {
		target, replacement = withCRLF(target), withCRLF(replacement)
	}
	count := strings.Count(original, target)
	updated := strings.ReplaceAll(original, target, replacement)
	// In a file with both line ends, the exact Target can cut a CRLF in two, or
	// match only some of the places that look the same to Gemini.
	mixed := strings.Contains(target, "\n") && !strings.Contains(target, "\r\n") && strings.Contains(original, "\r\n")
	if count == 0 || mixed {
		updated, count = replaceAnyLineEnd(original, withLF(target), withLF(replacement))
	}
	if count == 0 {
		hint := ""
		if view.Hides() {
			hint = ". Hidden values look like [HIDDEN:NAME]; copy them as read_file shows them"
		}
		return "", toolerr.New("target was not found in the file" + hint)
	}
	if count > 1 && !replaceAll {
		return "", toolerr.Newf("target matched %d times in %s; include more surrounding context or set ReplaceAll to true", count, path)
	}
	if updated == original {
		return fmt.Sprintf("No change: the replacement leaves %s as it is. Nothing was written.", path), nil
	}
	updated, lost, err := values.Real(view, updated)
	if err != nil {
		return "", err
	}
	if err := before(); err != nil {
		return "", err
	}
	kept, err := values.Allow(view, lost)
	if err != nil {
		return "", err
	}
	note, err := t.save(append(append([]byte{}, prefix...), updated...))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Replaced %d occurrence(s) in %s%s%s", count, path, sentence(note), kept), nil
}

func withLF(s string) string   { return strings.ReplaceAll(s, "\r\n", "\n") }
func withCRLF(s string) string { return strings.ReplaceAll(withLF(s), "\n", "\r\n") }

// crlfOnly reports whether a text has line ends and all of them are CRLF. It
// stops at the first other one, so a usual file costs almost nothing.
func crlfOnly(text io.Reader) bool {
	in := bufio.NewReader(text)
	found, before := false, byte(0)
	for {
		c, err := in.ReadByte()
		if err != nil {
			return found && err == io.EOF
		}
		if c == '\n' {
			if before != '\r' {
				return false
			}
			found = true
		}
		before = c
	}
}

// replaceAnyLineEnd replaces target where a line break in it matches \n and
// \r\n, because read_file does not show the difference. Everything outside the
// matches stays as it is.
func replaceAnyLineEnd(text, target, replacement string) (string, int) {
	plain := withLF(text)
	// at in text and seen in plain are the same place.
	at, seen, count := 0, 0, 0
	moveTo := func(place int) int {
		for ; seen < place; seen++ {
			if strings.HasPrefix(text[at:], "\r\n") {
				at++
			}
			at++
		}
		return at
	}
	var out strings.Builder
	for {
		next := strings.Index(plain[seen:], target)
		if next < 0 {
			break
		}
		from := at
		out.WriteString(text[from:moveTo(seen+next)])
		out.WriteString(replacement)
		moveTo(seen + len(target))
		count++
	}
	out.WriteString(text[at:])
	return out.String(), count
}

func decodeStrict(data []byte, path string) (string, error) {
	if !utf8.Valid(data) {
		offset := 0
		for i := 0; i < len(data); {
			if data[i] < utf8.RuneSelf {
				i++
				continue
			}
			_, size := utf8.DecodeRune(data[i:])
			if size == 1 && data[i] >= utf8.RuneSelf {
				offset = i
				break
			}
			i += size
		}
		return "", notUTF8(path, offset)
	}
	return string(data), nil
}

func notUTF8(path string, offset int) error {
	return toolerr.Newf(
		"%s is not valid UTF-8 (bad byte at offset %d). It was left unchanged so its encoding is not damaged. Convert it first (for example with iconv) or edit it with run_command.",
		path, offset,
	)
}

func decodeReplace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var b strings.Builder
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			b.WriteRune('\uFFFD')
			data = data[1:]
			continue
		}
		b.WriteRune(r)
		data = data[size:]
	}
	return b.String()
}

func trimUTF8(data []byte, limit int) []byte {
	if limit > len(data) {
		limit = len(data)
	}
	raw := data[:limit]
	i := len(raw)
	for i > 0 && raw[i-1]&0xC0 == 0x80 {
		i--
	}
	if i > 0 {
		lead := raw[i-1]
		if lead >= 0xC0 {
			expected := 2
			if lead >= 0xE0 {
				expected = 3
			}
			if lead >= 0xF0 {
				expected = 4
			}
			if len(raw)-(i-1) < expected {
				return raw[:i-1]
			}
		}
	}
	return raw
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			lines = append(lines, trimCR(s[start:i]))
			start = i + 1
		case '\r':
			lines = append(lines, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, trimCR(s[start:]))
	}
	return lines
}

// afterLines returns the place after the first n line ends that splitLines sees.
func afterLines(s string, n int) int {
	at := 0
	for ; n > 0; n-- {
		i := strings.IndexAny(s[at:], "\r\n")
		if i < 0 {
			return len(s)
		}
		at += i + 1
		if s[at-1] == '\r' && strings.HasPrefix(s[at:], "\n") {
			at++
		}
	}
	return at
}

func trimCR(s string) string {
	return strings.TrimSuffix(s, "\r")
}
