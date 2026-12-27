package checkpoint

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gemfingers/internal/rootfs"
)

var errTooLarge = errors.New("too large")

// cloneAt is a variable, so that a test can act as a disk that cannot clone.
var cloneAt = clone

// copier copies files and folders from one place to another.
type copier struct {
	from, to *os.Root
	left     int64 // Bytes that it may still write when the disk cannot clone.
	unread   bool  // Something could not be read and was left out.
}

// copy clones src in one call when it can. When dst is there already, or the
// disk cannot clone, it goes file by file and leaves the files that dst has.
func (c *copier) copy(src, dst string) error {
	info, err := c.from.Lstat(filepath.FromSlash(src))
	if err != nil {
		return c.readError(err)
	}
	if !info.IsDir() {
		return c.file(src, dst, info)
	}
	if _, err := c.to.Lstat(filepath.FromSlash(dst)); err != nil {
		if c.clone(src, dst) {
			return nil
		}
		if folderSize(c.from, src) > c.left {
			return errTooLarge
		}
	}
	return fs.WalkDir(rootfs.FS{Root: c.from}, src, func(name string, item fs.DirEntry, err error) error {
		if err == nil {
			info, err = item.Info()
		}
		if err != nil {
			return ignoreMissing(c.readError(err))
		}
		target := dst + strings.TrimPrefix(name, src)
		if !item.IsDir() {
			return ignoreMissing(c.file(name, target, info))
		}
		err = c.to.Mkdir(filepath.FromSlash(target), info.Mode().Perm()|0o700)
		if errors.Is(err, fs.ErrExist) {
			err = nil
		}
		return err
	})
}

// readError lets a copy go on without a file that cannot be read. A command
// must not be able to stop every later save with one "chmod".
func (c *copier) readError(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		c.unread = true
		return nil
	}
	return err
}

// ignoreMissing is for files that Git removes while we read.
func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func folderSize(root *os.Root, dir string) int64 {
	var total int64
	_ = fs.WalkDir(rootfs.FS{Root: root}, dir, func(_ string, item fs.DirEntry, err error) error {
		if err == nil && item.Type().IsRegular() {
			if info, err := item.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// file copies a normal file or a link. Anything else is left out.
func (c *copier) file(src, dst string, info fs.FileInfo) error {
	local := filepath.FromSlash(dst)
	if _, err := c.to.Lstat(local); err == nil {
		return nil
	}
	isLink := info.Mode()&fs.ModeSymlink != 0
	if !isLink && !info.Mode().IsRegular() || c.clone(src, dst) {
		return nil
	}
	if isLink {
		text, err := c.from.Readlink(filepath.FromSlash(src))
		if err != nil {
			return c.readError(err)
		}
		return c.to.Symlink(text, local)
	}
	if info.Size() > c.left {
		return errTooLarge
	}
	c.left -= info.Size()
	in, err := rootfs.Open(c.from, src)
	if err != nil {
		return c.readError(err)
	}
	defer in.Close()
	// A program that is killed here must not leave half a file under the real name.
	part := local + ".part"
	_ = c.to.Remove(part)
	out, err := c.to.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close(), c.to.Chmod(part, info.Mode().Perm())); err == nil {
		err = c.to.Rename(part, local)
	}
	if err != nil {
		_ = c.to.Remove(part)
	}
	return err
}

// clone copies a file or a whole folder without a write of its data. It does
// not touch a dst that exists.
func (c *copier) clone(src, dst string) bool {
	if _, err := c.to.Lstat(filepath.FromSlash(dst)); err == nil {
		return false
	}
	from, err := rootfs.Open(c.from, path.Dir(src))
	if err != nil {
		return false
	}
	defer from.Close()
	to, err := rootfs.Open(c.to, path.Dir(dst))
	if err != nil {
		return false
	}
	defer to.Close()
	if cloneAt(int(from.Fd()), path.Base(src), int(to.Fd()), path.Base(dst)) == nil {
		return true
	}
	_ = c.to.RemoveAll(filepath.FromSlash(dst)) // What a failed clone left.
	return false
}

// loosen makes a copy ready to be moved and deleted later: a clone keeps rights
// and flags that would forbid it. It also deletes what keep does not accept.
func loosen(root *os.Root, dir string, keep func(name string, kind fs.FileMode) bool) error {
	info, err := root.Lstat(filepath.FromSlash(dir))
	switch {
	case err != nil:
		return err
	case info.Mode()&fs.ModeSymlink != 0:
		return nil // WalkDir would follow it.
	case info.IsDir(): // WalkDir opens it before it calls the function.
		if err := addRights(root, dir, info, 0o700); err != nil {
			return err
		}
	}
	return fs.WalkDir(rootfs.FS{Root: root}, dir, func(name string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		local := filepath.FromSlash(name)
		info, err := item.Info()
		if err != nil {
			return err
		}
		thaw(root, name, info)
		switch {
		case item.IsDir():
			return addRights(root, name, info, 0o700)
		case !keep(name, info.Mode()):
			return root.Remove(local)
		}
		return nil
	})
}

func addRights(root *os.Root, name string, info fs.FileInfo, need fs.FileMode) error {
	if info.Mode().Perm()&need == need {
		return nil
	}
	return root.Chmod(filepath.FromSlash(name), info.Mode().Perm()|need)
}
