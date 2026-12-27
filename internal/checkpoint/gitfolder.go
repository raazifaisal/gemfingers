package checkpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
)

// The project's own .git is not in the checkpoints. A command such as
// "rm -rf .git" would lose every commit that was not pushed and every staged
// file, so the server keeps it apart. For each .git folder the store has:
//
//	<checkpoint>-<state>  one version: everything but the objects
//	objects               the objects that the project has now, for all versions
//	gone-<checkpoint>     object files that the project did not have any more then
//
// Git never changes an object and almost never deletes one, so a new version
// costs only the small files and the new objects. "git gc" or a new history in
// the same folder does take files away. They stay in the store for as long as
// an older version needs them. See lostObjects for the limit.

const (
	maxGitFolders = 20
	maxGitFiles   = 200     // .git files, as in submodules and linked worktrees.
	maxGitCopy    = 1 << 30 // For disks that cannot clone.
	maxGitText    = 64 << 20
	maxVersions   = 200 << 20 // For all versions of one folder, without the objects. But never fewer than minVersions.
	minVersions   = 40
	healthTimeout = 10 * time.Second
)

// alternates is the file with which Git takes objects from another place.
const alternates = "objects/info/alternates"

// objectName matches the files that Git names after their content, also those
// of Git LFS. Everything else in an object folder is a cache or half written.
// Git reads packs with any name: "git maintenance" makes some that start with
// "loose-". Only names with a dot in front are not finished.
var objectName = regexp.MustCompile(`(^|/)objects/([0-9a-f]{2}/([0-9a-f]{2}/)?[0-9a-f]{38,64}|pack/[^./][^/]*\.(pack|idx|rev|mtimes|promisor))$`)

func isObject(name string, kind fs.FileMode) bool {
	return kind.IsRegular() && objectName.MatchString(name)
}

// gitVersion is one saved state of a .git folder, without its objects.
type gitVersion struct {
	id    int // The checkpoint that it was made for. Later ones use it too, until the next version.
	state string
	name  string // Inside the store.
}

func gitDir(repo string) string {
	sum := sha256.Sum256([]byte(repo))
	return "git/" + hex.EncodeToString(sum[:8])
}

// gitVersions lists what the store has for one .git folder, oldest first.
func (s *Store) gitVersions(dir string) []gitVersion {
	list, _ := os.ReadDir(filepath.Join(s.dir, filepath.FromSlash(dir)))
	var versions []gitVersion
	for _, item := range list {
		number, state, _ := strings.Cut(item.Name(), "-")
		if id, err := strconv.Atoi(number); err == nil {
			versions = append(versions, gitVersion{id: id, state: state, name: dir + "/" + item.Name()})
		}
	}
	slices.SortFunc(versions, func(a, b gitVersion) int { return a.id - b.id })
	return versions
}

// goneObjects lists the checkpoints at which objects had disappeared.
func (s *Store) goneObjects(dir string) []int {
	list, _ := filepath.Glob(filepath.Join(s.dir, filepath.FromSlash(dir), "gone-*"))
	var ids []int
	for _, name := range list {
		if id, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(name), "gone-")); err == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func goneDir(dir string, id int) string { return fmt.Sprintf("%s/gone-%06d", dir, id) }

// gitParts says how a .git folder is divided. The names are relative to it.
type gitParts struct {
	folders []string // The folder itself and those around the submodules. Made new in each version.
	small   []string // Files and folders without objects. Each is copied in one call.
	objects []string // Folders that hold only objects.
}

// divide finds the parts. A submodule keeps its Git folder in modules/<name>,
// with objects of its own.
func divide(root *os.Root, dir string) (gitParts, error) {
	info, err := root.Lstat(filepath.FromSlash(dir))
	if err != nil {
		return gitParts{}, err
	}
	if !info.IsDir() { // In a submodule or a linked worktree, .git is a file that names the real folder.
		return gitParts{small: []string{"."}}, nil
	}
	var parts gitParts
	var walk func(folder string, inLFS bool) error
	walk = func(folder string, inLFS bool) error {
		list, err := fs.ReadDir(rootfs.FS{Root: root}, path.Join(dir, folder))
		if err != nil && folder != "." { // The copy says that it cannot be read, and goes on.
			parts.small = append(parts.small, folder)
			return nil
		}
		if err != nil {
			return err
		}
		parts.folders = append(parts.folders, folder)
		isGit := folder == "." || slices.ContainsFunc(list, func(item fs.DirEntry) bool { return item.Name() == "HEAD" })
		for _, item := range list {
			name := path.Join(folder, item.Name())
			switch {
			case isLock(name, item.Type()):
			case item.Type().IsRegular() || item.Type()&fs.ModeSymlink != 0:
				parts.small = append(parts.small, name)
			case !item.IsDir():
			case (isGit || inLFS) && item.Name() == "objects":
				parts.objects = append(parts.objects, name)
				if info, err := root.Lstat(filepath.FromSlash(path.Join(dir, name, "info/alternates"))); err == nil && info.Mode().IsRegular() {
					parts.small = append(parts.small, name+"/info/alternates")
				}
			case !isGit || item.Name() == "modules" || item.Name() == "lfs":
				if err := walk(name, isGit && item.Name() == "lfs"); err != nil {
					return err
				}
			default:
				parts.small = append(parts.small, name)
			}
		}
		return nil
	}
	return parts, walk(".", false)
}

// isLock finds the files that Git makes while it works. One that comes back would block it.
func isLock(name string, kind fs.FileMode) bool {
	return !kind.IsDir() && strings.HasSuffix(name, ".lock")
}

// state sums up the small files from their size, times, and inode. It reads no
// content, so it costs little on every call. Each commit, stash, or staged file
// changes one of them. Of a folder only the name counts, because each lock file
// changes its time. Git needs some folders even when they are empty, such as refs.
func (p gitParts) state(root *os.Root, dir string) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%q\n", slices.Concat(p.folders, p.objects))
	add := func(name string, info fs.FileInfo, err error) {
		if err == nil && !isLock(name, info.Mode()) {
			fmt.Fprintf(sum, "%q %v\n", name, statOf(info))
		}
	}
	for _, part := range p.small {
		part = path.Join(dir, part)
		info, err := root.Lstat(filepath.FromSlash(part))
		if err != nil || !info.IsDir() {
			add(part, info, err)
			continue
		}
		_ = fs.WalkDir(rootfs.FS{Root: root}, part, func(name string, item fs.DirEntry, err error) error {
			if err == nil && item.IsDir() {
				fmt.Fprintf(sum, "%q\n", name)
			} else if err == nil {
				info, err := item.Info()
				add(name, info, err)
			}
			return nil
		})
	}
	return hex.EncodeToString(sum.Sum(nil)[:8])
}

const (
	newVersion = "git/new" // Where a copy is made before it gets its name.
	newObjects = "git/new-objects"
	tooLarge   = "too large " // Marks a state, so that no second try is made.
)

// saveGitFolders makes a new version of each .git folder that changed. It leaves
// only those in now.repos that belong to the checkpoint.
func (s *Store) saveGitFolders(root *os.Root, now *scan, id int) (changed bool, err error) {
	store, err := os.OpenRoot(s.dir)
	if err != nil {
		return false, err
	}
	defer store.Close()
	repos, folders, files := now.repos, 0, 0
	now.repos = nil
	if len(repos) > maxGitFolders { // A command that makes many new ones must not push out those that are saved.
		isNew := func(repo string) int {
			if _, err := store.Lstat(gitDir(repo)); err != nil {
				return 1
			}
			return 0
		}
		slices.SortStableFunc(repos, func(a, b string) int { return isNew(a) - isNew(b) })
	}
	for _, repo := range repos {
		dir := path.Join(repo, ".git")
		parts, err := divide(root, dir)
		if len(parts.folders) > 0 {
			folders++
		} else {
			files++
		}
		if folders > maxGitFolders || files > maxGitFiles {
			now.skip(dir, fmt.Sprintf("history: only the first %d Git folders and %d .git files are copied", maxGitFolders, maxGitFiles))
			continue
		}
		known := s.state.gits[repo]
		v := gitVersion{id: id}
		c := &copier{from: root, to: store, left: maxGitCopy}
		if known.state == "" {
			removeLeftovers(root, repo)
		}
		if err == nil {
			v.state = parts.state(root, dir)
			switch known.state {
			case v.state:
				v = known
			case tooLarge + v.state:
				err = errTooLarge
			default:
				v, err = s.saveGitFolder(c, dir, parts, v, known.state == "")
			}
		}
		switch {
		case errors.Is(err, errTooLarge):
			s.state.gits[repo] = gitVersion{state: tooLarge + v.state}
			now.skip(dir, "history: too large to copy to the disk of the server data")
			continue
		case errors.Is(err, fs.ErrPermission), errors.Is(err, fs.ErrNotExist):
			now.skip(dir, "history: "+whyUnread)
			continue
		case err != nil:
			return false, fmt.Errorf("The Git folder %s could not be copied: %w.", dir, err)
		}
		if c.unread {
			now.skip(dir, "history: a part "+whyUnread)
		}
		s.state.gits[repo] = v
		now.repos, now.gits = append(now.repos, repo), append(now.gits, v.id)
		// The version can also be from a save that was stopped before its checkpoint.
		changed = changed || v.id == id
	}
	return changed, nil
}

// leftover is the name of a temporary folder of replaceGit.
var leftover = regexp.MustCompile(`^\.restore-[A-Z2-7]{26}$`)

// removeLeftovers deletes what a restore left when the program was killed. The
// store has the content of both folders that it can be.
func removeLeftovers(root *os.Root, repo string) {
	list, _ := fs.ReadDir(rootfs.FS{Root: root}, repo)
	for _, item := range list {
		if item.IsDir() && leftover.MatchString(item.Name()) {
			_ = discard(root, path.Join(repo, item.Name()))
		}
	}
}

// saveGitFolder copies the small files first and the objects after them: Git
// writes an object before the name that points to it. full also compares the
// sizes of the objects, to notice damage. When only the objects changed, the
// last version stays.
func (s *Store) saveGitFolder(c *copier, dir string, parts gitParts, v gitVersion, full bool) (gitVersion, error) {
	store, base, id := c.to, gitDir(path.Dir(dir)), v.id
	if err := store.MkdirAll(filepath.FromSlash(base), 0o700); err != nil {
		return v, err
	}
	versions, isNew := s.gitVersions(base), true
	if n := len(versions); n > 0 && versions[n-1].state == v.state {
		v, isNew = versions[n-1], false
	}
	if isNew {
		if err := store.RemoveAll(newVersion); err != nil {
			return v, err
		}
		if err := copyParts(c, dir, parts, newVersion); err != nil {
			return v, err
		}
		if err := loosen(store, newVersion, func(name string, kind fs.FileMode) bool {
			return !isLock(name, kind) && (kind.IsRegular() || kind&fs.ModeSymlink != 0)
		}); err != nil {
			return v, err
		}
	}
	if err := s.keepObjects(c, dir, parts.objects, base, id, full); err != nil || !isNew {
		return v, err
	}
	for _, old := range versions {
		if old.id == v.id { // From a save that did not come to its end.
			if err := store.RemoveAll(old.name); err != nil {
				return v, err
			}
		}
	}
	v.name = fmt.Sprintf("%s/%06d-%s", base, v.id, v.state)
	if c.unread { // The name is then never equal to the present state, so a restore does not delete the only full copy.
		v.name += "-part"
	}
	return v, store.Rename(newVersion, v.name)
}

func copyParts(c *copier, dir string, parts gitParts, to string) error {
	for _, folder := range append(slices.Clone(parts.folders), parts.objects...) {
		info, err := c.from.Lstat(filepath.FromSlash(path.Join(dir, folder)))
		if err != nil {
			return err
		}
		if err := c.to.Mkdir(filepath.FromSlash(path.Join(to, folder)), info.Mode().Perm()|0o700); err != nil {
			return err
		}
	}
	for _, part := range parts.small {
		target := path.Join(to, part)
		if path.Base(part) == "alternates" {
			_ = c.to.Mkdir(filepath.FromSlash(path.Dir(target)), 0o755)
		}
		// A file that is gone changes the state, so the next save makes a new version.
		if err := c.copy(path.Join(dir, part), target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// keepObjects makes base/objects equal to the objects of the project. It copies
// the new ones, and moves those that the project lost to gone-<id>.
func (s *Store) keepObjects(c *copier, dir string, folders []string, base string, id int, sizes bool) error {
	kept := base + "/objects"
	for _, folder := range folders {
		if err := firstObjects(c, path.Join(dir, folder), folder, kept); err != nil {
			return err
		}
	}
	for range 3 {
		theirs, ours := map[string]int64{}, s.objects(c.to, kept, ".", sizes)
		for _, folder := range folders {
			maps.Copy(theirs, s.objects(c.from, dir, folder, sizes))
		}
		var lost []string
		stay := map[string]bool{} // Folders that still have an object.
		for name, size := range ours {
			if now, still := theirs[name]; still && (now == size || !sizes) {
				stay[path.Dir(name)] = true
			} else {
				lost = append(lost, name)
				delete(ours, name)
			}
		}
		if err := moveObjects(c.to, kept, goneDir(base, id), lost, stay); err != nil {
			return err
		}
		again := false
		for name := range theirs {
			if _, have := ours[name]; have {
				continue
			}
			target := kept + "/" + name
			if err := c.to.MkdirAll(filepath.FromSlash(path.Dir(target)), 0o755); err != nil {
				return err
			}
			err := c.copy(path.Join(dir, name), target)
			if errors.Is(err, fs.ErrNotExist) { // "git gc" has just put it into a pack.
				again = true
				continue
			}
			if err == nil {
				err = ignoreMissing(loosen(c.to, target, isObject)) // Missing: it could not be read.
			}
			if err != nil {
				return err
			}
		}
		if !again {
			return nil
		}
	}
	return errors.New("Git is changing it now; try again")
}

// firstObjects copies a whole object folder in one call when the store does not
// have it yet, which is much faster than file by file.
func firstObjects(c *copier, src, folder, kept string) error {
	target := kept + "/" + folder
	if _, err := c.to.Lstat(filepath.FromSlash(target)); err == nil {
		return nil
	}
	if err := c.to.RemoveAll(newObjects); err != nil {
		return err
	}
	if err := c.copy(src, newObjects); err != nil {
		return err
	}
	err := loosen(c.to, newObjects, func(name string, kind fs.FileMode) bool {
		return isObject(folder+strings.TrimPrefix(name, newObjects), kind)
	})
	if err == nil {
		err = c.to.MkdirAll(filepath.FromSlash(path.Dir(target)), 0o755)
	}
	if err == nil {
		err = c.to.Rename(newObjects, filepath.FromSlash(target))
	}
	return err
}

// listing is what an object folder held at one moment. A new or deleted file
// changes the time of its folder, so a folder with the same stat is not read
// again: one staged file changes one or two of 256 folders.
type listing struct {
	stat    stat
	files   map[string]int64 // With the size, when it was asked for.
	folders []string
}

// objects lists the object files below dir/folder. Loose objects come before
// the packs, so an object that "git gc" moves in between is not missed. With
// sizes it reads everything again. Without, the sizes mean nothing.
func (s *Store) objects(root *os.Root, dir, folder string, sizes bool) map[string]int64 {
	found := map[string]int64{}
	start, err := root.OpenRoot(filepath.FromSlash(path.Join(dir, folder)))
	if err != nil {
		return found
	}
	defer start.Close()
	var visit func(at string)
	visit = func(at string) {
		info, err := start.Lstat(at)
		if err != nil || !info.IsDir() {
			return
		}
		key := filepath.Join(start.Name(), at)
		list := s.lists[key]
		if sizes || list.stat != statOf(info) {
			items, err := fs.ReadDir(rootfs.FS{Root: start}, at)
			list = listing{stat: statOf(info), files: map[string]int64{}}
			for _, item := range items {
				name := path.Join(folder, at, item.Name())
				if item.IsDir() {
					list.folders = append(list.folders, path.Join(at, item.Name()))
				} else if isObject(name, item.Type()) {
					size := int64(0)
					if sizes {
						if info, err := item.Info(); err == nil {
							size = info.Size()
						}
					}
					list.files[name] = size
				}
			}
			if err == nil {
				s.lists[key] = list
			}
		}
		maps.Copy(found, list.files)
		for _, name := range list.folders {
			visit(name)
		}
	}
	visit(".")
	return found
}

// moveObjects moves the objects that the project lost. "git gc" takes thousands
// at once, so a folder that keeps no object is moved in one call.
func moveObjects(store *os.Root, from, to string, lost []string, stay map[string]bool) error {
	exists := func(name string) bool {
		_, err := store.Lstat(filepath.FromSlash(to + "/" + name))
		return err == nil
	}
	move := func(name string) error {
		if err := store.MkdirAll(filepath.FromSlash(path.Dir(to+"/"+name)), 0o755); err != nil {
			return err
		}
		return store.Rename(filepath.FromSlash(from+"/"+name), filepath.FromSlash(to+"/"+name))
	}
	moved := map[string]bool{}
	for _, name := range lost {
		folder, err := path.Dir(name), error(nil)
		switch {
		case moved[folder]:
		case !stay[folder] && !exists(folder):
			moved[folder] = true
			err = move(folder)
		case exists(name): // Lost twice since the last checkpoint. The first one belongs to the older versions.
			err = store.Remove(filepath.FromSlash(from + "/" + name))
		default:
			err = move(name)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// versionAt finds the version that belongs to a checkpoint. When the store has
// none, it gives the oldest one.
func versionAt(versions []gitVersion, id int) int {
	at := 0
	for i, v := range versions {
		if v.id <= id {
			at = i
		}
	}
	return at
}

// restoreGit puts back the .git folder dir as it was at checkpoint id. With
// repair it acts only on a missing or damaged folder, and takes the newest
// version up to id that is not damaged.
func (s *Store) restoreGit(r *restorer, dir string, id int, repair bool) error {
	store, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer store.Close()
	repo := path.Dir(dir)
	base := gitDir(repo)
	versions := s.gitVersions(base)
	if len(versions) == 0 {
		if repair {
			return nil // The checkpoint names it as not saved.
		}
		return fmt.Errorf("The store has no copy of %s.", dir)
	}
	asked := versionAt(versions, id)
	chosen, newest := asked, versions[len(versions)-1]
	present, err := r.root.Lstat(filepath.FromSlash(dir))
	exists := err == nil
	if repair {
		folders := s.usedFolders(store, r.facts, id, dir, versions[asked])
		if exists && s.healthy(store, newest, folders, base+"/objects") && !lostFiles(store, versions[asked], newest, folders) {
			if present.IsDir() {
				r.result.GitLeft = append(r.result.GitLeft, dir)
			}
			return nil
		}
		for chosen >= 0 && !s.healthy(store, versions[chosen], folders, s.objectFolders(store, base, versions[chosen])...) {
			chosen--
		}
		if chosen < 0 && exists {
			r.keep(dir, "it looks damaged, and so does each older copy")
			return nil
		}
		if chosen < 0 {
			chosen = asked
		}
	}
	if exists {
		// The same rule as for files: replace only what the undo checkpoint holds.
		parts, err := divide(r.root, dir)
		if err != nil || parts.state(r.root, dir) != newest.state {
			r.keep(dir, "the present Git folder is in no checkpoint, or only a part of it, so it was not replaced; move it away and restore again")
			return nil
		}
	}
	if err := s.replaceGit(r.root, dir, store, base, versions[chosen]); err != nil {
		r.keep(dir, fmt.Sprintf("it could not be replaced (%s)", err)) // The files can still come back.
		return nil
	}
	delete(s.state.gits, repo)

	v := versions[chosen]
	text := fmt.Sprintf("%s is back as it was at checkpoint %d.", dir, id)
	switch {
	case chosen != asked:
		text = fmt.Sprintf("%s is back as it was at checkpoint %d. At checkpoint %d it was already damaged.", dir, v.id, id)
	case v.id != id && !r.facts.uses(repo, v.id):
		text = fmt.Sprintf("%s is back as it was at checkpoint %d, not at checkpoint %d: the store has no copy from there.", dir, v.id, id)
	}
	if exists {
		text += fmt.Sprintf(" To undo this, restore checkpoint %d with the path %q.", s.state.id, dir)
	}
	r.result.Git = append(r.result.Git, text)
	return nil
}

// uses reports whether the checkpoint belongs to this version of a .git folder.
func (a about) uses(repo string, version int) bool {
	i := slices.Index(a.Repos, repo)
	return i >= 0 && i < len(a.Git) && a.Git[i] == version
}

// objectFolders lists where the objects of a version are. Those that the project
// lost soon after it come first: they are what the version had. Objects that
// disappeared when it was made can be some that could not be read just then. A
// version with objects from another place can also need those from before it.
func (s *Store) objectFolders(store *os.Root, base string, v gitVersion) []string {
	var later, before []string
	_, err := store.Lstat(filepath.FromSlash(v.name + "/" + alternates))
	for _, id := range s.goneObjects(base) {
		if id >= v.id {
			later = append(later, goneDir(base, id))
		} else if err == nil {
			before = append(before, goneDir(base, id))
		}
	}
	return slices.Concat(later, []string{base + "/objects"}, before)
}

// replaceGit builds the version next to the present folder and then swaps the
// two, so that a failure leaves the present folder in place.
func (s *Store) replaceGit(root *os.Root, dir string, store *os.Root, base string, v gitVersion) error {
	temp := filepath.FromSlash(path.Join(path.Dir(dir), ".restore-"))
	fresh, old := temp+rand.Text(), temp+rand.Text()
	defer root.RemoveAll(fresh)
	c := &copier{from: store, to: root, left: math.MaxInt64}
	if err := c.copy(v.name, filepath.ToSlash(fresh)); err != nil {
		return err
	}
	parts, err := divide(store, v.name)
	if err != nil {
		return err
	}
	for _, folder := range parts.objects {
		target := path.Join(filepath.ToSlash(fresh), folder)
		_ = root.Remove(filepath.FromSlash(target)) // It is empty. Without it, one call can clone the whole folder.
		for _, from := range s.objectFolders(store, base, v) {
			if err := ignoreMissing(c.copy(from+"/"+folder, target)); err != nil {
				return err
			}
		}
		if err := root.Mkdir(filepath.FromSlash(target), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if path.Base(path.Dir(folder)) != "lfs" {
			if err := dropOtherIDs(root, target); err != nil {
				return err
			}
		}
	}
	name := filepath.FromSlash(dir)
	if err := ignoreMissing(root.Rename(name, old)); err != nil {
		return err
	}
	if err := root.Rename(fresh, name); err != nil {
		return errors.Join(err, ignoreMissing(root.Rename(old, name)))
	}
	_ = discard(root, filepath.ToSlash(old)) // What cannot be deleted now is tried again after the next start.
	return nil
}

var usesSHA256 = regexp.MustCompile(`(?im)^\s*objectformat\s*=\s*"?sha256`)

// dropOtherIDs deletes the objects that do not have the kind of ID (SHA-1 or
// SHA-256) that the repository uses. They are from another history that was
// started in the same folder, and "git gc" fails when it finds them.
func dropOtherIDs(root *os.Root, objects string) error {
	length := 40
	if config, _ := rootfs.ReadFile(root, path.Dir(objects)+"/config", maxGitText); usesSHA256.Match(config) {
		length = 64
	}
	return fs.WalkDir(rootfs.FS{Root: root}, objects, func(name string, item fs.DirEntry, err error) error {
		if err != nil || item.IsDir() {
			return err
		}
		id := path.Base(path.Dir(name)) + item.Name()
		if strings.HasPrefix(id, "pack") {
			id = strings.TrimSuffix(id, path.Ext(id))
			id = id[strings.LastIndex(id, "-")+1:]
		}
		if len(id) != length && isCommitID(id) {
			return root.Remove(filepath.FromSlash(name))
		}
		return nil
	})
}

// discard deletes a Git folder, also when its rights or flags forbid it.
func discard(root *os.Root, dir string) error {
	if info, err := root.Lstat(filepath.FromSlash(dir)); err == nil && info.IsDir() {
		_ = loosen(root, dir, func(string, fs.FileMode) bool { return true })
	}
	return ignoreMissing(root.RemoveAll(filepath.FromSlash(dir)))
}

// openGits gives back the rights to read the .git folders that a restore may
// replace, so that the save before it holds all of them. One "chmod" by a
// command would otherwise make a folder that is neither saved nor usable.
func (s *Store) openGits(id int, paths []string) {
	root, err := os.OpenRoot(s.workspace)
	if err != nil {
		return
	}
	defer root.Close()
	target, _ := s.target(id)
	facts := target.facts
	for _, dir := range gitDirs(facts, paths) {
		info, err := root.Lstat(filepath.FromSlash(dir))
		if err != nil || !info.IsDir() {
			continue
		}
		_ = addRights(root, dir, info, 0o700) // WalkDir opens it before it calls the function.
		_ = fs.WalkDir(rootfs.FS{Root: root}, dir, func(name string, item fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			need := fs.FileMode(0o400)
			if item.IsDir() {
				need = 0o700
			} else if !item.Type().IsRegular() {
				return nil
			}
			if info, err := item.Info(); err == nil {
				_ = addRights(root, name, info, need)
			}
			return nil
		})
	}
}

// gitDirs lists the .git folders that a restore of these paths can bring back.
func gitDirs(facts about, paths []string) []string {
	dirs := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return path.Base(p) != ".git" })
	for _, repo := range facts.Repos {
		if dir := path.Join(repo, ".git"); wanted(dir, paths) {
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}

// usedFolders lists the folders of a version that must work: the .git folder
// itself, and those that the .git files of the checkpoint lead to. These belong
// to submodules and linked worktrees, and a whole restore brings the files back.
func (s *Store) usedFolders(store *os.Root, facts about, id int, dir string, v gitVersion) []string {
	folders := []string{"."}
	for _, repo := range facts.Repos {
		versions := s.gitVersions(gitDir(repo))
		if len(versions) == 0 {
			continue
		}
		target, ok := s.gitTarget(store, versions[versionAt(versions, id)].name, repo)
		inside, err := filepath.Rel(filepath.Join(s.workspace, filepath.FromSlash(dir)), target)
		if !ok || err != nil || inside == "." || !filepath.IsLocal(inside) {
			continue
		}
		if _, err := store.Lstat(filepath.Join(filepath.FromSlash(v.name), inside, "HEAD")); err == nil {
			folders = append(folders, filepath.ToSlash(inside))
		}
	}
	return folders
}

// onlyWholeGit refuses a path such as .git/index. Without this, the answer
// would be that nothing is different.
func onlyWholeGit(paths []string) error {
	for _, p := range paths {
		parts := strings.Split(p, "/")
		if i := slices.Index(parts, ".git"); i >= 0 && i < len(parts)-1 {
			return fmt.Errorf("The path %s is a part of a Git folder, and these come back only as a whole. Restore the path %s.", p, path.Join(parts[:i+1]...))
		}
	}
	return nil
}

// lostFiles reports whether one of the folders misses a main file that Git
// itself does not delete, or takes its objects from another place now.
func lostFiles(store *os.Root, before, now gitVersion, folders []string) bool {
	has := func(v gitVersion, folder, name string) bool {
		_, err := store.Lstat(filepath.FromSlash(path.Join(v.name, folder, name)))
		return err == nil
	}
	isElsewhere := func(v gitVersion, folder string) bool {
		info, err := store.Lstat(filepath.FromSlash(path.Join(v.name, folder, "objects")))
		return has(v, folder, alternates) || err == nil && info.Mode()&fs.ModeSymlink != 0
	}
	return slices.ContainsFunc(folders, func(folder string) bool {
		return slices.ContainsFunc([]string{"HEAD", "config", "index", "packed-refs", "reftable/tables.list", "commondir", "gitdir"}, func(name string) bool {
			return has(before, folder, name) && !has(now, folder, name)
		}) || isElsewhere(now, folder) && !isElsewhere(before, folder)
	})
}

// healthy reports whether Git can use these folders of a version. It reads the
// copy in the store.
func (s *Store) healthy(store *os.Root, v gitVersion, folders []string, places ...string) bool {
	parts, err := divide(store, v.name)
	if err != nil {
		return false
	}
	if len(parts.folders) == 0 { // A file, or a link to a folder.
		raw, err := rootfs.ReadFile(store, v.name, maxGitText)
		return err != nil || bytes.HasPrefix(raw, []byte("gitdir: "))
	}
	return !slices.ContainsFunc(folders, func(folder string) bool {
		return !s.works(store, path.Join(v.name, folder), folder, parts, places)
	})
}

// works reports whether HEAD leads to a commit whose files are all there. It
// uses the settings of the store, because those of the project can start programs.
func (s *Store) works(store *os.Root, dir, folder string, parts gitParts, places []string) bool {
	if _, err := store.Lstat(filepath.FromSlash(dir + "/commondir")); err == nil {
		return true // A linked worktree. Its commits are in the main folder.
	}
	objects := path.Join(folder, "objects")
	isShared := slices.Contains(parts.small, objects) || slices.Contains(parts.small, path.Join(folder, alternates))
	commit, ok := headCommit(store, dir)
	if !ok || !isShared && !slices.Contains(parts.objects, objects) {
		return false
	}
	if commit == "" || isShared || len(commit) != 40 {
		return true // Nothing to look at, or objects that the store does not have or cannot read.
	}
	var found []string
	for _, place := range places {
		// Git fails when a folder does not exist: often only one of several repositories lost objects.
		if _, err := store.Lstat(filepath.FromSlash(place + "/" + objects)); err != nil {
			continue
		}
		found = append(found, place+"/"+objects)
		if partial, _ := fs.Glob(rootfs.FS{Root: store}, place+"/"+objects+"/pack/*.promisor"); len(partial) > 0 {
			return true // A partial clone: missing files are normal.
		}
	}
	if len(found) == 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthTimeout)
	defer cancel()
	cmd := s.git.Command(ctx, "rev-list", "--objects", "--no-walk", "--quiet", commit)
	cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+found[0],
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+strings.Join(found[1:], string(os.PathListSeparator)))
	_, err := output(ctx, cmd)
	var exit *exec.ExitError
	return !errors.As(err, &exit)
}

// headCommit follows HEAD to a commit. The commit is empty in a repository
// without one. ok is false when Git could not work with these files.
func headCommit(store *os.Root, dir string) (commit string, ok bool) {
	read := func(name string) string {
		raw, _ := rootfs.ReadFile(store, dir+"/"+name, maxGitText)
		return strings.TrimSpace(string(raw))
	}
	if refs, err := store.Lstat(filepath.FromSlash(dir + "/refs")); err != nil || refs.Mode().IsRegular() {
		return "", false
	}
	for _, table := range strings.Fields(read("reftable/tables.list")) {
		if _, err := store.Lstat(filepath.FromSlash(dir + "/reftable/" + table)); err != nil {
			return "", false
		}
	}
	head := read("HEAD")
	ref, isRef := strings.CutPrefix(head, "ref: ")
	if !isRef {
		return head, isCommitID(head)
	}
	if commit = read(ref); commit != "" {
		return commit, isCommitID(commit)
	}
	for line := range strings.Lines(read("packed-refs")) {
		if id, name, _ := strings.Cut(strings.TrimSpace(line), " "); name == ref {
			return id, isCommitID(id)
		}
	}
	// A new branch has no commit yet. But when it has a log, there was one.
	log, err := store.Lstat(filepath.FromSlash(dir + "/logs/" + ref))
	return "", strings.HasPrefix(ref, "refs/") && (err != nil || log.Size() == 0)
}

func isCommitID(text string) bool {
	return (len(text) == 40 || len(text) == 64) && strings.Trim(text, "0123456789abcdef") == ""
}

// tidyGit deletes the versions that no checkpoint needs any more, and the oldest
// ones when all are too large together: each has an index of its own. But for 30
// days it keeps those that name a commit which the later ones do not name: a
// command can delete a branch or start a new history, and then make many checkpoints.
func (s *Store) tidyGit() error {
	ids, err := s.numbers()
	if err != nil {
		return err
	}
	store, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer store.Close()
	for _, name := range []string{newVersion, newObjects} { // Left by a program that was killed.
		if err := store.RemoveAll(name); err != nil {
			return err
		}
	}
	list, _ := fs.Glob(rootfs.FS{Root: store}, "git/*")
	for _, dir := range list {
		if err := s.tidyVersions(store, dir, ids); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) tidyVersions(store *os.Root, dir string, ids []int) error {
	versions, gone := s.gitVersions(dir), s.goneObjects(dir)
	lost, err := s.lostObjects(store, dir, gone)
	if err != nil {
		return err
	}
	total, oldest := int64(0), math.MaxInt
	var later *gitVersion       // The newest one that stays and that has all objects of v.
	var named map[string]bool   // Its commits, and those of the others that stay for their commits. Read when needed.
	var texts map[string][]byte // The files of later that name them.
	var replaced time.Time      // When the next version after this one that is a folder was made.
	for i, v := range slices.Backward(versions) {
		isLast := i == len(versions)-1
		if !isLast && slices.ContainsFunc(lost, func(id int) bool { return v.id < id && id <= versions[i+1].id }) {
			later, named, texts = nil, nil, nil
		}
		total += min(size(filepath.Join(s.dir, filepath.FromSlash(v.name))), maxVersions/minVersions)
		isRecent := replaced.IsZero() || time.Since(replaced) < keepFor
		// A .git file keeps the time that it had in the project, so a command can set it.
		if info, err := store.Lstat(filepath.FromSlash(v.name)); err == nil && info.IsDir() {
			replaced = info.ModTime()
		}
		if !isLast && (total > maxVersions || !needed(versions, i, ids)) {
			if named == nil && later != nil { // Its logs name nearly all older commits, so the others need not be read.
				named, texts = commits(store, *later, nil)
			}
			mine, _ := commits(store, v, texts)
			if !isRecent || !hasNew(mine, named) {
				if err := store.RemoveAll(filepath.FromSlash(v.name)); err != nil {
					return err
				}
				continue
			}
			if named != nil {
				maps.Copy(named, mine)
			}
		}
		if oldest = v.id; later == nil {
			later = &v
		}
	}
	for _, id := range gone {
		if id < oldest || id == oldest && !slices.Contains(lost, id) {
			if err := store.RemoveAll(filepath.FromSlash(goneDir(dir, id))); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasNew(ids, known map[string]bool) bool {
	for id := range ids {
		if !known[id] {
			return true
		}
	}
	return false
}

// needed reports whether one of the checkpoints ids uses version i.
func needed(versions []gitVersion, i int, ids []int) bool {
	return slices.ContainsFunc(ids, func(id int) bool {
		return versions[i].id <= id && (i == len(versions)-1 || id < versions[i+1].id)
	})
}

// commits collects the commits that a version names: its branches, tags, HEADs,
// and stashes, and from the logs also those that they pointed to before. Later a
// log can be the only place that still names a commit. It skips the files that
// known has too, or a longer form of them: a log only grows, and there can be
// 50 versions of a long one.
func commits(store *os.Root, v gitVersion, known map[string][]byte) (ids map[string]bool, texts map[string][]byte) {
	ids, texts = map[string]bool{}, map[string][]byte{}
	folder, err := store.OpenRoot(filepath.FromSlash(v.name))
	if err != nil {
		return ids, texts // A .git file names no commit.
	}
	defer folder.Close()
	_ = fs.WalkDir(rootfs.FS{Root: folder}, ".", func(name string, item fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		base, name := path.Base(name), "/"+name
		switch {
		case item.IsDir() && base == "reftable":
			ids[base] = true // Not readable here. One name for all keeps the last version before a new history.
		case item.IsDir():
		case strings.Contains(name, "/refs/"), strings.HasSuffix(base, "HEAD") && base != "FETCH_HEAD", base == "packed-refs":
			raw, _ := rootfs.ReadFile(folder, name[1:], maxGitText)
			if bytes.HasSuffix(raw, []byte("\n")) && bytes.HasPrefix(known[name], raw) {
				return nil
			}
			texts[name] = raw
			for line := range bytes.Lines(raw) {
				// A log line starts with the old and the new commit. What follows is free text.
				before, rest, _ := bytes.Cut(bytes.TrimSpace(line), []byte(" "))
				after, _, _ := bytes.Cut(rest, []byte(" "))
				for _, word := range []string{string(before), string(after)} {
					if isCommitID(word) && strings.Trim(word, "0") != "" { // Zeros stand for "no commit".
						ids[word] = true
					}
				}
			}
		}
		return nil
	})
	return ids, texts
}

// onlyGit lists the versions that are left from checkpoints that are deleted.
func (s *Store) onlyGit() []Checkpoint {
	ids, _ := s.numbers()
	list, _ := filepath.Glob(filepath.Join(s.dir, "git", "*"))
	left := map[int]Checkpoint{}
	for _, dir := range list {
		versions := s.gitVersions("git/" + filepath.Base(dir))
		for i, v := range versions {
			info, err := os.Stat(filepath.Join(s.dir, filepath.FromSlash(v.name)))
			if err == nil && i < len(versions)-1 && !needed(versions, i, ids) {
				left[v.id] = Checkpoint{ID: v.id, Time: info.ModTime(), OnlyGit: true}
			}
		}
	}
	return slices.SortedFunc(maps.Values(left), func(a, b Checkpoint) int { return b.ID - a.ID })
}

// hasOnlyGit reports whether all paths are .git folders that onlyGit lists for id.
func (s *Store) hasOnlyGit(id int, paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool {
		return path.Base(p) != ".git" || !slices.ContainsFunc(s.gitVersions(gitDir(path.Dir(p))), func(v gitVersion) bool { return v.id == id })
	})
}

// gitTarget returns the folder that a .git file of repo leads to.
func (s *Store) gitTarget(root *os.Root, file, repo string) (string, bool) {
	raw, err := rootfs.ReadFile(root, file, 4<<10)
	target, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if err != nil || !ok {
		return "", false
	}
	target = filepath.FromSlash(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(s.workspace, filepath.FromSlash(repo), target)
	}
	return filepath.Clean(target), true
}

// gitElsewhere names the part of a .git folder or file whose history is in a
// place that the store does not have: a .git file that leads out of the
// workspace, or objects that Git takes from another folder.
func (s *Store) gitElsewhere(root *os.Root, name string, kind fs.FileMode) string {
	if !kind.IsDir() {
		if target, ok := s.gitTarget(root, name, path.Dir(name)); ok && pathid.Within(target, s.workspace) {
			return ""
		}
		return name
	}
	objects, err := root.Lstat(filepath.FromSlash(name + "/objects"))
	_, shared := root.Lstat(filepath.FromSlash(name + "/" + alternates))
	if shared == nil || err == nil && objects.Mode()&fs.ModeSymlink != 0 {
		return name + "/objects"
	}
	return ""
}
