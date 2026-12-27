package files

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gemfingers/internal/toolerr"
)

// A path is checked against the workspace once, but a command that runs at the
// same time can replace a folder in it with a link to somewhere else. So every
// read and write goes through a handle on the parent folder, opened one step
// at a time from the workspace root, and a link on the way is an error.

var errMoved = toolerr.New("a folder in this path was replaced by a link while the file was opened, so nothing was read or changed. Look at the folder with list_dir and try again")

// openDir opens a canonical folder at or below root without following links.
func openDir(root, dir string, create bool) (*os.Root, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, toolerr.Newf("%s is outside the workspace (%s)", dir, root)
	}
	current, err := os.OpenRoot(root)
	if err != nil || rel == "." {
		return current, err
	}
	for _, name := range strings.Split(rel, string(os.PathSeparator)) {
		next, err := step(current, name, create)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func step(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	seen, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if seen.Mode()&os.ModeSymlink != 0 {
		return nil, errMoved
	}
	if !seen.IsDir() {
		return nil, toolerr.Newf("%s in this path is a file, not a folder", name)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if got, err := child.Stat("."); err != nil || !os.SameFile(seen, got) {
		child.Close()
		return nil, errMoved
	}
	return child, nil
}

// openRegular opens a regular file in dir. It never waits on a named pipe.
func openRegular(dir *os.Root, name string, flag int) (*os.File, fs.FileInfo, error) {
	seen, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case seen.IsDir():
		return nil, nil, toolerr.New("path is a directory, not a file")
	case seen.Mode()&os.ModeSymlink != 0:
		return nil, nil, errMoved
	case !seen.Mode().IsRegular():
		return nil, nil, toolerr.New("path is not a regular file")
	}
	file, err := dir.OpenFile(name, flag|openFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(seen, info) {
		file.Close()
		return nil, nil, errMoved
	}
	return file, info, nil
}

// Open opens a regular file for reading. path must be canonical and inside root.
func Open(root, path string) (*os.File, fs.FileInfo, error) {
	if path == root {
		return nil, nil, toolerr.New("path is a directory, not a file")
	}
	dir, err := openDir(root, filepath.Dir(path), false)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	return openRegular(dir, filepath.Base(path), os.O_RDONLY)
}

// ReadDir lists a folder. path must be canonical and root or inside it.
func ReadDir(root, path string) ([]os.DirEntry, error) {
	dir, err := openDir(root, path, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	handle, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	return handle.ReadDir(-1)
}
