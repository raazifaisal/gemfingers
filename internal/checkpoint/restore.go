package checkpoint

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

const (
	maxDiffBytes = 40 << 10
	diffCut      = "\n<cut at 40 KB; name fewer paths to see the rest>"
)

// Options says what to restore.
type Options struct {
	ID        int
	Paths     []string // Files, folders, or a .git folder. Empty means the whole workspace.
	DeleteNew bool     // Also delete files that checkpoint ID does not have.
}

// Result says what a restore did.
type Result struct {
	Undo     int // The checkpoint with the state from before this restore.
	Restored []string
	Deleted  []string
	New      []string // Not in the checkpoint, and left alone.
	Kept     []Skip   // Not restored.
	Git      []string
	Folders  []string // Empty folders that were made again.
	Rights   []string // Only the rights were put back.
	Unlocked []string // Got rights back that the owner needs.
	Gone     []Skip   // Left out of the checkpoints, and not there now.
	Left     []Skip   // Left out of checkpoint ID or of Undo, and there now.
	Unknown  []string // Asked for by name, but in no checkpoint that was used.
	Unlisted int      // How many more names checkpoint ID left out without listing them.
	Partial  bool     // Checkpoint ID holds only a part of the files.
	NoRights bool     // Checkpoint ID does not know the rights and the empty folders.
	Limit    string   // Why only files that a checkpoint holds were looked at.
	GitLeft  []string // .git folders that were not damaged and not asked for by name.
	Secrets  []string // Ignored secret files that were not asked for by name.
}

// Restore brings files back. It first saves the present state, so that it can
// be undone. It replaces or deletes only what that new checkpoint holds.
func (s *Store) Restore(opt Options) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return Result{}, toolerr.New("Checkpoints are off: the owner started the server with --no-checkpoints. Nothing was restored.")
	}
	var result Result
	err := s.locked(func() error {
		paths, err := s.inside(opt.Paths)
		if err != nil {
			return err
		}
		if err := onlyWholeGit(paths); err != nil {
			return err
		}
		if err := s.exists(opt.ID); err != nil && !s.hasOnlyGit(opt.ID, paths) {
			return err
		}
		if paths, err = s.held(opt.ID, paths); err != nil {
			return err
		}
		if s.unlock() {
			result.Unlocked = append(result.Unlocked, "the workspace folder")
		}
		s.openGits(opt.ID, paths)
		clear(s.state.gits) // Compare each .git folder in full before it can be replaced.
		limit, err := s.saveFor(opt.ID, view{paths: paths, unlock: &result.Unlocked}, fmt.Sprintf("restore of checkpoint %d", opt.ID))
		if err != nil {
			return err
		}
		result.Undo, result.Limit = s.state.id, limit
		return s.restore(opt, paths, &result)
	})
	if err != nil {
		return result, toolerr.Newf("The restore stopped. %s", err)
	}
	return result, nil
}

// unlock gives the owner back the rights to use the workspace folder itself.
// Without them nothing can be saved or restored.
func (s *Store) unlock() bool {
	info, err := os.Lstat(s.workspace)
	return err == nil && info.IsDir() && info.Mode()&0o700 != 0o700 && os.Chmod(s.workspace, info.Mode()|0o700) == nil
}

// saveFor saves the present state before a restore or a comparison with
// checkpoint id. When the workspace is over its limit, no checkpoint can hold
// all of it. The owner must be able to go back exactly then, so the save takes
// only files that the newest checkpoint or checkpoint id has, and limit says why.
func (s *Store) saveFor(id int, v view, reason string) (limit string, err error) {
	var over *TooLarge
	if err = s.save(reason, v); !errors.As(err, &over) {
		return "", err
	}
	saved, err := s.target(id)
	if err != nil {
		return "", err
	}
	v.known, v.extra = map[string]bool{}, map[string]bool{}
	for _, files := range []map[string]entry{saved.files, s.state.files} { // The newest one has the last word.
		for name, e := range files {
			v.known[name], v.extra[name] = true, e.extra
		}
		for name := range folders(files) {
			v.known[name] = true
		}
	}
	for _, repo := range saved.facts.Repos {
		v.known[repo] = true
	}
	if saved.facts.Only != "" { // No checkpoint may have it yet, because the step was to make it.
		v.known[saved.facts.Only] = true
	}
	var known limitError
	err = s.save(reason, v)
	if errors.As(err, &known) && len(v.paths) > 0 { // The saved files have grown too.
		v.narrow = true
		err = s.save(reason, v)
	}
	return over.Error(), err
}

// target loads the checkpoint to go back to. Of a deleted one, only the .git
// folder can be left, so there are no files to look at.
func (s *Store) target(id int) (loaded, error) {
	if ids, err := s.numbers(); err != nil || !slices.Contains(ids, id) {
		return loaded{}, err
	}
	return s.load(id)
}

func (s *Store) exists(id int) error {
	ids, err := s.numbers()
	if err == nil && !slices.Contains(ids, id) {
		err = fmt.Errorf("There is no checkpoint %d. List the checkpoints to see the numbers.", id)
	}
	return err
}

// inside turns the given paths into names inside the workspace.
func (s *Store) inside(paths []string) ([]string, error) {
	var names []string
	for _, raw := range paths {
		name := filepath.Clean(raw)
		if filepath.IsAbs(name) {
			// The parent folder may be a link; the last part is taken as it is.
			name = filepath.Join(pathid.Canonical(filepath.Dir(name)), filepath.Base(name))
			if name != s.workspace && !pathid.Within(name, s.workspace) {
				return nil, fmt.Errorf("The path %s is outside the workspace.", raw)
			}
			name, _ = filepath.Rel(s.workspace, name)
		}
		if !filepath.IsLocal(name) {
			return nil, fmt.Errorf("The path %s is outside the workspace.", raw)
		}
		names = append(names, filepath.ToSlash(name))
	}
	return names, nil
}

func wanted(name string, paths []string) bool {
	return len(paths) == 0 || slices.ContainsFunc(paths, func(p string) bool {
		return p == "." || name == p || strings.HasPrefix(name, p+"/")
	})
}

// leadsTo reports whether the folder name is above one of the paths.
func leadsTo(name string, paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return name == "." || strings.HasPrefix(p, name+"/")
	})
}

// concerns reports whether something that was left out is part of the paths, or
// has a part of them in it.
func concerns(name string, paths []string) bool {
	return wanted(name, paths) || leadsTo(name, paths)
}

// outside lists what checkpoint target or the newest one left out of the paths.
func (s *Store) outside(target loaded, paths []string) []Skip {
	return slices.DeleteFunc(join(target.facts.Skipped, s.state.skipped), func(skip Skip) bool {
		return !concerns(skip.Path, paths)
	})
}

// unknown picks the paths that neither checkpoint target nor the newest one
// knows, for example because of a typing mistake.
func (s *Store) unknown(target loaded, paths []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		return p == "." || p == target.facts.Only || path.Base(p) == ".git" || target.holds(p) || target.facts.unsaved(p) ||
			loaded{files: s.state.files, folders: s.state.folders}.holds(p) || about{Skipped: s.state.skipped}.unsaved(p)
	})
}

// holds reports whether name is a file or a folder of the checkpoint.
func (l loaded) holds(name string) bool {
	_, file := l.files[name]
	_, folder := l.folders[name]
	return file || folder || folders(l.files)[name]
}

func (s *Store) restore(opt Options, paths []string, result *Result) error {
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	target, err := s.target(opt.ID)
	if err != nil {
		return err
	}
	list, err := s.list(refDir)
	if err != nil {
		return err
	}
	list = slices.DeleteFunc(list, func(item Checkpoint) bool { return item.ID < opt.ID })
	r := &restorer{
		root: root, saved: s.state.files, folders: s.state.folders, target: target, facts: target.facts, result: result,
		replaced: map[string]bool{}, opened: map[string]fs.FileMode{}, ready: map[string]bool{}, touched: map[uint64]bool{},
	}
	defer func() {
		for _, skip := range leftOut(s.left, list) {
			if concerns(skip.Path, paths) && gone(root, skip.Path) {
				result.Gone = append(result.Gone, skip)
			}
		}
		result.Left = slices.DeleteFunc(s.outside(target, paths), func(skip Skip) bool {
			return target.holds(skip.Path) || r.replaced[skip.Path] || gone(root, skip.Path)
		})
	}()
	result.Unknown = s.unknown(target, paths)
	if err := s.restoreGits(r, opt.ID, paths); err != nil {
		return err
	}
	files := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return path.Base(p) == ".git" })
	if len(paths) > 0 && len(files) == 0 {
		return nil
	}
	result.Unlisted, result.Partial, result.NoRights = target.facts.MoreSkipped, target.facts.Partial, target.folders == nil
	if r.blobs, err = s.git.reader(); err != nil {
		return err
	}
	defer r.blobs.close()

	r.removeNew(files, opt.DeleteNew)
	for _, name := range slices.Sorted(maps.Keys(target.files)) {
		want := target.files[name]
		have, saved := r.saved[name]
		switch {
		case !wanted(name, files):
		case want.extra && !slices.Contains(files, name) && !gone(root, name):
			if !saved || !have.same(want) {
				result.Secrets = append(result.Secrets, name)
			}
		case !saved || have.id != want.id || have.mode != want.mode:
			if err := r.write(name, want); err != nil {
				return fmt.Errorf("%w. Already restored: %d file(s). Checkpoint %d holds the state from before.", err, len(result.Restored), result.Undo)
			}
		case !have.same(want):
			r.putRights(name, want.rights)
		}
	}
	r.putFolders(files)
	slices.Sort(result.Secrets)
	// A renamed file on a disk that ignores letter case is not new any more.
	result.New = slices.DeleteFunc(result.New, func(name string) bool { return r.replaced[name] })
	return nil
}

// removeNew deals with what came after the checkpoint.
func (r *restorer) removeNew(paths []string, deleteNew bool) {
	target := r.target
	stay := folders(target.files)
	for name := range target.folders {
		stay[name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(r.saved)) {
		if _, had := target.files[name]; had || !wanted(name, paths) || r.facts.Partial {
			continue
		}
		switch {
		case r.saved[name].extra && !slices.Contains(paths, name):
			if !r.facts.unsaved(name) {
				r.result.Secrets = append(r.result.Secrets, name)
			}
		case r.facts.unsaved(name):
			r.keep(name, "checkpoint did not hold it, so its older content is not known")
		case !deleteNew:
			r.result.New = append(r.result.New, name)
		default:
			r.remove(name, stay)
		}
	}
	if target.folders == nil || r.facts.Partial {
		return
	}
	keys, full := map[string]bool{}, folders(r.saved)
	for name := range stay {
		keys[pathid.Key(name)] = true
	}
	for _, name := range deepestFirst(r.folders) {
		if stay[name] || keys[pathid.Key(name)] || !wanted(name, paths) || r.facts.unsaved(name) {
			continue
		}
		switch {
		case !deleteNew:
			if !full[name] { // The files in it are named already.
				r.result.New = append(r.result.New, name+"/")
			}
		case r.isFolder(name) && r.root.Remove(filepath.FromSlash(name)) == nil: // It was empty.
			r.result.Deleted = append(r.result.Deleted, name+"/")
		}
	}
}

func deepestFirst(dirs map[string]fs.FileMode) []string {
	names := slices.Sorted(maps.Keys(dirs))
	slices.Reverse(names)
	return names
}

func (r *restorer) isFolder(name string) bool {
	info, err := r.root.Lstat(filepath.FromSlash(name))
	return err == nil && info.IsDir()
}

// putFolders makes the empty folders again and puts back the rights of all
// folders. It runs last, because a folder can lose the right to write in it.
func (r *restorer) putFolders(paths []string) {
	for _, name := range slices.Sorted(maps.Keys(r.target.folders)) {
		if !wanted(name, paths) {
			continue
		}
		if !r.isFolder(name) && r.makeFolder(name, name+"/") {
			r.result.Folders = append(r.result.Folders, name)
		}
		r.opened[name] = r.target.folders[name]
	}
	for _, name := range deepestFirst(r.opened) {
		want := r.opened[name]
		info, err := r.root.Lstat(filepath.FromSlash(name))
		if err != nil || !info.IsDir() {
			continue
		}
		if info.Mode().Perm() != want && setRights(r.root, name, info, want) != nil {
			r.keep(name+"/", "its rights cannot be changed")
			continue
		}
		if had, known := r.folders[name]; known && had != want {
			r.result.Rights = append(r.result.Rights, name+"/")
		}
	}
}

// putRights changes only the rights of a file.
func (r *restorer) putRights(name string, want fs.FileMode) {
	info, err := r.root.Lstat(filepath.FromSlash(name))
	switch {
	case err == nil && info.Mode().IsRegular() && info.Mode().Perm() == want: // By its other name, a hard link.
		r.result.Rights = append(r.result.Rights, name)
	case err != nil || !r.safe(name, info):
		r.keep(name, "it changed during the restore")
	case setRights(r.root, name, info, want) != nil:
		r.keep(name, "its rights cannot be changed")
	default:
		r.result.Rights = append(r.result.Rights, name)
	}
}

// restoreGits puts back the .git folders that were asked for by name, and of
// the others only those that are missing or damaged. One of the others that
// fails does not stop the restore of the files.
func (s *Store) restoreGits(r *restorer, id int, paths []string) error {
	for _, dir := range gitDirs(r.facts, paths) {
		if !r.clearParents(dir) {
			continue
		}
		named, done := slices.Contains(paths, dir), len(r.result.Git)
		if err := s.restoreGit(r, dir, id, !named); err != nil && named {
			return err
		} else if err != nil {
			r.keep(dir, err.Error())
		} else if len(r.result.Git) > done {
			r.replaced[dir] = true
		}
	}
	return nil
}

// unsaved reports whether the checkpoint skipped this file or its folder.
func (a about) unsaved(name string) bool {
	return slices.ContainsFunc(a.Skipped, func(skip Skip) bool {
		return name == skip.Path || strings.HasPrefix(name, skip.Path+"/")
	})
}

type restorer struct {
	root     *os.Root
	saved    map[string]entry // The present state, as the undo checkpoint holds it.
	folders  map[string]fs.FileMode
	target   loaded
	facts    about
	blobs    *reader
	result   *Result
	byKey    map[string]string
	replaced map[string]bool
	opened   map[string]fs.FileMode // Folders that must get these rights at the end.
	ready    map[string]bool        // Folders that makeFolder has looked at.
	touched  map[uint64]bool        // The inodes of files that were safe.
}

func (r *restorer) keep(name, why string) {
	r.result.Kept = append(r.result.Kept, Skip{Path: name, Why: why})
}

// safe reports whether the undo checkpoint holds exactly what is on disk now, so
// that the caller may replace it. That changes one of the times of a file with
// two names (a hard link), and the second name must still be safe then.
func (r *restorer) safe(name string, info fs.FileInfo) bool {
	e, ok := r.saved[name]
	now := statOf(info)
	if r.touched[now.inode] {
		now.changed = e.stat.changed
	}
	if !ok || e.stat != now {
		return false
	}
	r.touched[now.inode] = true
	return true
}

func (r *restorer) remove(name string, stay map[string]bool) {
	local := filepath.FromSlash(name)
	info, err := r.root.Lstat(local)
	if err != nil {
		return
	}
	if !r.safe(name, info) {
		r.keep(name, "it changed during the restore")
		return
	}
	if err := r.root.Remove(local); err != nil {
		r.keep(name, "it cannot be deleted")
		return
	}
	r.result.Deleted = append(r.result.Deleted, name)
	for dir := path.Dir(name); dir != "." && !stay[dir]; dir = path.Dir(dir) {
		if r.root.Remove(filepath.FromSlash(dir)) != nil { // Not empty.
			break
		}
	}
}

// write puts one file back. It never follows a link: the new file is made next
// to the old one and then takes its place. That also leaves a second name of
// the old file (a hard link) as it is. Only a problem of the store is an error;
// one file that the disk refuses must not stop the others.
func (r *restorer) write(name string, want entry) error {
	data, err := r.blobs.read(want.id)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if !r.clearParents(name) {
		return nil
	}
	local := filepath.FromSlash(name)
	perm := want.rights
	if perm == 0 { // Not known, so nobody else gets a right by this restore.
		perm = 0o600
	}
	info, err := r.root.Lstat(local)
	before := info // What the new file may replace. Nil stands for nothing.
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && holdsNothing(info):
	case err != nil:
		r.keep(name, "the present file cannot be read, so it was not replaced")
		return nil
	case info.IsDir():
		if r.root.Remove(local) != nil {
			r.keep(name, "a folder with this name is in the way")
			return nil
		}
		before = nil
	case r.safe(name, info):
		if want.rights == 0 && info.Mode().IsRegular() {
			perm = info.Mode().Perm() &^ 0o111
		}
	default:
		twin := r.twin(name)
		if twin == "" || !r.safe(twin, info) {
			r.keep(name, "the present file is in no checkpoint (it is ignored, too large, cannot be read, or just changed), so it was not replaced; move it away and restore again")
			return nil
		}
		if err := r.root.Remove(filepath.FromSlash(twin)); err != nil {
			r.keep(name, "it could not be written: "+cause(err))
			return nil
		}
		r.replaced[twin] = true
		before = nil
	}
	if want.rights == 0 && want.mode == modeRun {
		perm |= perm & 0o444 >> 2
	}
	temp := filepath.Join(filepath.Dir(local), tempPrefix+rand.Text())
	if want.mode == modeLink {
		err = r.root.Symlink(string(data), temp)
	} else {
		err = r.fill(temp, data, perm)
	}
	if err == nil && !r.still(local, before) { // The owner can save a file at any moment.
		_ = r.root.Remove(temp)
		r.keep(name, "it changed during the restore")
		return nil
	}
	if err == nil {
		err = r.root.Rename(temp, local)
	}
	if err != nil {
		_ = r.root.Remove(temp)
		r.keep(name, "it could not be written: "+cause(err))
		return nil
	}
	r.result.Restored = append(r.result.Restored, name)
	return nil
}

// still reports whether a name is as it was at an earlier look.
func (r *restorer) still(local string, before fs.FileInfo) bool {
	info, err := r.root.Lstat(local)
	if err != nil || before == nil {
		return before == nil && errors.Is(err, fs.ErrNotExist)
	}
	return statOf(info) == statOf(before)
}

// fill makes a file. Its rights come last, because the umask changes those that
// a new file gets, and nobody else may read it before.
func (r *restorer) fill(name string, data []byte, perm fs.FileMode) error {
	f, err := r.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Chmod(perm), f.Close())
}

// holdsNothing is true for a named pipe or a socket: replacing it loses no data.
func holdsNothing(info fs.FileInfo) bool {
	return info.Mode()&(fs.ModeNamedPipe|fs.ModeSocket) != 0
}

// cause leaves the temporary path out of an error text.
func cause(err error) string {
	var onPath *fs.PathError
	var onLink *os.LinkError
	switch {
	case errors.As(err, &onPath):
		return onPath.Err.Error()
	case errors.As(err, &onLink):
		return onLink.Err.Error()
	}
	return err.Error()
}

// clearParents makes the folders above name.
func (r *restorer) clearParents(name string) bool {
	return path.Dir(name) == "." || r.makeFolder(path.Dir(name), name)
}

// makeFolder makes a folder and those above it, and lets the owner write in
// them. A file or a link that took the place of a folder is removed, but only
// when the undo checkpoint holds it. A problem is reported for the path name.
func (r *restorer) makeFolder(folder, name string) bool {
	dir := ""
	for _, part := range strings.Split(folder, "/") {
		dir = path.Join(dir, part)
		if r.ready[dir] {
			continue
		}
		local := filepath.FromSlash(dir)
		info, err := r.root.Lstat(local)
		if err == nil && info.IsDir() {
			if perm := info.Mode().Perm(); perm&0o700 != 0o700 && setRights(r.root, dir, info, perm|0o700) == nil {
				r.opened[dir] = perm
			}
			r.ready[dir] = true
			continue
		}
		if err == nil {
			if !r.safe(dir, info) && !holdsNothing(info) || r.root.Remove(local) != nil {
				r.keep(name, dir+" is not a folder now")
				return false
			}
			r.result.Deleted = append(r.result.Deleted, dir)
			r.replaced[dir] = true
		}
		if err := r.root.Mkdir(local, 0o777); err != nil {
			r.keep(name, "the folder "+dir+" cannot be made")
			return false
		}
		r.ready[dir] = true
		if perm, known := r.target.folders[dir]; known {
			r.opened[dir] = perm
		}
	}
	return true
}

// twin finds the saved name that the disk treats as the same file, such as
// readme.md for README.md on a Mac.
func (r *restorer) twin(name string) string {
	if r.byKey == nil {
		r.byKey = map[string]string{}
		for other := range r.saved {
			r.byKey[pathid.Key(other)] = other
		}
	}
	if other := r.byKey[pathid.Key(name)]; other != name {
		return other
	}
	return ""
}

// Diff compares a checkpoint with the present workspace. Lines with "+" came
// after the checkpoint. It saves the present state, but changes no file of the
// workspace.
func (s *Store) Diff(id int, paths []string) (string, error) { return s.diff(id, paths, nil) }

// diff is Diff. With values, the text shows none of them.
func (s *Store) diff(id int, paths []string, values *secretfile.Values) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return "", toolerr.New("Checkpoints are off: the owner started the server with --no-checkpoints.")
	}
	var text, notes, limit string
	err := s.locked(func() error {
		names, err := s.inside(paths)
		if err != nil {
			return err
		}
		if err := s.exists(id); err != nil {
			return err
		}
		if names, err = s.held(id, names); err != nil {
			return err
		}
		if slices.Contains(names, ".") {
			names = nil
		}
		if limit, err = s.saveFor(id, view{paths: names}, fmt.Sprintf("comparison with checkpoint %d", id)); err != nil {
			return err
		}
		target, err := s.load(id)
		if err != nil {
			return err
		}
		args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--stat=120", "--patch", ref(id), ref(s.state.id), "--"}
		if values == nil {
			raw, err := s.git.run(nil, append(args, names...)...)
			text = strings.ToValidUTF8(string(raw), "\uFFFD")
			if err != nil {
				return err
			}
			if len(text) > maxDiffBytes {
				text = strings.ToValidUTF8(text[:maxDiffBytes], "") + diffCut
			}
		} else if text, err = s.diffWithout(values, args, target, names); err != nil {
			return err
		}
		notes = Result{Left: s.outside(target, names), Unknown: s.unknown(target, names)}.outside("compared")
		return nil
	})
	if err != nil {
		return "", toolerr.Newf("The comparison failed. %s", err)
	}
	if text == "" {
		text = "No difference in the files that both checkpoints hold. Rights and empty folders are not compared."
	}
	if limit != "" {
		text = overLimit(limit, "compared") + "\n" + text
	}
	return notes + text, nil
}
