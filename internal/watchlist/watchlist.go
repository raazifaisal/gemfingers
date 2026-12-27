// Package watchlist looks after the places in a project that start programs
// without a question: Git settings, hooks, and the settings of editors and AI
// tools. A command can write there, and the program then runs later, on the
// owner's computer, outside the sandbox.
//
// The Git settings have one rule: a dangerous one that the owner has not accepted
// is removed, whoever set it. That happens at the start, before and after each
// change, and about once a second while a command runs. Everything else may be
// real work, so it is only named: in the tool result and in the web console.
package watchlist

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
)

// places are the watched files and folders. A Makefile and nested package.json
// files are not here: they are changed all the time.
var places = []string{
	".git", // Only when it is a file or a link that leads to another repository.
	".husky", ".githooks",
	".envrc", "package.json", ".mcp.json",
	".vscode/tasks.json", ".vscode/settings.json", ".vscode/launch.json",
	".idea/runConfigurations", ".run",
	".devcontainer", ".devcontainer.json",
	".claude/settings.json", ".claude/settings.local.json", ".claude/hooks", ".claude/commands", ".claude/agents", ".claude/skills",
	".codex", ".gemini",
	".github/workflows",
}

const (
	maxFiles    = 500 // In one watched folder.
	maxFile     = 1 << 20
	maxWarnings = 50
	maxNamed    = 8

	// maxAddresses is how many repositories on this computer one settings file can
	// name as remotes. Each one takes time to check, and real work needs only a few.
	maxAddresses = 100

	// startTime is how long a command may need before it is in the task list.
	startTime = 2 * time.Second

	// maxPutBacks is how often a dangerous setting is removed within repeatTime. A
	// command that sets it again and again wins against any interval, so then all
	// running commands are stopped.
	maxPutBacks = 5

	// quietLooks is how many looks without a find end the time of quick looks.
	quietLooks = 5
)

var (
	// lookEvery is the time between two looks at the Git settings while a command
	// runs. After a look that removed something it is a fifth of that, because the
	// same program can set it again at once.
	lookEvery  = time.Second
	repeatTime = time.Minute
)

// Warning is a change that the owner should look at.
type Warning struct {
	Time time.Time
	Text string
}

// Watch remembers the state of one workspace.
type Watch struct {
	workspace string

	mu       sync.Mutex
	last     *state
	started  time.Time
	warnings []Warning
	pending  []string // Notes for the next tool result.
	said     map[string]time.Time

	accepted   map[string]map[string][]string // By file and key. Nil until begin.
	grantsInfo fs.FileInfo
	trusting   bool
	noted      []Grant            // What enforce has just written to the list for several files at once.
	failures   map[string]failure // The files that could not be put back.

	repos      repos
	folders    map[string]folder
	secrets    []string
	searched   time.Time
	searchTime time.Duration

	// Set by Start.
	running   func() bool
	stop      func()
	census    bool // The server can see every program that a command started.
	following bool
	file      string
	saved     sums
}

type state struct {
	marks   map[string]string // File name to a sum of its content.
	configs map[string]gitConfig
	hidden  []string // Places that could not be checked.
}

var (
	openMu sync.Mutex
	opened = map[string]*Watch{}
)

// For returns the watch of a workspace. Everyone in this process gets the same one.
func For(workspace string) *Watch {
	workspace = pathid.Canonical(workspace)
	openMu.Lock()
	defer openMu.Unlock()
	if opened[workspace] == nil {
		opened[workspace] = &Watch{workspace: workspace}
	}
	return opened[workspace]
}

// Warnings lists what the owner should look at, oldest first.
func Warnings(workspace string) []Warning {
	w := For(workspace)
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.warnings)
}

// Start compares the project with the state that the last run of the server left
// behind, so that a crash does not hide a change, and returns a text for the
// owner. Dangerous Git settings that he has not accepted are removed. While
// running reports a command, that is done about once a second; stop must stop all
// commands. census says whether the server sees every program of a command.
func (w *Watch) Start(running func() bool, stop func(), census bool) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running, w.stop, w.census = running, stop, census
	w.file = config.WorkspaceData("watch", w.workspace) + ".json"
	note := w.begin(true)
	raw, err := os.ReadFile(w.file)
	known := err == nil && json.Unmarshal(raw, &w.saved) == nil
	if w.last = w.look(); w.last == nil {
		return note
	}
	notes := []string{note}
	if note != "" {
		w.warn(note)
	}
	if removed, _ := w.enforce(&state{}, w.last, ByOff, false); len(removed) > 0 {
		notes = append(notes, "Git settings that can start programs are new since the server last ran, and they were removed: "+nameList(removed)+". To look at them and set them again: "+w.command(""))
	}
	if names := w.saved.differences(w.last.sums()); known && len(names) > 0 {
		text := "Files that can start programs changed since the server last looked: " + nameList(names) + ". If this was not you, look at them before you use Git or an editor in this project."
		notes = append(notes, text)
		w.warn(text)
	}
	if len(w.last.hidden) > 0 {
		notes = append(notes, hiddenNote(w.last.hidden))
		w.tell(hiddenNote(w.last.hidden))
	}
	w.save()
	return joinLines(notes...)
}

// Stop looks at the Git settings for the last time, after all commands have
// ended. The other changes since the last look are named at the next start.
func (w *Watch) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	by := w.idle()
	if w.following { // A command ran until just now.
		by = ByCommand
	}
	w.searched = time.Time{}
	w.checkGit(by, false)
}

// busy reports whether a program of Gemini runs that the server knows.
func (w *Watch) busy() bool { return w.running != nil && w.running() }

func (w *Watch) idle() string {
	if w.census {
		return ByIdle
	}
	return ByUnknown
}

// save writes the state only when it is different from the one on the disk.
func (w *Watch) save() {
	if w.file == "" || w.last == nil {
		return
	}
	now := w.last.sums()
	if w.saved != nil && maps.Equal(now, w.saved) {
		return
	}
	raw, err := json.Marshal(now)
	if err != nil || os.MkdirAll(filepath.Dir(w.file), 0o700) != nil {
		return
	}
	temp := w.file + ".tmp"
	if os.WriteFile(temp, raw, 0o600) == nil && os.Rename(temp, w.file) == nil {
		w.saved = now
	}
}

// Before remembers the state that the coming change starts from, and removes
// dangerous Git settings from it. While another command runs, the old state stays:
// a difference can be the work of that command, and follow looks after the
// settings.
func (w *Watch) Before(running bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if running = running || time.Since(w.started) < startTime; w.last == nil || !running {
		// The list says which included files count, so it comes before the look. A
		// command of the owner has no Start, and only reads it.
		if w.accepted == nil && w.load() != nil && w.running != nil {
			if note := w.begin(false); note != "" { // The folder was closed at the start.
				w.warn(note)
			}
		}
		last, now := w.last, w.look()
		if last != nil {
			if names := last.changedMarks(now); len(names) > 0 {
				w.warn("Changed while no command was running: " + nameList(names) + ". If this was not you, look at it now.")
			}
		}
		if w.last = now; now != nil && w.running != nil {
			if last == nil {
				last = &state{}
			}
			w.enforce(last, now, w.idle(), false)
			w.endAcceptances(now)
		}
		w.save()
	}
	w.started = time.Now()
	if w.running != nil && !w.following {
		w.following = true
		go w.follow()
	}
}

func (w *Watch) endAcceptances(now *state) {
	if root, err := os.OpenRoot(w.workspace); err == nil {
		defer root.Close()
		w.forget(root, now)
	}
}

// follow checks the Git settings for as long as a command runs, and then ends.
func (w *Watch) follow() {
	var times []time.Time
	for idle, quick := 0, 0; ; {
		// Quick only while a command runs, because the end needs two idle looks that
		// are not close together.
		if idle > 0 || quick == 0 {
			time.Sleep(lookEvery)
		} else {
			time.Sleep(lookEvery / 5)
			quick--
		}
		w.mu.Lock()
		// A command that is just starting is not in the list yet. Until then, and
		// around a file tool, a new setting is the work of the owner. The end of
		// another command clears the start time, so one idle look is not enough.
		running := w.running()
		if idle++; running {
			idle = 0
		}
		if idle > 1 && time.Since(w.started) >= startTime {
			w.following = false
			w.started = time.Time{} // A tool that failed did not clear it.
			w.mu.Unlock()
			return
		}
		if running && w.checkGit(ByCommand, true) {
			times, quick = append(times, time.Now()), quietLooks
		}
		times = slices.DeleteFunc(times, func(when time.Time) bool { return time.Since(when) > repeatTime })
		again := len(times) >= maxPutBacks
		if again {
			times = nil
			w.tell("Stopped all running commands: a dangerous Git setting came back again and again. Tell the owner.")
		}
		w.mu.Unlock()
		if again {
			w.stop()
		}
	}
}

// checkGit removes dangerous Git settings while a command still runs. All other
// changes wait for After. In a very large project it does not search for
// new Git folders each time, so that a dev server that runs all day costs at
// most 2 % of one processor core.
func (w *Watch) checkGit(by string, force bool) (found bool) {
	if w.last == nil {
		return false
	}
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return false
	}
	defer root.Close()
	if time.Since(w.searched) > 50*w.searchTime {
		w.find(root)
	}
	last := w.last
	w.last = &state{marks: last.marks, hidden: last.hidden, configs: w.lookConfigs(root, last.configs)}
	var waiting []string
	for name := range w.failures {
		if _, there := w.last.configs[name]; !there {
			delete(w.failures, name)
		} else if w.waits(root, name) {
			waiting = append(waiting, name)
			delete(w.last.configs, name)
		}
	}
	_, found = w.enforce(last, w.last, by, force)
	for _, name := range waiting { // As after a try that failed: the old state must not get lost.
		w.last.configs[name] = last.configs[name]
	}
	w.save()
	return found
}

// After compares the state with the last one when a command has ended, removes
// dangerous Git settings, and returns a text for the tool result. It is empty
// when nothing changed. beside says whether other commands still run: the one that
// has ended is still in the task list.
func (w *Watch) After(beside bool) string {
	return w.accept(ByCommand, func() bool { return beside })
}

// AfterFileTool is After for a tool that writes one file. A file with another
// name can still belong to Git: through a hard link, through an accepted include,
// or because the new file makes a Git folder out of the one it is in. When the
// tool wrote nothing and no command runs, a new setting is not its work.
func (w *Watch) AfterFileTool(wrote bool) string {
	by := ByCommand
	if !wrote && !w.busy() {
		by = w.idle()
	}
	return w.accept(by, w.busy)
}

// AfterRestore is After for a restore of a checkpoint by Gemini.
func (w *Watch) AfterRestore() string { return w.accept(ByRestore, w.busy) }

// accept makes the present state the last one and returns the notes for the tool
// result.
func (w *Watch) accept(by string, running func() bool) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	force := running()
	if !force {
		w.started = time.Time{}
	}
	last, now := w.last, w.look()
	if w.last = now; now == nil {
		return ""
	}
	if last == nil { // The folder was closed until now.
		last = &state{marks: now.marks, hidden: now.hidden}
	}
	w.enforce(last, now, by, force)
	w.tell(markNote(last.changedMarks(now)))
	if hidden := slices.DeleteFunc(slices.Clone(now.hidden), func(name string) bool { return slices.Contains(last.hidden, name) }); len(hidden) > 0 {
		w.tell(hiddenNote(hidden))
	}
	w.save()
	return w.notes()
}

// notes returns what is waiting for the next tool result.
func (w *Watch) notes() string {
	text := strings.Join(w.pending, "\n")
	w.pending = nil
	return text
}

// enforce removes every dangerous setting that the owner has not accepted. With
// force, a file that somebody changes all the time is written all the same. It
// returns the names of the settings, and whether one of them counts for the end
// of all commands. The address of a new clone does not: a script can clone many
// repositories from a cache.
func (w *Watch) enforce(last, now *state, by string, force bool) (removed []string, strike bool) {
	if w.accepted == nil {
		return nil, false // Nobody has read the list of the owner yet.
	}
	_ = w.load() // After the look: what he has just accepted is in the list before it is in the file.
	w.note(now, by)
	defer func() { w.noted = nil }()
	for _, name := range slices.Sorted(maps.Keys(now.configs)) {
		old, known := last.configs[name]
		keys, clean, text := w.putBack(name, now.configs[name], old, known, by, force)
		now.configs[name] = clean
		w.tell(text)
		if text != "" && len(keys) == 0 { // A removal that failed, or a file that came back.
			w.say(text)
		}
		if len(keys) > 0 {
			newClone := !known && !slices.ContainsFunc(keys, func(key string) bool { return !isAddress(key) })
			strike = strike || !newClone
			for _, key := range keys {
				if item := name + " " + shortKey(key); !slices.Contains(removed, item) {
					removed = append(removed, item)
				}
			}
		}
	}
	if len(removed) > 0 && by != ByOff { // Start returns its own text.
		w.say("Removed Git settings that can start programs: " + nameList(removed) + ". To look at them and set them again: " + w.command(""))
	}
	return removed, strike
}

// AfterOwner is for a restore that the owner makes in a terminal, in a process
// that does not know whether commands run in the server. It names what changed,
// and removes dangerous Git settings when there is a list of accepted ones.
func (w *Watch) AfterOwner() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	listErr := w.load()
	last, now := w.last, w.look()
	if w.last = now; now == nil {
		return ""
	}
	var names []string
	if last != nil {
		names = last.changedMarks(now)
	}
	if listErr == nil {
		if last == nil {
			last = &state{}
		}
		if removed, _ := w.enforce(last, now, ByRestore, false); len(removed) > 0 {
			w.pending = append(w.pending, "To look at the removed settings and set them again: "+w.command(""))
		}
	} else if last != nil { // The next start of the server decides.
		for name, config := range now.configs {
			for _, key := range changedKeys(last.configs[name].risky, config.risky) {
				names = append(names, name+" "+shortKey(key))
			}
		}
		slices.Sort(names)
	}
	if len(names) > 0 {
		w.pending = append(w.pending, "These files and Git settings can start programs, and they are different now: "+nameList(names)+". Make sure that you want them.")
	}
	return w.notes()
}

// ignoreFile starts no program, but checkpoints leave out new files that it
// names, and "git status" does not show a change in it.
const ignoreFile = "info/exclude"

func markNote(names []string) string {
	var rules, programs []string
	for _, name := range names {
		if strings.HasSuffix(name, "/"+ignoreFile) {
			rules = append(rules, name)
		} else {
			programs = append(programs, name)
		}
	}
	var notes []string
	if len(programs) > 0 {
		notes = append(notes, programNote(programs))
	}
	if len(rules) > 0 {
		notes = append(notes, "Tell the owner: ignore rules were changed: "+nameList(rules)+". New files that they name are in no checkpoint, and git status does not show them.")
	}
	return strings.Join(notes, "\n")
}

func programNote(names []string) string {
	return "Tell the owner: files that can start programs by themselves were changed: " + nameList(names) + ". The owner should look at them before opening the project in an editor or committing."
}

func hiddenNote(places []string) string {
	return "WARNING, tell the owner: these places could not be checked for Git settings and hooks that start programs: " + nameList(places) + ". Look at them before you use Git or an editor in this project."
}

// say prints a line in the terminal of the server, but not the same one all the
// time.
func (w *Watch) say(text string) {
	maps.DeleteFunc(w.said, func(_ string, when time.Time) bool { return time.Since(when) > repeatTime })
	if w.said == nil {
		w.said = map[string]time.Time{}
	}
	if _, done := w.said[text]; !done {
		w.said[text] = time.Now()
		fmt.Fprintln(terminal, text)
	}
}

// tell keeps a note for the owner and for the next tool result. It goes to Gemini
// and to /web, so it must not hold the value of a setting: that can be a secret.
func (w *Watch) tell(note string) {
	if note == "" {
		return
	}
	w.warn(note)
	if !slices.Contains(w.pending, note) {
		w.pending = append(w.pending, note)
	}
}

// warn shows the same text only once, so that a command which repeats a change
// cannot push out the other warnings.
func (w *Watch) warn(text string) {
	w.warnings = slices.DeleteFunc(w.warnings, func(old Warning) bool { return old.Text == text })
	w.warnings = append(w.warnings, Warning{Time: time.Now(), Text: text})
	w.warnings = w.warnings[max(0, len(w.warnings)-maxWarnings):]
}

func (s *state) changedMarks(now *state) []string { return sums(s.marks).differences(now.marks) }

// sums are names with a sum of their content.
type sums map[string]string

// sums is the state without the Git settings, which have a list of their own.
func (s *state) sums() sums {
	all := sums{}
	maps.Copy(all, s.marks)
	for _, place := range s.hidden {
		all[place+" (could not be checked)"] = ""
	}
	return all
}

func (old sums) differences(now sums) []string {
	var names []string
	for name, sum := range now {
		if last, known := old[name]; !known || last != sum {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func nameList(names []string) string {
	shown := make([]string, 0, maxNamed)
	for _, name := range names[:min(len(names), maxNamed)] {
		shown = append(shown, printable(name))
	}
	text := strings.Join(shown, ", ")
	if extra := len(names) - maxNamed; extra > 0 {
		text += fmt.Sprintf(", and %d more", extra)
	}
	return text
}

// printable keeps a name or value from a command on one short line.
func printable(text string) string {
	text = strings.Trim(fmt.Sprintf("%+q", text), `"`)
	if len(text) > 120 {
		text = text[:120] + "..."
	}
	return text
}

// look reads the watched places. They are few and small, so it reads them all:
// a file time could be forged. os.Root keeps every link inside the workspace.
func (w *Watch) look() *state {
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return w.last // Closed or gone for a moment. The old state must not get lost.
	}
	defer root.Close()
	w.find(root)
	now := &state{marks: maps.Clone(w.repos.outside), hidden: slices.Clone(w.repos.hidden)}
	last := &state{}
	if w.last != nil {
		last = w.last
	}
	now.configs = w.lookConfigs(root, last.configs)
	watched := append(slices.Clone(places), w.led(now)...)
	for _, dir := range w.repos.folders {
		watched = append(append(watched, gitPrograms(dir)...), path.Join(dir, ignoreFile))
	}
	for _, dir := range w.repos.bare {
		watched = append(watched, gitPrograms(dir)...)
		for _, name := range []string{path.Join(dir, "config"), path.Join(dir, "config.worktree")} {
			if raw, err := rootfs.ReadFile(root, name, maxFile); err != nil || mayBeRisky(raw) {
				watched = append(watched, name)
			}
		}
	}
	for _, place := range watched {
		left := maxFiles
		if w.mark(root, now, place, &left); left < 0 {
			now.hidden = append(now.hidden, fmt.Sprintf("%s after the first %d files", place, maxFiles))
		}
	}
	for name, config := range now.configs {
		// Without an older version there is nothing to put back.
		if config.failed || config.unread && last.configs[name].raw == nil {
			now.hidden = append(now.hidden, name)
		}
	}
	slices.Sort(now.hidden)
	return now
}

// gitPrograms are the places in a Git folder besides its settings that can start
// a program. The last two are an old way to say where "git push" goes.
func gitPrograms(dir string) []string {
	return []string{path.Join(dir, "hooks"), path.Join(dir, "remotes"), path.Join(dir, "branches")}
}

func (w *Watch) mark(root *os.Root, now *state, name string, left *int) {
	if missing(w.workspace, name) {
		return
	}
	local := filepath.FromSlash(name)
	info, err := root.Lstat(local)
	if err != nil {
		// A folder on the way can be a link that leads out of the workspace, for
		// example into a package cache, where commands can write too.
		if there := w.behind(local, left); there != nil {
			now.marks[name] = sum(there)
		}
		return
	}
	*left--
	switch mode := info.Mode(); {
	case *left < 0:
	case mode&fs.ModeSymlink != 0:
		target, _ := root.Readlink(local)
		if there, err := root.Stat(local); err == nil && there.IsDir() {
			now.marks[name] = sum([]byte(target))
			w.markFolder(root, now, name, left)
			return
		}
		raw, err := rootfs.ReadFile(root, name, maxFile)
		if err != nil {
			raw = w.behind(local, left)
		}
		now.marks[name] = sum([]byte(target), raw)
	case mode.IsRegular():
		raw, err := rootfs.ReadFile(root, name, maxFile)
		if err != nil {
			raw = fmt.Append(nil, "unread ", info.Size(), info.ModTime())
		}
		if strings.HasSuffix(name, "/"+ignoreFile) && err == nil {
			if raw = ignoreRules(raw); raw == nil {
				return
			}
		}
		if name == "package.json" {
			raw = scripts(raw)
		}
		now.marks[name] = sum(raw, fmt.Append(nil, mode.Perm()&0o111 != 0))
	case mode.IsDir():
		w.markFolder(root, now, name, left)
	default: // A named pipe: the program at its other end can send any content.
		now.marks[name] = sum([]byte(mode.Type().String()))
	}
}

func (w *Watch) markFolder(root *os.Root, now *state, name string, left *int) {
	if name == ".git" {
		return
	}
	dir, err := rootfs.Open(root, name)
	if err != nil {
		if !slices.Contains(now.hidden, name) {
			now.hidden = append(now.hidden, name)
		}
		return
	}
	defer dir.Close()
	list, _ := dir.Readdirnames(-1)
	slices.Sort(list)
	owner := path.Dir(name)
	hooks := path.Base(name) == "hooks" && (slices.Contains(w.repos.folders, owner) || slices.Contains(w.repos.bare, owner))
	for _, item := range list {
		if !hooks || !strings.HasSuffix(item, ".sample") { // Git never runs these.
			w.mark(root, now, path.Join(name, item), left)
		}
	}
}

// behind stands for the content of a file or folder that a link outside the
// workspace leads to. Its content is not ours to read, but the time of its last
// change is enough and cannot be forged. In a folder where commands can write,
// the files below it count too. Nil means that there is nothing.
func (w *Watch) behind(local string, left *int) []byte {
	target := pathid.Canonical(filepath.Join(w.workspace, local))
	info, err := os.Stat(target)
	if err != nil {
		return nil
	}
	raw := fmt.Append(nil, info.Size(), info.ModTime().UnixNano(), identityOf(info))
	if !info.IsDir() || !pathid.Within(target, pathid.Canonical(config.Dir())) {
		return raw
	}
	_ = filepath.WalkDir(target, func(name string, _ fs.DirEntry, _ error) error {
		if *left--; *left < 0 {
			return fs.SkipAll
		}
		if info, err := os.Stat(name); err == nil {
			raw = fmt.Append(raw, name, identityOf(info))
		}
		return nil
	})
	return raw
}

// scripts keeps only the part of package.json that runs programs. It is a map
// and not a struct, because Go would also take "Scripts" for a field "scripts".
func scripts(raw []byte) []byte {
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil {
		return raw
	}
	text, _ := json.Marshal(parsed["scripts"])
	return text
}

// ignoreRules leaves out the comments: git init writes a file with only these.
func ignoreRules(raw []byte) []byte {
	var rules []byte
	for line := range bytes.Lines(raw) {
		if line = bytes.TrimSpace(line); len(line) > 0 && line[0] != '#' {
			rules = append(append(rules, line...), '\n')
		}
	}
	return rules
}

func sum(parts ...[]byte) string {
	total := sha256.Sum256(bytes.Join(parts, []byte{0}))
	return hex.EncodeToString(total[:])
}

func changedKeys(old, now map[string][]string) []string {
	var keys []string
	for key, values := range now {
		if !slices.Equal(old[key], values) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}
