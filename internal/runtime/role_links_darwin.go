package runtime

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"gemfingers/internal/toolerr"
)

const linkScanTime = 20 * time.Second

type fileID struct {
	dev int32
	ino uint64
}

type closedFile struct {
	name string
	left int // Names that were not seen yet.
}

// secondName refuses a role when a file that must not change has another name (a
// hard link) at a place that can change. The sandbox and the file tools know
// names, so a write to that name would change the file.
func (rt *Runtime) secondName(x *RoleLimits) error {
	root, end := rt.Root(), time.Now().Add(linkScanTime)
	dirs, err := rt.sandboxFolders()
	if err != nil {
		return err
	}
	full := func(list []string) (out []string) {
		for _, rel := range list {
			out = append(out, filepath.Join(root, rel))
		}
		return out
	}
	open, keep := full(x.Folders), full(x.Keep)
	closed, skip := keep, []string(nil) // The places to look at, and what is not part of them.
	if len(open) > 0 {
		closed, skip = append([]string{root}, keep...), open
	} else {
		open = []string{root}
	}
	files, seen := map[fileID]*closedFile{}, map[string]bool{}
	err = filesWithNames(closed, skip, end, func(path string, id fileID, names int) error {
		if seen[path] { // One place of the role can be inside another one.
			return nil
		}
		seen[path] = true
		if files[id] == nil {
			files[id] = &closedFile{name: path, left: names}
		}
		files[id].left--
		return nil
	})
	for id, file := range files {
		if file.left <= 0 {
			delete(files, id)
		}
	}
	if err != nil || len(files) == 0 {
		return err
	}
	return filesWithNames(append(open, dirs.home, dirs.tmp, dirs.cache), keep, end, func(path string, id fileID, _ int) error {
		if file := files[id]; file != nil {
			return toolerr.Newf("The role cannot start: %s must not change, but it has a second name (a hard link) that can change: %s. Delete one of the two names, or make a copy.", file.name, path)
		}
		return nil
	})
}

// filesWithNames calls found for each file with more than one name in dirs. It
// leaves out the folders skip, but not a folder of dirs itself. An error stops it.
func filesWithNames(dirs, skip []string, end time.Time, found func(path string, id fileID, names int) error) error {
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return toolerr.Newf("The role cannot start: the server cannot look for second names of files in %s: %s", path, err)
			case time.Now().After(end):
				return toolerr.New("The role cannot start: the project has too many files to look for second names of files that must not change.")
			case path != dir && slices.Contains(skip, path):
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			case !entry.Type().IsRegular():
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return nil // It is gone.
			}
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
				return found(path, fileID{stat.Dev, stat.Ino}, int(stat.Nlink))
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
