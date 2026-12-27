package watchlist

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
	"gemfingers/internal/secretfile"
)

const (
	maxFolders = 100_000
	maxDepth   = 100 // Each level keeps one folder open.
	maxRepos   = 200

	// recent is longer than one tick of the clock of any disk: a folder that
	// changed just now can change again and keep the same time.
	recent = 100 * time.Millisecond
)

// identity tells whether a folder still has the same entries. The time alone is
// not enough: macOS can clone a folder into another one and leave its time as it
// was. Only the size and the number of links show that. The zero value is never
// the same as anything.
type identity struct {
	inode   uint64
	changed int64
	links   uint64
	size    int64
}

// folder is what the last search saw in one folder.
type folder struct {
	id      identity
	folders []string          // Without .git.
	secrets []string          // Files and links with the name of a secret file.
	links   []string          // Git follows the ones below .git/modules.
	caches  map[string]string // The links that lead to the package caches, and where they lead.
	git     bool              // It has an entry .git.
	bare    bool              // It is a Git folder itself: Git goes by the names in it.
}

// repos are the Git folders of the workspace.
type repos struct {
	folders []string
	bare    []string          // Git uses these only when it starts inside them or pushes to them.
	trees   []string          // The folders with an entry .git.
	outside map[string]string // Files and links that lead Git out of the workspace, to a sum of their content.
	hidden  []string          // What the search could not look into.
}

// search is one walk through all folders of the workspace. It leaves out none,
// also not node_modules or ignored ones: "git status" in the project looks into
// every repository that is in the index, wherever it is.
type search struct {
	workspace string
	data      string // The data folder of the server.
	root      *os.Root
	old, now  map[string]folder
	removed   []string
	repos
}

// find updates the list of Git folders. Those that are known come first, so
// that many new ones cannot push them over the limit.
func (w *Watch) find(root *os.Root) {
	began := time.Now()
	s := &search{workspace: w.workspace, data: pathid.Canonical(config.Dir()), root: root, old: w.folders, now: make(map[string]folder, len(w.folders))}
	s.outside = map[string]string{}
	for _, dir := range w.repos.folders {
		if s.isGit(dir) {
			s.add(dir)
		}
	}
	s.enter(&spot{dir: root}, ".", ".", 0, false)
	s.bare = slices.DeleteFunc(s.bare, func(dir string) bool { return slices.Contains(s.folders, dir) })
	for _, name := range s.removed {
		w.tell("Removed " + printable(name) + ": it led Git to a folder outside the project where commands can write, and the settings there can start a program outside the sandbox. Tell the owner.")
	}
	w.folders, w.repos, w.secrets = s.now, s.repos, secretFiles(s.now)
	w.searched, w.searchTime = time.Now(), time.Since(began)
}

// spot is a folder on the way of the search. It is opened only when something
// below it is new: to open a folder takes ten times as long as to see that it
// did not change, and in a large project almost nothing changes.
type spot struct {
	up   *spot
	base string
	dir  *os.Root
}

func (s *spot) open() (*os.Root, error) {
	if s.dir != nil {
		return s.dir, nil
	}
	up, err := s.up.open()
	if err == nil {
		s.dir, err = up.OpenRoot(s.base)
	}
	return s.dir, err
}

func (s *spot) close() {
	if s.dir != nil {
		s.dir.Close()
	}
}

// enter looks at one folder and at all below it. inGit is true below
// .git/modules and .git/worktrees, which hold Git folders at any depth.
func (s *search) enter(parent *spot, base, name string, depth int, inGit bool) {
	if len(s.now) >= maxFolders {
		s.hide(fmt.Sprintf("everything after the first %d folders", maxFolders))
		return
	}
	info, err := os.Lstat(s.workspace + "/" + name)
	if err == nil && inGit && info.Mode()&fs.ModeSymlink != 0 {
		s.linked(name)
		return
	}
	if err != nil || !info.IsDir() {
		s.failed(name, err)
		return
	}
	if depth > maxDepth {
		s.hide(name)
		return
	}
	f, known := s.old[name]
	if id := identityOf(info); !known || f.id != id || id == (identity{}) {
		up, err := parent.open()
		if err == nil {
			f, err = s.list(up, base, name)
		}
		if errors.Is(err, fs.ErrPermission) && info.Mode().Perm()&0o100 != 0 && up != nil {
			unlock(up, base) // Git can enter this folder by its name, but we cannot list it.
			f, err = s.list(up, base, name)
		}
		if err != nil {
			s.failed(name, err)
			return
		}
	}
	s.now[name] = f
	// Git refuses a submodule inside the complete Git folder of another one. It
	// does not look at .git/modules itself, whatever a command puts there.
	if inGit && f.bare && depth > 0 {
		s.add(name)
		return
	}
	if f.git && !inGit {
		s.trees = append(s.trees, name)
		s.repository(path.Join(name, ".git"))
	}
	if f.bare && !inGit {
		s.bare = append(s.bare, name)
		if common, ok := s.common(name); ok {
			s.bare = append(s.bare, common)
		}
	}
	if inGit {
		for _, link := range f.links {
			s.linked(path.Join(name, link))
		}
	}
	for link, target := range f.caches {
		if info, err := os.Stat(target); err == nil && info.IsDir() { // The owner could use Git there.
			s.outside[path.Join(name, link)] = sum([]byte(target))
		}
	}
	here := &spot{up: parent, base: base}
	defer here.close()
	for _, item := range f.folders {
		s.enter(here, item, path.Join(name, item), depth+1, inGit)
	}
}

func (s *search) list(parent *os.Root, base, name string) (folder, error) {
	var f folder
	dir, err := rootfs.Open(parent, base)
	if err != nil {
		return f, err
	}
	defer dir.Close()
	info, err := dir.Stat() // Of the open folder: another one can have its place by now.
	if err != nil {
		return f, err
	}
	if id := identityOf(info); time.Since(time.Unix(0, id.changed)) > recent {
		f.id = id
	}
	items, err := dir.ReadDir(-1)
	var head, objects, refs, common bool
	for _, item := range items {
		entry := item.Name()
		switch { // Most disks of a Mac ignore letter case.
		case strings.EqualFold(entry, ".git"):
			f.git = true
			continue
		case strings.EqualFold(entry, "HEAD"):
			head = !item.IsDir()
		case strings.EqualFold(entry, "objects"):
			objects = true
		case strings.EqualFold(entry, "refs"):
			refs = true
		case strings.EqualFold(entry, "commondir"):
			common = true // The other two are in the folder that this file names.
		}
		if item.IsDir() {
			f.folders = append(f.folders, entry)
		} else if secretfile.FormatOf(entry) != secretfile.None {
			f.secrets = append(f.secrets, entry)
		}
		if item.Type()&fs.ModeSymlink != 0 {
			f.links = append(f.links, entry)
			if target, ok := s.toCache(parent, base, name, entry); ok {
				if f.caches == nil {
					f.caches = map[string]string{}
				}
				f.caches[entry] = target
			}
		}
	}
	f.bare = head && (common || objects && refs)
	return f, err
}

// toCache returns where a link leads when that is a place outside the workspace
// where commands can write. A link to another link in the workspace does not
// count, because that one is looked at too.
func (s *search) toCache(parent *os.Root, base, name, link string) (string, bool) {
	target, err := parent.Readlink(path.Join(base, link))
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(s.workspace, name, target)
	}
	return target, !pathid.Within(target, s.workspace) && pathid.Within(pathid.Canonical(target), s.data)
}

// linked handles a link in .git/modules or .git/worktrees, or in place of one of
// them. Git follows it, but Git never makes one. It is not followed over more
// than one step, because links can lead in circles.
func (s *search) linked(name string) {
	switch dir, ok := s.inside(s.workspace + "/" + name); {
	case !ok:
		s.leadsOut(name, dir)
	case s.isGit(dir):
		s.add(dir)
	default:
		s.hide(name)
	}
}

// repository follows an entry .git the way Git does: it is the Git folder, a
// link to it, or a file that names it.
func (s *search) repository(name string) {
	if info, err := s.root.Lstat(name); err == nil && info.IsDir() {
		s.add(name)
		return
	}
	info, err := s.root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	target := s.workspace + "/" + name
	if err == nil && !info.IsDir() {
		raw, _ := rootfs.ReadFile(s.root, name, maxFile)
		text, ok := strings.CutPrefix(string(raw), "gitdir: ")
		if !ok {
			return // Git refuses it too.
		}
		target = s.join(path.Dir(name), text)
	}
	dir, ok := s.inside(target)
	if !ok {
		s.leadsOut(name, dir)
		return
	}
	if s.isGit(dir) {
		s.add(dir)
	}
}

// leadsOut handles a file or link that leads Git out of the workspace. Commands
// cannot write there, except in the caches and the home folder that the server
// gives them. Nobody but a command leads Git to those, so such a file goes away.
func (s *search) leadsOut(name, target string) {
	if pathid.Within(target, s.data) && s.root.Remove(name) == nil {
		s.removed = append(s.removed, name)
		return
	}
	s.outside[name] = sum([]byte(target))
}

func (s *search) isGit(dir string) bool { return !missing(s.workspace, dir+"/HEAD") }

// missing reports that a file is not there, also not behind a link. It is a
// quick look before the slow way through os.Root, and never more than that.
func missing(workspace, name string) bool {
	_, err := os.Lstat(workspace + "/" + name)
	return errors.Is(err, fs.ErrNotExist)
}

// add takes a Git folder and everything that belongs to it.
func (s *search) add(dir string) {
	if slices.Contains(s.folders, dir) {
		return
	}
	if len(s.folders) >= maxRepos {
		s.hide(fmt.Sprintf("the Git folders after the first %d", maxRepos))
		return
	}
	s.folders = append(s.folders, dir)
	if s.closed(dir) {
		if info, err := s.root.Lstat(dir); err == nil && info.Mode().Perm()&0o100 != 0 {
			unlock(s.root, dir) // Git can still read the settings in such a folder.
		}
		if s.closed(dir) {
			s.hide(dir)
			return
		}
	}
	if common, ok := s.common(dir); ok {
		s.add(common)
	}
	for _, sub := range []string{"/modules", "/worktrees"} {
		s.enter(&spot{dir: s.root}, dir+sub, dir+sub, 0, true)
	}
}

func (s *search) closed(dir string) bool {
	f, err := os.OpenFile(s.workspace+"/"+dir, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err == nil {
		f.Close()
	}
	return errors.Is(err, fs.ErrPermission)
}

// common returns the folder that the file commondir names. A linked worktree
// has its settings and hooks there.
func (s *search) common(dir string) (string, bool) {
	pointer := dir + "/commondir"
	if missing(s.workspace, pointer) {
		return "", false
	}
	raw, err := rootfs.ReadFile(s.root, pointer, maxFile)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.outside[pointer] = sum(nil)
		}
		return "", false
	}
	common, ok := s.inside(s.join(dir, string(raw)))
	if !ok {
		s.leadsOut(pointer, common)
	}
	return common, ok
}

// join reads a path the way Git does: line ends at the end do not count, and
// then it stops at the first zero byte. It does not clean the path: ".." after a
// link depends on where the link leads.
func (s *search) join(dir, target string) string {
	target, _, _ = strings.Cut(strings.TrimRight(target, "\r\n"), "\x00")
	if filepath.IsAbs(target) {
		return target
	}
	return s.workspace + "/" + dir + "/" + target
}

// inside returns the place in the workspace where a path really leads, or false
// and the full path when that is somewhere else.
func (s *search) inside(target string) (string, bool) {
	real := pathid.Canonical(target)
	if real != s.workspace && !pathid.Within(real, s.workspace) {
		return real, false
	}
	rel, err := filepath.Rel(s.workspace, real)
	return filepath.ToSlash(rel), err == nil
}

// failed notes a folder that is there but closed to us. Git can still open a
// folder in it by its name.
func (s *search) failed(name string, err error) {
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.hide(name)
	}
}

func (r *repos) hide(what string) {
	if !slices.Contains(r.hidden, what) {
		r.hidden = append(r.hidden, what)
	}
}

// configs are the settings files that Git reads in these folders.
func (r *repos) configs() []string {
	var names []string
	for _, dir := range r.folders {
		names = append(names, path.Join(dir, "config"), path.Join(dir, "config.worktree"))
	}
	return names
}

// InGit reports whether path is in a Git folder. Such a folder can have any
// name when a file .git points to it.
func (w *Watch) InGit(file string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inGit(file)
}

func (w *Watch) inGit(file string) bool {
	return slices.ContainsFunc(w.repos.folders, func(dir string) bool {
		dir = filepath.Join(w.workspace, filepath.FromSlash(dir))
		return pathid.MaybeSame(file, dir) || pathid.MaybeWithin(file, dir)
	})
}
