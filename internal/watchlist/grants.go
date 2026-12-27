package watchlist

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
)

// Who set a setting that was removed, as far as the server can tell.
const (
	ByCommand = "command" // A command ran, or a program that one left behind, or a file tool wrote.
	ByIdle    = "idle"    // Nothing of Gemini ran.
	ByUnknown = "unknown" // No command ran, but the server cannot see programs that detached themselves.
	ByOff     = "off"     // The server did not run.
	ByRestore = "restore" // It came back with a checkpoint.
)

const (
	// maxRemoved is how many removed settings of commands stay in the list, and how
	// many others. A command must not push out a value that the owner still needs.
	maxRemoved  = 20
	maxGrant    = 4 << 10
	keepRemoved = 30 * 24 * time.Hour
	sameRemoval = 10 * time.Minute // A setting that comes back sooner is not written to the disk again.
)

// Grant is a dangerous setting in one file: one that the owner accepted, or one
// that the server removed.
type Grant struct {
	File   string    `json:"file"`
	Key    string    `json:"key"`
	Values []string  `json:"values"`
	When   time.Time `json:"when"`
	By     string    `json:"by,omitempty"`

	// Without its program, Git skips a filter and commits the text as it is, for
	// example with the password that the filter takes out. So the server sets
	// filter.X.required, and Git then stops with an error. Required is the old value.
	Strict   bool     `json:"strict,omitempty"`
	Required []string `json:"required,omitempty"`
}

// Grants is the file with the owner's decisions about one workspace. It is in the
// data folder, which is closed to commands. That, and not the question in the
// terminal, is what keeps a command from accepting its own setting.
type Grants struct {
	Accepted []Grant `json:"accepted"`
	Removed  []Grant `json:"removed"`
}

var errBroken = errors.New("the list of accepted Git settings is damaged")

// terminal is where the owner sees what must not go to Gemini. It is never the
// standard output, because the stdio mode talks to its client there.
var terminal io.Writer = os.Stderr

func grantsFile(workspace string) string {
	return config.WorkspaceData("watch", workspace) + ".git.json"
}

// ReadGrants returns the accepted and the removed settings of a workspace. The
// error is fs.ErrNotExist when the server has never looked at it.
func ReadGrants(workspace string) (*Grants, error) {
	return readGrants(grantsFile(pathid.Canonical(workspace)))
}

func readGrants(file string) (*Grants, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	g := &Grants{}
	if json.Unmarshal(raw, g) != nil {
		return nil, errBroken
	}
	g.tidy()
	return g, nil
}

// syncFile is counted in a test.
var syncFile = (*os.File).Sync

func writeGrants(file string, g *Grants) error {
	g.tidy()
	raw, err := json.MarshalIndent(g, "", " ")
	if err != nil {
		return err
	}
	temp := file + ".tmp"
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = syncFile(f) // The setting goes away next, so this has to be on the disk.
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp, file)
	}
	return err
}

// changeGrants reads, changes, and writes the file under its lock: the server and
// the terminal command both do this. Without a true from change nothing is written.
func changeGrants(file string, change func(*Grants) bool) (*Grants, error) {
	unlock, err := lockGrants(file)
	if err != nil {
		return nil, err
	}
	defer unlock()
	g, err := readGrants(file)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errBroken) {
		g, err = &Grants{}, nil
	}
	if err != nil || !change(g) {
		return g, err
	}
	return g, writeGrants(file, g)
}

func lockGrants(file string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	return lock(file + ".lock")
}

// tidy drops old entries, and the oldest ones over the limits.
func (g *Grants) tidy() {
	var commands, others int
	var kept []Grant
	for _, item := range slices.Backward(g.Removed) {
		count := &others
		if item.By == ByCommand {
			count = &commands
		}
		if *count++; *count <= maxRemoved && time.Since(item.When) < keepRemoved {
			kept = append(kept, item)
		}
	}
	slices.Reverse(kept)
	g.Removed = kept
}

func (a Grant) same(b Grant) bool {
	return a.File == b.File && a.Key == b.Key && slices.Equal(a.Values, b.Values)
}

// remember adds removed settings and reports whether that changed something.
func (g *Grants) remember(list []Grant) (changed bool) {
	for _, item := range list {
		if i := slices.IndexFunc(g.Removed, item.same); i >= 0 {
			old := g.Removed[i]
			another := slices.ContainsFunc(g.Removed[i+1:], func(a Grant) bool { return a.File == old.File && a.Key == old.Key })
			// What the owner has set himself stays his, also when a command repeats it.
			owner := old.By == ByCommand && item.By != ByCommand
			if owner || another || time.Since(old.When) > sameRemoval {
				if old.When = item.When; owner {
					old.By = item.By
				}
				g.Removed, changed = append(slices.Delete(g.Removed, i, i+1), old), true // The newest is the last.
			}
			continue
		}
		if item.Strict { // When the server has set "required" before, the old value is the one from then.
			for _, old := range g.Removed {
				if old.Strict && old.File == item.File && requiredKey(old.Key) == requiredKey(item.Key) {
					item.Required = old.Required
				}
			}
		}
		g.Removed, changed = append(g.Removed, item), true
	}
	return changed
}

// storable reports whether the file can hold the setting without a change.
func (a Grant) storable() bool {
	size, valid := len(a.File)+len(a.Key), utf8.ValidString(a.File) && utf8.ValidString(a.Key)
	for _, value := range slices.Concat(a.Values, a.Required) {
		size += len(value)
		valid = valid && utf8.ValidString(value)
	}
	return valid && size <= maxGrant
}

// load takes over the file when it changed, for example because the owner has just
// accepted something in a terminal.
func (w *Watch) load() error {
	file := grantsFile(w.workspace)
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if w.grantsInfo != nil && os.SameFile(info, w.grantsInfo) && info.ModTime().Equal(w.grantsInfo.ModTime()) {
		return nil
	}
	g, err := readGrants(file)
	if err != nil {
		return err
	}
	w.use(g)
	w.grantsInfo = info // From before the read: a later change shows at the next look.
	return nil
}

func (w *Watch) use(g *Grants) {
	w.accepted = map[string]map[string][]string{}
	for _, item := range g.Accepted {
		if w.accepted[item.File] == nil {
			w.accepted[item.File] = map[string][]string{}
		}
		w.accepted[item.File][item.Key] = item.Values
	}
}

// begin finds out what the owner has accepted. At the first start in a project
// there is no list yet, so the settings that are there count as accepted, and the
// text names them: nothing counts without a word. An older version of this server
// left only sums, and then only the settings that it knew count. A list that cannot
// be read is never taken for a first start, and neither is a missing one when
// commands may have run already: then nothing counts.
func (w *Watch) begin(start bool) (note string) {
	err := w.load()
	if err == nil {
		return ""
	}
	raw, sumsErr := os.ReadFile(w.file)
	sums := map[string]string{}
	missing := errors.Is(err, fs.ErrNotExist)
	upgrade := missing && sumsErr == nil && json.Unmarshal(raw, &sums) == nil
	first := missing && start && errors.Is(sumsErr, fs.ErrNotExist)
	var accept []Grant
	if first || upgrade {
		w.trusting = true // For this look: it follows every included file.
		now := w.look()
		w.trusting = false
		if now == nil {
			return "" // The folder is closed. The next look begins again.
		}
		for _, name := range slices.Sorted(maps.Keys(now.configs)) {
			config := now.configs[name]
			for _, key := range slices.Sorted(maps.Keys(config.risky)) {
				if values := config.risky[key]; first || knownBefore(sums, name, key, values, config.raw) {
					accept = append(accept, Grant{File: name, Key: key, Values: values, When: time.Now()})
				}
			}
		}
	}
	g, err := changeGrants(grantsFile(w.workspace), func(g *Grants) bool {
		g.Accepted = accept
		return true // Also an empty list: without a file, the next start would be a first one again.
	})
	if err != nil {
		g = &Grants{Accepted: accept}
		note = "The list of accepted Git settings cannot be written (" + reason(err) + "), so the next start of the server knows nothing about them."
	}
	w.use(g)
	if len(accept) > 0 {
		var names []string
		for _, item := range accept {
			names = append(names, item.File+" "+shortKey(item.Key))
		}
		return joinLines(note, "These Git settings of the project can start programs, and the server takes them as yours: "+nameList(names)+
			". To see their values: "+w.command("--show")+". If you do not know one, remove it with git config --unset-all.")
	}
	if !first && !upgrade {
		return joinLines(note, "The list of the Git settings that you accepted could not be read, so none counts as accepted.")
	}
	return note
}

// knownBefore compares a setting with the sums of an older version, which kept
// one of each setting, and for an included file one of the whole file.
func knownBefore(sums map[string]string, file, key string, values []string, raw []byte) bool {
	if sums[file+" "+key] == sum([]byte(strings.Join(values, "\x00"))) {
		return true
	}
	whole, ok := sums[file]
	return ok && (whole == sum(raw, []byte("false")) || whole == sum(raw, []byte("true")))
}

// remember stores what is about to be removed. What cannot be stored is shown in
// the terminal of the server first, because the owner may still need it.
func (w *Watch) remember(list []Grant) (stored bool) {
	lost := slices.DeleteFunc(slices.Clone(list), Grant.storable)
	kept := slices.DeleteFunc(slices.Clone(list), func(item Grant) bool { return !item.storable() })
	why := "it is too long or not text"
	if len(kept) > 0 {
		if _, err := changeGrants(grantsFile(w.workspace), func(g *Grants) bool { return g.remember(kept) }); err != nil {
			lost, why = list, reason(err)
		}
	}
	for _, item := range lost {
		values := make([]string, len(item.Values))
		for i, value := range item.Values {
			values[i] = strconv.QuoteToASCII(value) // The whole value: this is its last trace.
		}
		w.say(fmt.Sprintf("Removed a Git setting that could not be stored (%s): %s in %s was %s", why, printable(item.Key), printable(item.File), strings.Join(values, " and ")))
	}
	return len(lost) == 0
}

// note stores everything that enforce is about to remove from several files, so that
// 50 new clones do not write the list 50 times. The list is on the disk before the
// first setting goes away. What it cannot store is left to putBack.
func (w *Watch) note(now *state, by string) {
	var list []Grant
	files := 0
	for _, name := range slices.Sorted(maps.Keys(now.configs)) {
		config := now.configs[name]
		if keys := changedKeys(w.accepted[name], config.risky); len(keys) > 0 && config.raw != nil && !config.failed {
			list = append(list, w.entries(name, config, keys, by)...)
			files++
		}
	}
	if list = slices.DeleteFunc(list, func(item Grant) bool { return !item.storable() }); files > 1 && w.remember(list) {
		w.noted = list
	}
}

// forget ends the acceptance of settings that the owner has removed. It looks at
// the file again under the lock, because the terminal command accepts a setting
// first and writes it then. Call it only when nothing of Gemini runs.
func (w *Watch) forget(root *os.Root, now *state) {
	ended := func(item Grant, config gitConfig) bool {
		return config.raw != nil && !config.unread && !config.failed && len(config.risky[item.Key]) == 0
	}
	candidate := false
	for file, keys := range w.accepted {
		for key := range keys {
			if config, there := now.configs[file]; there && ended(Grant{Key: key}, config) {
				candidate = true
			}
		}
	}
	if !candidate {
		return
	}
	g, err := changeGrants(grantsFile(w.workspace), func(g *Grants) bool {
		before := len(g.Accepted)
		g.Accepted = slices.DeleteFunc(g.Accepted, func(item Grant) bool {
			config, there := now.configs[item.File]
			return there && ended(item, config) && ended(item, w.readConfig(root, item.File, config))
		})
		return len(g.Accepted) < before
	})
	if err == nil {
		w.use(g)
	}
}

// Accept stores exactly the settings in list, which the owner has seen, as his
// own, and sets them again. All of them are in one file. The lock covers both
// steps, and the list comes first, so a running server never sees a setting
// before it is accepted.
func Accept(workspace string, list []Grant) error {
	w := &Watch{workspace: pathid.Canonical(workspace)}
	file := grantsFile(w.workspace)
	unlock, err := lockGrants(file)
	if err != nil {
		return err
	}
	defer unlock()
	old, err := readGrants(file)
	if err != nil {
		return err
	}
	next := &Grants{Accepted: slices.Clone(old.Accepted), Removed: slices.Clone(old.Removed)}
	set := map[string][]string{}
	for _, item := range list {
		set[item.Key] = item.Values
		if item.Strict {
			set[requiredKey(item.Key)] = item.Required
		}
		// Older values of the same setting go too, or the owner is asked again about
		// something that he has just decided.
		next.Removed = slices.DeleteFunc(next.Removed, func(a Grant) bool {
			return a.File == item.File && a.Key == item.Key && !a.When.After(item.When)
		})
		next.Accepted = slices.DeleteFunc(next.Accepted, func(a Grant) bool { return a.File == item.File && a.Key == item.Key })
		next.Accepted = append(next.Accepted, Grant{File: item.File, Key: item.Key, Values: item.Values, When: time.Now()})
	}
	if err := writeGrants(file, next); err != nil {
		return err
	}
	if err := w.set(list[0].File, set); err != nil {
		if undo := writeGrants(file, old); undo != nil {
			return errors.Join(err, undo)
		}
		return err
	}
	return nil
}

// Explain says who set a removed setting.
func (a Grant) Explain() string {
	switch a.By {
	case ByIdle:
		return "Removed " + clock(a.When) + ", while no command of Gemini was running."
	case ByUnknown:
		return "Removed " + clock(a.When) + ". No command of Gemini was running, but on this computer the server cannot see programs that detached themselves from a command."
	case ByOff:
		return "Removed " + clock(a.When) + ", at a start of the server. It was set while the server did not run. After a crash of the server it can also be the work of a program that Gemini started."
	case ByRestore:
		return "Removed " + clock(a.When) + ", after a checkpoint with it was restored."
	}
	return "Removed " + clock(a.When) + ", while a command of Gemini was running, or after a file tool. Gemini or a program that it started probably set this. Accept it only if you wanted it."
}

func clock(when time.Time) string {
	when = when.Local()
	if now := time.Now(); now.YearDay() == when.YearDay() && now.Year() == when.Year() {
		return "today at " + when.Format("15:04")
	}
	return "on " + when.Format("2006-01-02 at 15:04")
}

// Command is what the owner types in a terminal to decide about a project.
func Command(workspace, flags string) string {
	return strings.TrimSpace("gemfingers git-settings "+flags) + " '" + strings.ReplaceAll(workspace, "'", `'\''`) + "'"
}

func (w *Watch) command(flags string) string { return Command(w.workspace, flags) }

// shortKey leaves out the middle of a key: it can hold a token, as in
// url.https://TOKEN@host.insteadOf, and a command chooses its text.
func shortKey(key string) string {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	if first == last {
		return printable(key)
	}
	return printable(key[:first] + ".*" + key[last:])
}

// ShortKey is the key without its middle, which can hold a secret.
func (a Grant) ShortKey() string { return shortKey(a.Key) }

// requiredKey is the switch that belongs to a program of a filter.
func requiredKey(key string) string { return key[:strings.LastIndex(key, ".")+1] + "required" }

func filterProgram(key string) bool {
	return strings.HasPrefix(key, "filter.") && (strings.HasSuffix(key, ".clean") || strings.HasSuffix(key, ".process"))
}

// reason is the last part of an error, without the names of temporary files: the
// same text is told only once.
func reason(err error) string {
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}
	return err.Error()
}

func joinLines(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
}
