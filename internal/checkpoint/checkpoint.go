// Package checkpoint saves the workspace before each change, so that the owner
// can undo what Gemini did.
//
// The store is a separate Git database in the server's data folder, where no
// command can reach it. The project's own .git is never touched and never run:
// it can hold settings that start programs. Git is used only to keep content.
// This package walks the workspace itself and pipes the files into
// "git fast-import". One walk compares size, times, and inode of each file with
// the last checkpoint, so a call that finds no change writes nothing.
//
// Each checkpoint is one commit without a parent, under refs/cp/<number>.
package checkpoint

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gemfingers/internal/config"
	"gemfingers/internal/gitcmd"
	"gemfingers/internal/guard"
	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
	"gemfingers/internal/sharedfile"
	"gemfingers/internal/toolerr"
)

const (
	refDir   = "refs/cp"
	lockWait = 30 * time.Second

	maxListedSkips = 100
	maxLeft        = 10_000
)

// Checkpoint is one saved state of the workspace.
type Checkpoint struct {
	ID      int
	Time    time.Time
	Reason  string // What was about to happen.
	Last    string // The last action that started from these files, if it is another one.
	OnlyGit bool   // The checkpoint is deleted, but the store still has the .git folder from then.
	about
}

// about is stored with each checkpoint.
type about struct {
	Files       int      `json:"files"`
	Changed     int      `json:"changed"`          // Compared with the checkpoint before it.
	Before      string   `json:"before,omitempty"` // The last action that started from the checkpoint before it.
	Skipped     []Skip   `json:"skipped,omitempty"`
	MoreSkipped int      `json:"moreSkipped,omitempty"`
	Repos       []string `json:"repos,omitempty"`   // Folders whose .git is saved.
	Git         []int    `json:"git,omitempty"`     // For each of them, the checkpoint that its version was made for.
	Partial     bool     `json:"partial,omitempty"` // The workspace was over its limit: files are missing here.
	Only        string   `json:"only,omitempty"`    // The one file that was saved. The others are older.
	Rights      *rights  `json:"rights,omitempty"`
	NoRights    bool     `json:"noRights,omitempty"` // Rights and Empty would be too long.
	Empty       []string `json:"empty,omitempty"`    // Folders without a saved file.
	Extra       []string `json:"extra,omitempty"`    // Files that the project ignores. See keepSecrets.
}

// state is what the newest checkpoint holds, plus the file times that belong to it.
type state struct {
	id      int
	tree    string
	files   map[string]entry
	parents map[string]bool        // The folders of these files.
	folders map[string]fs.FileMode // The rights of all folders. Nil when the checkpoint does not know them.
	skipped []Skip
	answers map[string]string
	rules   map[string]stat
	gits    map[string]gitVersion // For each .git folder: the last version. Without one, compare everything.
	repos   []string              // The folders whose .git the last save of this process has. For Uncovered.
	waiting map[string]entry      // What the workspace has of the files that growing holds back. files has the older versions.
}

// Store holds the checkpoints of one workspace.
type Store struct {
	workspace string
	dir       string

	mu     sync.Mutex
	off    bool
	git    *git
	lock   *os.File
	secret func(rel string) bool
	state  state
	seen   map[string]entry   // What Now found, so that it does not read a file twice.
	lists  map[string]listing // The object folders, by their full path.
	bytes  int64              // Written since the last tidy.
	last   string             // The last action that needed no new checkpoint.
	failed error              // Why the last action got no checkpoint.
	left   []Skip             // Everything that was left out since the start, also what is gone again.

	growths map[string]growth
	whole   []*func(file string) bool // See WholeFor.
	clock   func() time.Time          // Another clock, for a test.
}

var (
	openMu sync.Mutex
	opened = map[string]*Store{}
)

// Open returns the store of a workspace. Everyone in this process gets the
// same one. Nothing is written before the first Save.
func Open(workspace string) *Store {
	workspace = pathid.Canonical(workspace)
	dir := config.WorkspaceData("checkpoints", workspace)
	openMu.Lock()
	defer openMu.Unlock()
	if opened[dir] == nil {
		opened[dir] = &Store{workspace: workspace, dir: dir, lists: map[string]listing{}}
	}
	return opened[dir]
}

// SetOff stops or starts the saving. Only the owner's --no-checkpoints may do this.
func (s *Store) SetOff(off bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.off = off
}

// Save makes a checkpoint when something changed since the last one. An error
// means that the coming change must not happen.
func (s *Store) Save(reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.off {
		return nil
	}
	err := s.locked(func() error {
		before := s.state.id
		err := s.save(reason, view{sparing: true})
		if err == nil && s.state.id == before {
			s.last = reason
		}
		if err == nil && s.state.id != before && (s.state.id%tidyEvery == 1 || s.bytes > storeLimit/4) {
			s.bytes = 0
			err = s.tidy()
		}
		return err
	})
	s.failed = err
	var limit *TooLarge
	if errors.As(err, &limit) {
		return &TooLarge{msg: "No checkpoint could be saved, so nothing was changed. " + limit.msg, Lines: limit.Lines}
	}
	if err != nil {
		return toolerr.Newf("No checkpoint could be saved, so nothing was changed. %s Tell the owner. As a last resort, the owner can start the server with --no-checkpoints.", err)
	}
	return nil
}

// locked runs fn while no other process uses the store.
func (s *Store) locked(fn func() error) error {
	if s.git == nil {
		program, err := gitcmd.Find(s.workspace, s.dir)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return err
		}
		lock, err := sharedfile.Open(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		s.git, s.lock, s.secret = &git{program, s.dir}, lock, guard.SensitiveInside(s.workspace)
	}
	for deadline := time.Now().Add(lockWait); !tryLock(s.lock); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.New("Another gemfingers program is using the checkpoints of this workspace. Try again when it has finished.")
		}
	}
	defer unlock(s.lock)
	if err := s.git.create(s.workspace); err != nil {
		return err
	}
	if err := s.refresh(); err != nil {
		return err
	}
	return fn()
}

// numbers lists the checkpoints, oldest first.
func (s *Store) numbers() ([]int, error) {
	list, err := os.ReadDir(filepath.Join(s.dir, filepath.FromSlash(refDir)))
	if err != nil {
		return nil, err
	}
	var ids []int
	for _, item := range list {
		if id, err := strconv.Atoi(item.Name()); err == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

func ref(id int) string { return fmt.Sprintf("%s/%06d", refDir, id) }

// refresh loads the newest checkpoint when this process does not know it yet:
// after a start, or when the owner used the command line in between.
func (s *Store) refresh() error {
	ids, err := s.numbers()
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		s.last = ""
		s.state = state{gits: map[string]gitVersion{}}
		return nil
	}
	newest := ids[len(ids)-1]
	if newest == s.state.id {
		return nil
	}
	s.last = ""
	saved, err := s.load(newest)
	if err != nil {
		return fmt.Errorf("The store %s is damaged; move it away to start a new one. %w", s.dir, err)
	}
	for name, e := range saved.files {
		if known, ok := s.state.files[name]; ok && known.same(e) {
			known.extra = e.extra
			saved.files[name] = known
		}
	}
	if s.state.gits == nil {
		s.state.gits = map[string]gitVersion{}
	}
	s.state.id, s.state.tree, s.state.files, s.state.folders = newest, saved.tree, saved.files, saved.folders
	s.state.parents, s.state.skipped, s.state.waiting = folders(saved.files), saved.facts.Skipped, nil
	return nil
}

// loaded is a checkpoint that was read from the store.
type loaded struct {
	tree    string
	files   map[string]entry
	folders map[string]fs.FileMode // Nil when the checkpoint does not know them.
	facts   about
}

func (s *Store) load(id int) (loaded, error) {
	raw, err := s.git.run(nil, "rev-parse", "--verify", "--quiet", ref(id)+"^{tree}")
	if err != nil {
		return loaded{}, err
	}
	saved := loaded{tree: strings.TrimSpace(string(raw)), files: map[string]entry{}}
	raw, err = s.git.run(nil, "ls-tree", "-r", "-z", saved.tree)
	if err != nil {
		return loaded{}, err
	}
	for _, line := range strings.Split(string(raw), "\x00") {
		info, name, ok := strings.Cut(line, "\t") // "100644 blob <id>\t<name>"
		if fields := strings.Fields(info); ok && len(fields) == 3 {
			saved.files[name] = entry{mode: fields[0], id: fields[2]}
		}
	}
	list, err := s.list(ref(id))
	if err != nil || len(list) != 1 {
		return loaded{}, errors.Join(err, fmt.Errorf("checkpoint %d has no description", id))
	}
	saved.facts = list[0].about
	saved.folders = saved.facts.apply(saved.files)
	for _, name := range saved.facts.Extra {
		if e, ok := saved.files[name]; ok {
			e.extra = true
			saved.files[name] = e
		}
	}
	return saved, nil
}

// save compares the workspace with the newest checkpoint and stores the difference.
func (s *Store) save(reason string, v view) error {
	root, err := s.openRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	now, err := s.look(root, v)
	if err != nil {
		return err
	}
	for _, name := range now.leftovers {
		_ = root.Remove(filepath.FromSlash(name))
	}

	importer := &importer{git: s.git}
	defer importer.stop()
	var changed []string
	var grown []Skip
	waiting := map[string]entry{}
	other := 0 // Files and folders that only have new rights, and folders that came or went.
	for _, name := range slices.Sorted(maps.Keys(now.files)) {
		e := now.files[name]
		old, known := s.state.files[name]
		if known && old.stat == e.stat {
			e.id, e.length = old.id, old.length
			now.files[name] = e
			continue
		}
		data, err := content(root, name, e)
		if err != nil {
			delete(now.files, name)
			if !errors.Is(err, fs.ErrNotExist) {
				now.skip(name, whyUnread)
			}
			continue
		}
		e.id, e.length = blobID(data), int64(len(data))
		now.files[name] = e
		if known && e.id == old.id && e.mode == old.mode {
			if !e.same(old) {
				other++
			}
			continue
		}
		if v.sparing && known && s.growing(name, old, e, data) {
			now.files[name], waiting[name] = old, e
			grown = append(grown, Skip{Path: name, Why: whyGrows})
			continue
		}
		if err := importer.blob(e.id, data); err != nil {
			return err
		}
		s.bytes += int64(len(data))
		changed = append(changed, name)
	}
	var removed []string
	for name := range s.state.files {
		if _, still := now.files[name]; !still {
			removed = append(removed, name)
		}
	}
	slices.Sort(removed)
	now.skipped = append(now.skipped, grown...)
	other += differentFolders(s.state.folders, now.folders)

	next := s.state.id + 1
	gits, err := s.saveGitFolders(root, now, next)
	if err != nil {
		return err
	}
	id, tree, count := s.state.id, s.state.tree, len(changed)+len(removed)+other
	if id == 0 || gits || count > 0 {
		id = next
		tree, err = importer.commit(ref(id), message(reason, s.last, now, count), tree, now.files, changed, removed)
		if err != nil {
			return err
		}
	}
	if id != s.state.id {
		s.last = ""
	}
	if s.left == nil || !slices.Equal(now.skipped, s.state.skipped) {
		s.left = join(now.skipped, s.left)
		s.left = s.left[:min(len(s.left), maxLeft)]
	}
	parents := s.state.parents
	if len(changed)+len(removed) > 0 || parents == nil {
		parents = folders(now.files)
	}
	s.state = state{
		id: id, tree: tree, files: now.files, parents: parents, folders: now.folders,
		skipped: now.skipped, answers: now.answers, rules: now.rules, gits: s.state.gits, repos: now.repos,
		waiting: waiting,
	}
	return nil
}

func (s *Store) openRoot() (*os.Root, error) {
	root, err := os.OpenRoot(s.workspace)
	if !errors.Is(err, fs.ErrPermission) {
		return root, err
	}
	text := "The workspace folder cannot be opened, because you have no right to it."
	if info, err := os.Lstat(s.workspace); err == nil && info.Mode()&0o700 != 0o700 {
		text += " A restore of any checkpoint tries to put this right back."
	}
	if runtime.GOOS == "darwin" {
		text += " If a lock or an access list is the reason, run chflags nouchg and then chmod -N on the folder."
	}
	return nil, errors.New(text)
}

// differentFolders counts the folders that came, went, or have new rights.
func differentFolders(old, now map[string]fs.FileMode) int {
	if old == nil { // Not known.
		return 0
	}
	count := 0
	for name, perm := range now {
		if before, had := old[name]; !had || before != perm {
			count++
		}
	}
	for name := range old {
		if _, still := now[name]; !still {
			count++
		}
	}
	return count
}

// message is the text of the commit: the reason on the first line, then the facts.
func message(reason, before string, now *scan, changed int) string {
	facts := about{
		Files: len(now.files), Changed: changed, Before: oneLine(before, 200), Skipped: now.skipped,
		Repos: now.repos, Git: now.gits, Partial: now.partial, Only: now.only,
	}
	if extra := len(facts.Skipped) - maxListedSkips; extra > 0 {
		facts.Skipped, facts.MoreSkipped = facts.Skipped[:maxListedSkips], extra
	}
	facts.Rights, facts.Empty = rightsOf(now.files, now.folders)
	facts.NoRights = facts.Rights == nil
	facts.Extra = marked(now.files)
	raw, _ := json.Marshal(facts)
	return oneLine(reason, 200) + "\n\n" + string(raw)
}

// oneLine makes text from Gemini safe to store and print.
func oneLine(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, strings.ToValidUTF8(text, " "))
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) > limit {
		runes = append(runes[:limit], '…')
	}
	return string(runes)
}

// List returns the checkpoints, newest first, what a checkpoint made now would
// leave out, and (with the reason whyGone) what is gone and was left out before.
func (s *Store) List() (list []Checkpoint, skipped []Skip, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.locked(func() error {
		if list, err = s.list(refDir); err != nil {
			return err
		}
		list = append(list, s.onlyGit()...)
		root, err := s.openRoot()
		if err != nil { // The owner still needs the numbers.
			skipped = []Skip{{Path: anyChange, Why: strings.TrimSuffix(err.Error(), ".")}}
			return nil
		}
		defer root.Close()
		now, err := s.look(root, view{})
		if err == nil {
			skipped = append(now.skipped, s.unreadable(root, now)...)
			var limit *TooLarge
			if s.failed != nil && !errors.As(s.failed, &limit) { // The limit was just checked.
				err = fmt.Errorf("The last save failed. %w", s.failed)
			}
		}
		if s.off {
			err = errors.New("The server was started with --no-checkpoints.")
		}
		if err != nil { // The old checkpoints are still good.
			skipped = append(skipped, Skip{Path: anyChange, Why: strings.TrimSuffix(err.Error(), ".")})
		}
		var older []Skip
		for _, skip := range s.state.skipped { // Only a save looks into the .git folders, and holds back a file that grows.
			if path.Base(skip.Path) == ".git" || skip.Why == whyGrows {
				older = append(older, skip)
			}
		}
		skipped = join(skipped, slices.DeleteFunc(older, func(skip Skip) bool { return gone(root, skip.Path) }))
		for _, skip := range leftOut(s.left, list) {
			if _, saved := s.state.files[skip.Path]; !saved && !s.state.parents[skip.Path] && gone(root, skip.Path) {
				skipped = append(skipped, Skip{Path: skip.Path, Why: whyGone})
			}
		}
		if len(list) > 0 && list[0].NoRights {
			skipped = append(skipped, Skip{Path: "file rights and empty folders", Why: fmt.Sprintf("more than %d of them differ", maxNamedRights)})
		}
		return nil
	})
	return list, skipped, err
}

// anyChange stands in the list for all files, when nothing can be saved.
const anyChange = "any new change"

// unreadable names the files that the next save would fail to read, although
// their rights look good. An access list can do that.
func (s *Store) unreadable(root *os.Root, now *scan) []Skip {
	var skipped []Skip
	for _, name := range slices.Sorted(maps.Keys(now.files)) {
		e := now.files[name]
		if e.mode == modeLink || e.stat == s.state.files[name].stat {
			continue
		}
		f, err := rootfs.Open(root, name)
		if err == nil {
			_ = f.Close()
		} else if !errors.Is(err, fs.ErrNotExist) {
			skipped = append(skipped, Skip{Path: name, Why: whyUnread})
		}
	}
	return skipped
}

// leftOut is everything that the checkpoints or the list left did not hold.
func leftOut(left []Skip, list []Checkpoint) []Skip {
	lists := [][]Skip{left}
	for _, item := range list {
		lists = append(lists, item.Skipped)
	}
	return join(lists...)
}

// join keeps the first entry for each path.
func join(lists ...[]Skip) []Skip {
	seen, all := map[string]bool{}, []Skip{}
	for _, skip := range slices.Concat(lists...) {
		if !seen[skip.Path] {
			seen[skip.Path] = true
			all = append(all, skip)
		}
	}
	return all
}

func gone(root *os.Root, name string) bool {
	_, err := root.Lstat(filepath.FromSlash(name))
	return errors.Is(err, fs.ErrNotExist)
}

// list reads the descriptions of the checkpoints below a ref, newest first.
func (s *Store) list(below string) ([]Checkpoint, error) {
	raw, err := s.git.run(nil, "for-each-ref", "--sort=-refname", "--format=%(refname:lstrip=2)%00%(committerdate:unix)%00%(contents)%00", below)
	if err != nil {
		return nil, err
	}
	var list []Checkpoint
	fields := strings.Split(string(raw), "\x00")
	for ; len(fields) >= 3; fields = fields[3:] {
		id, _ := strconv.Atoi(strings.TrimSpace(fields[0]))
		unix, _ := strconv.ParseInt(fields[1], 10, 64)
		reason, facts, _ := strings.Cut(fields[2], "\n\n")
		item := Checkpoint{ID: id, Time: time.Unix(unix, 0), Reason: reason}
		_ = json.Unmarshal([]byte(facts), &item.about)
		if id == s.state.id {
			item.Last = s.last
		} else if len(list) > 0 && list[len(list)-1].ID == id+1 { // The one in between can be deleted.
			item.Last = list[len(list)-1].Before
		}
		list = append(list, item)
	}
	return list, nil
}
