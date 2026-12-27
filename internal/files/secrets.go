package files

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"

	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

// newContent returns what write_file really writes over the old file: content
// with each value in the place of its placeholder. Every hidden value of the old
// file must be there. A model that writes a file from memory would lose them.
func (t *target) newContent(values *secretfile.Values, content string) (text string, same bool, err error) {
	old, err := t.read()
	if err != nil {
		return "", false, err
	}
	view := values.View(t.path, string(old))
	if view.Hides() && !utf8.Valid(old) {
		return "", false, toolerr.Newf("Nothing was written: %s has hidden values and is not valid UTF-8, so its values cannot be kept. Ask the owner to make this change.", t.path)
	}
	signed, err := view.Sign(content)
	if err != nil {
		return "", false, err
	}
	text, lost, err := values.Real(view, signed)
	if err == nil && len(lost) > 0 {
		err = toolerr.Newf("Nothing was written: the new content lacks the hidden values of %s. Keep their placeholders, or remove them with edit_file.", strings.Join(lost[:min(len(lost), 10)], ", "))
	}
	return text, signed == view.Signed, err
}

// checkNew refuses a placeholder in a text that does not replace the file it
// comes from. Without this, the file would get the placeholder and no value.
func (t *target) checkNew(values *secretfile.Values, content string, appendFile bool) error {
	if !appendFile || t.file == nil {
		_, err := values.View(t.path, "").Sign(content)
		return err
	}
	if m := secretfile.Placeholder(content); m != "" {
		return toolerr.Newf("Nothing was written: Append cannot use %s, because it stands for a value that is hidden. Use edit_file in the file where you read it.", m)
	}
	if err := t.isUTF8(); err != nil || !values.Secret(t.path) {
		return err
	}
	// New lines can change what the lines before them mean.
	old, err := t.read()
	if err != nil {
		return err
	}
	view := values.View(t.path, string(old))
	if len(old) > 0 && old[len(old)-1] != '\n' {
		content = "\n" + content
	}
	_, _, err = values.Real(view, view.Signed+content)
	return err
}

// isUTF8 refuses a file in UTF-16, as edit_file does. New text would be in UTF-8,
// and then no program can read the file any more.
func (t *target) isUTF8() error {
	head := make([]byte, 8192)
	n, err := t.file.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return err
	}
	at := bytes.IndexByte(head[:n], 0)
	if bytes.HasPrefix(head[:n], []byte{0xff, 0xfe}) || bytes.HasPrefix(head[:n], []byte{0xfe, 0xff}) {
		at = 0
	}
	if at < 0 {
		return nil
	}
	return notUTF8(t.path, at)
}
