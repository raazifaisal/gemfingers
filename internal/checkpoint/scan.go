package checkpoint

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/rootfs"
)

// The limits of one checkpoint. Tests lower them.
var (
	maxEntries        = 50_000
	maxAllBytes int64 = 1 << 30
)

const (
	maxFileBytes = 5 << 20
	// listFactor is how many more names than maxEntries one level of folders can
	// have, because .gitignore can leave most of them out.
	listFactor = 5

	modeFile = "100644" // As git writes them.
	modeRun  = "100755"
	modeLink = "120000"

	excludeFile = ".git/info/exclude" // Rules that only this clone has.
	tempPrefix  = ".restore-"
)

// generated folders are made again by a tool, so they are never saved.
var generated = map[string]bool{
	"node_modules": true, "bower_components": true, ".venv": true, "venv": true, "__pycache__": true,
	".tox": true, ".nox": true, ".mypy_cache": true, ".pytest_cache": true, ".ruff_cache": true,
	".gradle": true, ".next": true, ".nuxt": true, ".svelte-kit": true, ".turbo": true, ".parcel-cache": true,
	".terraform": true, ".dart_tool": true, "Pods": true, "DerivedData": true,
}

// entry is one file or link. Links are saved as their target text and are
// never followed.
type entry struct {
	id     string // The git name of the content. Empty until the file was read.
	mode   string
	length int64 // Of the content id. 0 when this process has not read it.
	stat   stat
	rights fs.FileMode // 0 for a link, and when the checkpoint does not know them.
	extra  bool        // The project ignores it, and it is here only because it holds secrets.
}

// same reports whether e holds what the older entry held.
func (e entry) same(old entry) bool {
	return e.id == old.id && e.mode == old.mode && (e.rights == old.rights || old.rights == 0)
}

// stat decides whether a file must be read again.
type stat struct {
	size, modified, changed int64
	inode                   uint64
	mode                    fs.FileMode
}

func statOf(info fs.FileInfo) stat {
	inode, changed := identity(info)
	return stat{size: info.Size(), modified: info.ModTime().UnixNano(), changed: changed, inode: inode, mode: info.Mode()}
}

// last is the time of the last change, also when a program has set the
// modification time back.
func (s stat) last() time.Time { return time.Unix(0, max(s.modified, s.changed)) }

func entryOf(info fs.FileInfo) entry {
	e := entry{mode: modeFile, stat: statOf(info), rights: info.Mode().Perm()}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		e.mode, e.rights = modeLink, 0
	case info.Mode()&0o100 != 0:
		e.mode = modeRun
	}
	return e
}

// Skip is something in the workspace that checkpoints do not hold.
type Skip struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

const (
	whyIgnored   = "ignored by " // The file with the rule follows.
	whyLarge     = "over 5 MB"
	whyGenerated = "generated folder"
	whySpecial   = "not a normal file"
	whyRules     = "not a normal file, so its ignore rules do not count"
	whyUnread    = "cannot be read"
	whyPart      = "a part cannot be read"
	whySecret    = "credential place"
	whyGitLink   = "history of a Git folder that is elsewhere"
	whyGitName   = "a link with this name, which Git does not store"
	whyGrows     = "it grows all the time, so its newest lines are saved at most every 10 minutes" // The owner approves this text, so it has no number that changes.
	whyLimit     = "not looked at while the workspace was over its limit"
)

// limitError says that even the known files are too large. See TooLarge for the
// whole workspace.
type limitError string

func (e limitError) Error() string { return string(e) }

// view narrows a walk. The zero value takes in the whole workspace.
type view struct {
	known  map[string]bool // Only these files and folders. For a workspace that is over its limit.
	extra  map[string]bool // With known: these have the mark.
	narrow bool            // With known: leave out a changed file that paths do not name.
	paths  []string
	// sparing: keep the older version of a file that growing names. Only the save before
	// a change may do that. A restore or a comparison needs everything.
	sparing bool
	unlock  *[]string // Add missing rights of the owner to what paths name, and list it here.
}

// scan is what the workspace holds at one moment.
type scan struct {
	files     map[string]entry
	folders   map[string]fs.FileMode
	skipped   []Skip
	repos     []string          // Folders that have a .git folder, or a .git file as in a submodule. "." is the workspace.
	gits      []int             // For each of repos, the checkpoint of its version. Filled by saveGitFolders.
	answers   map[string]string // What git said about each new path: the file that ignores it, or "".
	rules     map[string]stat   // Every ignore file, to know when answers are out of date.
	leftovers []string          // Temporary files of a restore that was killed.
	partial   bool              // The view left files out.
	asking    time.Duration     // The time that is left for questions to git.
	unruled   bool              // Git could not say what the project ignores.
	only      string            // Set when this is one file and not the whole workspace.
}

type folder struct {
	path  string
	fresh bool // An ignore file above changed: ask git again.
	blind bool // An ignore file above would stop git: do not ask.
}

type found struct {
	path string
	info fs.FileInfo // Nil for a folder.
	from folder
}

// look walks the workspace, one level of folders at a time, so that git is
// asked about new names in few calls and an ignored folder is never opened.
// Everything goes through root: a folder that turns into a link to another
// place while we walk leads nowhere.
func (s *Store) look(root *os.Root, v view) (*scan, error) {
	now := &scan{
		files: make(map[string]entry, len(s.state.files)), folders: make(map[string]fs.FileMode, len(s.state.folders)),
		answers: map[string]string{}, rules: map[string]stat{}, partial: v.known != nil,
		asking: askTimeout,
	}
	exclude := filepath.Join(s.workspace, filepath.FromSlash(excludeFile))
	if info, err := os.Stat(exclude); err == nil { // Git follows a link here, so its target counts.
		now.rules[excludeFile] = statOf(info)
		if !info.Mode().IsRegular() {
			now.skip(excludeFile, whyRules)
			exclude = os.DevNull
		}
	}
	// This file is in no checkpoint, so its age is the only sign that a command changed it.
	excluded := whyIgnored + excludeFile + " (last changed " + now.rules[excludeFile].last().Format("2006-01-02 15:04:05") + ")"
	level := []folder{{path: ".", fresh: now.rules[excludeFile] != s.state.rules[excludeFile]}}
	seen := 0
	var secrets []ignoredSecret
	for len(level) > 0 {
		var items []found
		listed := 0
		for _, dir := range level {
			list, names := s.open(root, &dir, now, v)
			items = append(items, list...)
			if listed += names; listed > listFactor*maxEntries && v.known == nil { // Too many even to ask git about them.
				return nil, s.tooMany(now, items, seen+listed)
			}
		}
		ignored := map[string]string{}
		if v.known == nil { // Known names stay in, so there is nothing to ask.
			ignored = s.ask(items, now, exclude)
		}
		// Only now it is known what counts. Ignored files next to saved ones do not.
		items = slices.DeleteFunc(items, func(item found) bool {
			why := whyIgnored + ignored[item.path]
			switch ignored[item.path] {
			case "":
				return false
			case excludeFile:
				why = excluded
			}
			if canHoldSecrets(item) {
				secrets = append(secrets, ignoredSecret{item, why})
			} else {
				now.skip(item.path, why)
			}
			return true
		})
		if seen += len(items); seen > maxEntries && v.known == nil {
			return nil, s.tooMany(now, items, seen)
		}
		level = level[:0]
		for _, item := range items {
			switch {
			case item.info == nil:
				level = append(level, folder{path: item.path, fresh: item.from.fresh, blind: item.from.blind})
			case item.info.Size() > maxFileBytes:
				now.skip(item.path, whyLarge)
			case !v.canRead(root, &item):
				now.skip(item.path, whyUnread)
			default:
				e := entryOf(item.info)
				if v.narrow && !wanted(item.path, v.paths) && e.stat != s.state.files[item.path].stat {
					now.skip(item.path, whyLimit)
					continue
				}
				e.extra = v.extra[item.path]
				now.files[item.path] = e
			}
		}
	}
	s.keepSecrets(root, now, v, secrets)
	switch {
	case v.known != nil:
		now.answers, now.rules = s.state.answers, s.state.rules
	case now.unruled: // Ask about every name again next time.
		now.rules = nil
	}
	return now, s.checkSize(now, v)
}

// checkSize refuses more than a checkpoint may hold.
func (s *Store) checkSize(now *scan, v view) error {
	var total int64
	for _, e := range now.files {
		total += e.stat.size
	}
	if total <= maxAllBytes {
		return nil
	}
	if v.known != nil {
		return limitError(fmt.Sprintf("The files to save first need more than %d MB. Name fewer files or folders.", maxAllBytes>>20))
	}
	all := &node{}
	for name, e := range now.files {
		all.add(path.Dir(name), e.stat.size, 1)
	}
	return s.tooLarge(all, now, maxAllBytes, total-maxAllBytes, func(n int64) string {
		return fmt.Sprintf("%d MB", max(1, n>>20))
	})
}

// tooMany is the error for more entries than one checkpoint may have. The walk
// stopped there, so the numbers are what was seen until then.
func (s *Store) tooMany(now *scan, items []found, seen int) error {
	all := &node{}
	for name := range now.files {
		all.add(path.Dir(name), 1, 1)
	}
	for _, item := range items {
		if item.info == nil {
			all.add(item.path, 1, 0)
		} else {
			all.add(path.Dir(item.path), 1, 1)
		}
	}
	return s.tooLarge(all, now, int64(maxEntries), int64(seen-maxEntries), func(n int64) string {
		return fmt.Sprintf("%d files", n)
	})
}

// readable is false for a .gitignore that would make git wait, such as a named
// pipe that nobody writes to.
func readable(mode fs.FileMode) bool {
	return mode.IsRegular() || mode.IsDir() || mode&fs.ModeSymlink != 0 // Git does not follow this link.
}

// canRead reports whether the owner may read a file. It adds the right when the
// view allows that.
func (v view) canRead(root *os.Root, item *found) bool {
	if !item.info.Mode().IsRegular() || item.info.Mode()&0o400 != 0 || os.Geteuid() == 0 {
		return true
	}
	if !v.open(root, item.path) {
		return false
	}
	info, err := root.Lstat(filepath.FromSlash(item.path))
	if err == nil {
		item.info = info
	}
	return err == nil
}

// open gives the owner back the right to read something, so that the undo
// checkpoint can hold it.
func (v view) open(root *os.Root, name string) bool {
	if v.unlock == nil || !wanted(name, v.paths) && !leadsTo(name, v.paths) {
		return false
	}
	info, err := root.Lstat(filepath.FromSlash(name))
	if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
		return false
	}
	need := fs.FileMode(0o400)
	if info.IsDir() {
		need = 0o500
	}
	perm := info.Mode().Perm()
	if perm&need == need || setRights(root, name, info, perm|need) != nil {
		return false
	}
	*v.unlock = append(*v.unlock, name)
	return true
}

// setRights changes who may read and write, and nothing else in the mode.
func setRights(root *os.Root, name string, info fs.FileInfo, perm fs.FileMode) error {
	return root.Chmod(filepath.FromSlash(name), info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)|perm)
}

// open lists one folder and leaves out what is never saved. names counts all of it.
func (s *Store) open(root *os.Root, dir *folder, now *scan, v view) (items []found, names int) {
	v.open(root, dir.path)
	f, err := rootfs.Open(root, dir.path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			now.skip(dir.path, whyUnread)
		}
		return nil, 0
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && dir.path != "." {
		now.folders[dir.path] = info.Mode().Perm()
	}
	hidden := 0
	const batch = 1000
	for more := true; more && (v.known != nil || names <= listFactor*maxEntries); {
		list, err := f.ReadDir(batch)
		names += len(list)
		for _, item := range list {
			items = s.take(root, items, item, dir, now, v)
		}
		more = len(list) == batch
		var one *fs.PathError
		switch {
		case err == nil || err == io.EOF:
		case errors.As(err, &one) && one.Op == "fstatat": // Only one name failed, and the next call goes on after it.
			hidden++
			more = true
		default:
			now.skip(dir.path, whyPart)
			more = false
		}
	}
	if hidden > 0 {
		now.nameHidden(root, dir.path, hidden)
	}
	rule := path.Join(dir.path, ".gitignore")
	dir.fresh = dir.fresh || now.rules[rule] != s.state.rules[rule]
	for i := range items {
		items[i].from = *dir
	}
	return items, names
}

// nameHidden finds the names in a folder that the disk does not describe, for
// example because an access list forbids it. Such a name must not keep the
// others out of the checkpoint, and the error does not say which one it is.
func (now *scan) nameHidden(root *os.Root, dir string, count int) {
	if f, err := rootfs.Open(root, dir); err == nil {
		list, _ := f.Readdirnames(-1)
		_ = f.Close()
		for _, name := range list {
			name = path.Join(dir, name)
			if _, err := root.Lstat(filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				now.skip(name, whyUnread)
				count--
			}
		}
	}
	if count > 0 { // It can be read again now, but this scan does not have it.
		now.skip(dir, whyPart)
	}
}

// take adds one name of a folder to items, or says why it is left out.
func (s *Store) take(root *os.Root, items []found, item fs.DirEntry, dir *folder, now *scan, v view) []found {
	name := path.Join(dir.path, item.Name())
	kind := item.Type()
	// Like the disk of a Mac, which finds .GITIGNORE when git opens .gitignore.
	isRule := strings.EqualFold(item.Name(), ".gitignore")
	switch {
	case strings.EqualFold(item.Name(), ".git"):
		now.repos = append(now.repos, dir.path)
		if place := s.gitElsewhere(root, name, kind); place != "" {
			now.skip(place, whyGitLink)
		}
		return items
	case item.Name() == ".DS_Store" && kind.IsRegular(), kind.IsDir() && leftover.MatchString(item.Name()):
		return items
	case isTemp(item.Name()) && (kind.IsRegular() || kind&fs.ModeSymlink != 0):
		now.leftovers = append(now.leftovers, name)
		return items
	case v.known != nil && !v.known[name]:
		return items
	case s.secret(name):
		now.skip(name, whySecret)
		return items
	case kind&fs.ModeSymlink != 0 && strings.EqualFold(item.Name(), ".gitmodules"): // Git would refuse the whole checkpoint.
		now.skip(name, whyGitName)
		return items
	case kind.IsDir() && generated[item.Name()]:
		now.skip(name, whyGenerated)
		return items
	case kind.IsDir():
		return append(items, found{path: name})
	}
	info, err := item.Info()
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			now.skip(name, whyUnread)
		}
		return items
	}
	if isRule {
		now.rules[path.Join(dir.path, ".gitignore")] = statOf(info)
		dir.blind = dir.blind || !readable(kind)
	}
	switch {
	case kind.IsRegular() || kind&fs.ModeSymlink != 0:
		return append(items, found{path: name, info: info})
	case isRule:
		now.skip(name, whyRules)
	default:
		now.skip(name, whySpecial)
	}
	return items
}

// ask finds out which items the project ignores. A path that the last
// checkpoint holds stays in, whatever .gitignore says now: a command must not
// be able to hide files from the next checkpoint and then delete them.
//
// A command can also write rules that git needs hours for. That must not stop
// a save or a restore. Then the older answers count, and new names stay in.
func (s *Store) ask(items []found, now *scan, exclude string) map[string]string {
	ignored := map[string]string{}
	var unknown []string
	for _, item := range items {
		if e, saved := s.state.files[item.path]; saved && !e.extra || s.state.parents[item.path] {
			continue
		}
		answer, known := s.state.answers[item.path]
		switch {
		case !known && (item.from.blind || now.unruled): // Better to save too much than too little.
		case !known || item.from.fresh && !item.from.blind && !now.unruled:
			unknown = append(unknown, item.path)
		default:
			now.answers[item.path] = answer
			ignored[item.path] = answer
		}
	}
	start := time.Now()
	answers, err := s.git.ignored(s.workspace, exclude, unknown, now.asking)
	now.asking -= time.Since(start)
	if err != nil {
		now.unruled = true
		answers = s.state.answers
	}
	for _, name := range unknown {
		if answer, known := answers[name]; known || err == nil {
			now.answers[name] = answer
			ignored[name] = answer
		}
	}
	for _, item := range items { // Without an answer the mark stays.
		if s.state.files[item.path].extra && ignored[item.path] == "" && (item.from.blind || now.unruled) {
			ignored[item.path] = "an ignore file"
		}
	}
	return ignored
}

func (now *scan) skip(path, why string) {
	now.skipped = append(now.skipped, Skip{Path: path, Why: why})
}

// isTemp reports whether a restore made this name for a file that was not
// complete yet: ".restore-" and the text of rand.Text.
func isTemp(name string) bool {
	text, ok := strings.CutPrefix(name, tempPrefix)
	return ok && len(text) == 26 && strings.Trim(text, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == ""
}

// content reads a file or the target of a link.
func content(root *os.Root, name string, e entry) ([]byte, error) {
	if e.mode == modeLink {
		target, err := root.Readlink(filepath.FromSlash(name))
		return []byte(target), err
	}
	return rootfs.ReadFile(root, name, maxFileBytes)
}
