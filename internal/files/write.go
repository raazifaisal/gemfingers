package files

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"gemfingers/internal/toolerr"
)

// maxLinkScan is how many workspace entries may be read to find the other
// names of a hard-linked file.
const maxLinkScan = 20_000

// target is one file that is about to change, seen through its open folder.
type target struct {
	root, path, name string
	dir              *os.Root    // nil while the folder does not exist
	file             *os.File    // nil while the file does not exist
	info             fs.FileInfo // of file
}

// openTarget looks up a canonical path inside root. A missing file is not an error.
func openTarget(root, path string) (*target, error) {
	if path == root {
		return nil, toolerr.New("path is a directory, not a file")
	}
	t := &target{root: root, path: path, name: filepath.Base(path)}
	var err error
	if t.dir, err = openDir(root, filepath.Dir(path), false); err == nil {
		t.file, t.info, err = openRegular(t.dir, t.name, os.O_RDONLY)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.close()
		return nil, err
	}
	return t, nil
}

func (t *target) close() {
	if t.file != nil {
		t.file.Close()
	}
	if t.dir != nil {
		t.dir.Close()
	}
}

// read returns the current content, which is empty for a missing file.
func (t *target) read() ([]byte, error) {
	if t.file == nil {
		return nil, nil
	}
	return readAll(t.file, t.info, t.path)
}

func readAll(file *os.File, info fs.FileInfo, path string) ([]byte, error) {
	if info.Size() > MaxFileBytes {
		return nil, toolerr.Newf("cannot read %s: file exceeds the 100 MB limit", path)
	}
	data := make([]byte, info.Size())
	n, err := file.ReadAt(data, 0)
	if err == io.EOF {
		err = nil
	}
	return data[:n], err
}

// save replaces the content. The usual way is a temporary file and a rename,
// so a crash leaves the old or the new file, never half of one. It returns a
// note when something about the file could not be kept.
func (t *target) save(data []byte) (note string, err error) {
	if t.dir == nil {
		if t.dir, err = openDir(t.root, filepath.Dir(t.path), true); err != nil {
			return "", err
		}
	}
	if t.file != nil {
		replace, err := mayReplace(t.dir, t.name)
		if err != nil {
			return "", err
		}
		links := linkCount(t.info)
		if !replace || (links > 1 && t.linksInside(links)) {
			return "", t.saveInPlace(data)
		}
		if links > 1 {
			note = fmt.Sprintf(" This file had %d names (hard links), and at least one is outside the workspace or was not found. Only this name has the new content.", links)
		}
	}
	lost, err := t.saveByRename(data)
	return note + lost, err
}

func (t *target) saveByRename(data []byte) (note string, err error) {
	temp := ".gemfingers-" + rand.Text() + ".tmp"
	defer func() {
		if err != nil {
			_ = t.dir.Remove(temp)
		}
	}()
	file, note, err := t.openTemp(temp)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return "", err
	}
	if t.info != nil {
		keepGroup(file, t.info)
		if err := file.Chmod(t.info.Mode().Perm()); err != nil {
			return "", err
		}
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := t.unchanged(); err != nil {
		return "", err
	}
	return note, t.dir.Rename(temp, t.name)
}

// openTemp creates the temporary file. It starts as a clone of the old file
// where the disk can do that, because a clone carries the tags, the access
// list, and the flags with it.
func (t *target) openTemp(temp string) (*os.File, string, error) {
	if t.file == nil {
		file, err := t.dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		return file, "", err
	}
	if cloneFile(t.file, t.dir, temp) == nil {
		if err := t.dir.Chmod(temp, 0o600); err != nil {
			return nil, "", err
		}
		file, err := t.dir.OpenFile(temp, os.O_WRONLY|os.O_TRUNC, 0)
		return file, "", err
	}
	file, err := t.dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, "", err
	}
	return file, copyTags(t.file, file), nil
}

// unchanged reports an error when the file is not the one that was read, for
// example because the owner saved it in an editor during a checkpoint.
func (t *target) unchanged() error {
	now, err := t.dir.Lstat(t.name)
	if t.info == nil && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil && t.info != nil && os.SameFile(now, t.info) && now.ModTime().Equal(t.info.ModTime()) && now.Size() == t.info.Size() {
		return nil
	}
	return toolerr.Newf("%s was changed by something else at the same moment, so nothing was written. Read it again and repeat the change", t.path)
}

// saveInPlace writes into the existing file, for a file that has other names in
// the workspace or that must not be replaced. A backup covers the short time
// in which the file is incomplete.
func (t *target) saveInPlace(data []byte) error {
	old, err := t.read()
	if err != nil {
		return err
	}
	file, _, err := openRegular(t.dir, t.name, os.O_WRONLY)
	if err != nil {
		return err
	}
	defer file.Close()
	backup := ".gemfingers-" + rand.Text() + ".backup"
	if err := t.dir.WriteFile(backup, old, 0o600); err != nil {
		return err
	}
	if err := t.unchanged(); err != nil {
		_ = t.dir.Remove(backup)
		return err
	}
	if err := overwrite(file, data); err != nil {
		if overwrite(file, old) != nil {
			return toolerr.Newf("writing %s failed (%s). The old content is in %s", t.path, err, filepath.Join(filepath.Dir(t.path), backup))
		}
		_ = t.dir.Remove(backup)
		return err
	}
	return t.dir.Remove(backup)
}

func overwrite(file *os.File, data []byte) error {
	if _, err := file.WriteAt(data, 0); err != nil {
		return err
	}
	if err := file.Truncate(int64(len(data))); err != nil {
		return err
	}
	return file.Sync()
}

// linksInside reports whether every name of the file is in the workspace.
func (t *target) linksInside(want uint64) bool {
	var found uint64
	scanned := 0
	_ = filepath.WalkDir(t.root, func(_ string, entry fs.DirEntry, err error) error {
		if scanned++; scanned > maxLinkScan || found == want {
			return fs.SkipAll
		}
		if err == nil && entry.Type().IsRegular() {
			if info, err := entry.Info(); err == nil && os.SameFile(info, t.info) {
				found++
			}
		}
		return nil
	})
	return found == want
}

// add appends data. A file whose other names may be outside the workspace is
// replaced instead, so that only this name changes.
func (t *target) add(data []byte) (size int64, note string, err error) {
	size = t.info.Size()
	if size > 0 {
		last := make([]byte, 1)
		if _, err := t.file.ReadAt(last, size-1); err != nil {
			return 0, "", err
		}
		if last[0] != '\n' {
			data = append([]byte("\n"), data...)
		}
	}
	if crlfOnly(io.NewSectionReader(t.file, 0, min(size, MaxFileBytes))) {
		data = []byte(withCRLF(string(data)))
	}
	size += int64(len(data))
	if links := linkCount(t.info); links > 1 && !t.linksInside(links) {
		old, err := t.read()
		if err != nil {
			return 0, "", err
		}
		note, err := t.save(append(old, data...))
		return size, note, err
	}
	file, _, err := openRegular(t.dir, t.name, os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	if err := t.unchanged(); err != nil {
		return 0, "", err
	}
	if n, err := file.Write(data); err != nil {
		return 0, "", t.undoAdd(file, n, err)
	}
	return size, "", nil
}

// undoAdd removes the n bytes that a failed append left, because the next try
// would write them a second time. It does nothing when something else has
// written to the file since then.
func (t *target) undoAdd(file *os.File, n int, cause error) error {
	info, err := file.Stat()
	if err == nil && info.Size() == t.info.Size()+int64(n) && file.Truncate(t.info.Size()) == nil {
		return cause
	}
	return toolerr.Newf("appending to %s failed (%s), and a part of the new text may be in the file. Read its end before you try again", t.path, cause)
}
