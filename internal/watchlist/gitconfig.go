package watchlist

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/gitcmd"
	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
)

// lookConfigs reads the settings of all Git folders, and of the files in the
// workspace that accepted settings include. A file with settings that the owner
// accepted stays known when it is gone: it may come back.
func (w *Watch) lookConfigs(root *os.Root, last map[string]gitConfig) map[string]gitConfig {
	now := map[string]gitConfig{}
	for name, config := range last {
		if len(config.risky) > 0 {
			now[name] = w.readRaw(root, name, config)
		}
	}
	for _, name := range w.repos.configs() {
		if _, done := now[name]; !done && !missing(w.workspace, name) {
			now[name] = w.readRaw(root, name, last[name])
		}
	}
	w.checkAll(now, last)
	w.include(root, now, last)
	return now
}

// include adds the files that accepted settings include, also over several steps.
// Git reads them like the settings of the repository itself.
func (w *Watch) include(root *os.Root, now, last map[string]gitConfig) {
	files := slices.Sorted(maps.Keys(now))
	for i := 0; i < len(files) && len(files) < maxRepos+maxFiles; i++ {
		for key, values := range w.followed(files[i], now[files[i]]) {
			if !strings.HasPrefix(key, "include") {
				continue
			}
			for _, value := range values {
				for _, name := range w.place(path.Dir(files[i]), value) {
					if _, done := now[name]; !done {
						now[name] = w.readConfig(root, name, last[name])
						files = append(files, name)
					}
				}
			}
		}
	}
}

// followed returns the settings that may lead to more files: those that the owner
// has accepted. At a first start these are all that are there.
func (w *Watch) followed(file string, config gitConfig) map[string][]string {
	if w.trusting || w.accepted == nil {
		return config.risky
	}
	return w.accepted[file]
}

// checkAll reads the settings in new and changed files. Each one needs a run of
// Git, so with many repositories several run at the same time.
func (w *Watch) checkAll(now, last map[string]gitConfig) {
	var mu sync.Mutex
	var all sync.WaitGroup
	turn := make(chan struct{}, 8)
	for name, config := range maps.Clone(now) {
		if !config.differs(last[name]) {
			continue
		}
		all.Go(func() {
			turn <- struct{}{}
			checked := w.check(name, config)
			<-turn
			mu.Lock()
			defer mu.Unlock()
			now[name] = checked
		})
	}
	all.Wait()
}

// led returns the folders with hooks in the workspace that accepted settings lead
// to. A command cannot change the setting, but it can change what is there.
func (w *Watch) led(now *state) []string {
	var places []string
	for file, config := range now.configs {
		for _, value := range w.followed(file, config)["core.hookspath"] {
			for _, tree := range w.repos.trees { // It starts at the top of the worktree, and one Git folder can have several.
				places = append(places, w.place(tree, value)...)
			}
		}
	}
	slices.Sort(places)
	return slices.Compact(places)
}

// place returns the name in the workspace of a path from a setting, if it has one.
func (w *Watch) place(dir, value string) []string {
	if value == "" {
		return nil
	}
	if below, ok := strings.CutPrefix(value, "~/"); ok {
		home, _ := os.UserHomeDir()
		value = filepath.Join(home, below)
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(w.workspace, dir, value)
	}
	for _, full := range []string{value, pathid.Canonical(value)} {
		if rel, err := filepath.Rel(w.workspace, full); err == nil && filepath.IsLocal(rel) {
			return []string{filepath.ToSlash(rel)}
		}
	}
	return nil
}

// gitConfig is one settings file.
type gitConfig struct {
	raw    []byte // Nil when the file is missing or cannot be read.
	link   string // Where it leads, when it is a link.
	unread bool   // It is there, but it is too large, closed to us, or not a file.
	failed bool   // Git could not list the settings, so risky is from an older look.
	risky  map[string][]string
	older  bool // Made by oldFile.
}

// odd reports a file that was replaced so that we cannot see its settings.
func (c gitConfig) odd(last gitConfig) bool {
	return c.link != last.link || c.unread && !last.unread
}

func (w *Watch) readConfig(root *os.Root, name string, last gitConfig) gitConfig {
	now := w.readRaw(root, name, last)
	if now.differs(last) {
		now = w.check(name, now)
	}
	return now
}

// readRaw reads one file without a look at its settings. Without a file, or when
// Git cannot read it either, the old risky settings stay known, for the moment
// when the file comes back.
func (w *Watch) readRaw(root *os.Root, name string, last gitConfig) gitConfig {
	now := gitConfig{risky: last.risky}
	info, err := root.Lstat(filepath.FromSlash(name))
	if err != nil {
		now.link = last.link
		return now
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		now.link, _ = root.Readlink(filepath.FromSlash(name))
	}
	now.raw, err = rootfs.ReadFile(root, name, maxFile)
	now.unread = err != nil
	return now
}

// differs reports that Git has to read the settings again.
func (c gitConfig) differs(last gitConfig) bool {
	return c.raw != nil && (last.raw == nil || last.failed || !bytes.Equal(c.raw, last.raw))
}

func (w *Watch) check(name string, now gitConfig) gitConfig {
	set, err := w.riskySettings(name, now.raw)
	if now.failed = err != nil; !now.failed {
		now.risky = set
	}
	return now
}

// same reports that nobody has changed the file between two reads.
func (c gitConfig) same(other gitConfig) bool {
	return c.link == other.link && c.unread == other.unread && (c.raw == nil) == (other.raw == nil) && bytes.Equal(c.raw, other.raw)
}

func (w *Watch) riskySettings(name string, raw []byte) (map[string][]string, error) {
	hidden := map[string]bool{} // Many branches have the same remote.
	return w.settings(raw, func(key, value string) bool {
		address, ok := localAddress(key, value)
		if !ok {
			return risky(name, key, value)
		}
		if _, done := hidden[address]; !done {
			hidden[address] = len(hidden) >= maxAddresses || w.pushesUnseen(address)
		}
		return hidden[address]
	})
}

func (w *Watch) settings(raw []byte, wanted func(key, value string) bool) (map[string][]string, error) {
	out, err := w.git(raw, "config", "--no-includes", "--file", "-", "--null", "--list")
	if err != nil {
		return nil, err
	}
	set := map[string][]string{}
	for _, item := range strings.Split(string(out), "\x00") {
		if key, value, _ := strings.Cut(item, "\n"); wanted(key, value) {
			set[key] = append(set[key], value)
		}
	}
	return set, nil
}

// isAddress reports a setting that says where "git push" goes.
func isAddress(key string) bool {
	section, name := key[:max(0, strings.Index(key, "."))], key[strings.LastIndex(key, ".")+1:]
	return (section == "remote" || section == "branch") && slices.Contains([]string{"url", "pushurl", "remote", "pushremote", "pushdefault"}, name)
}

// localAddress returns the path when a setting leads "git push" to a repository
// on this computer. The name of a remote can be a path too.
func localAddress(key, value string) (string, bool) {
	if !isAddress(key) {
		return "", false
	}
	if address, ok := strings.CutPrefix(value, "file://"); ok {
		address, _ = url.PathUnescape(address)
		return address[max(0, strings.Index(address, "/")):], true
	}
	before, _, _ := strings.Cut(value, "/")
	return value, !strings.Contains(before, ":") // Not "https://..." or "host:path".
}

// pushesUnseen reports an address of a repository that the search does not find.
// Git runs the hooks there. A path can start in any worktree, so there it only
// counts when something is there: most of them are just the name of a remote.
func (w *Watch) pushesUnseen(address string) bool {
	if filepath.IsAbs(address) {
		return w.unseen(address) || w.unseen(address+".git") // Git tries both.
	}
	return slices.ContainsFunc(w.repos.trees, func(tree string) bool {
		return slices.ContainsFunc([]string{address, address + ".git"}, func(end string) bool {
			return !missing(w.workspace, tree+"/"+end) && w.unseen(w.workspace+"/"+tree+"/"+end)
		})
	})
}

// unseen reports a place where commands can write and where the search does not
// look: the package caches, the inside of a Git folder, and what a file leads to
// that is like .git but has another name.
func (w *Watch) unseen(full string) bool {
	real := pathid.Canonical(full)
	if pathid.Within(real, pathid.Canonical(config.Dir())) {
		return true
	}
	name, err := filepath.Rel(w.workspace, real)
	if err != nil || !filepath.IsLocal(name) {
		return false
	}
	if w.inGit(real) && !slices.Contains(w.repos.folders, filepath.ToSlash(name)) {
		return true
	}
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return false
	}
	defer root.Close()
	raw, _ := rootfs.ReadFile(root, filepath.ToSlash(name), maxFile)
	return filepath.Base(name) != ".git" && bytes.HasPrefix(raw, []byte("gitdir: "))
}

func (w *Watch) git(stdin []byte, args ...string) ([]byte, error) {
	program, err := gitcmd.Find(w.workspace, config.Dir())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := program.Command(ctx, args...)
	cmd.Stdin = bytes.NewReader(stdin)
	return cmd.Output()
}

// repaired returns the file without the dangerous values of keys. When that does
// not work, when the file is something else now, or when there are very many of them,
// it returns the whole old file.
// Raw is nil when the file should go away.
func (w *Watch) repaired(name string, now, last gitConfig, odd bool, keys []string) (gitConfig, error) {
	accepted := w.accepted[name]
	if len(keys) > maxEdits && now.raw != nil && !odd {
		if fixed, ok := w.oldFile(name, last, keys); ok {
			return fixed, nil
		}
	}
	if now.raw != nil && (!odd || last.raw == nil) {
		// The old value can be a harmless one, such as the address of a remote. When
		// it is not known, the harmless ones of now stay.
		source, risky := last.raw, last.risky
		if source == nil {
			source, risky = now.raw, now.risky
		}
		old, err := w.settings(source, func(key, _ string) bool { return slices.Contains(keys, key) })
		if err != nil {
			old = nil
		}
		set := map[string][]string{}
		for _, key := range keys {
			if set[key] = accepted[key]; len(set[key]) == 0 {
				set[key] = slices.DeleteFunc(old[key], func(value string) bool { return slices.Contains(risky[key], value) })
			}
			if filterProgram(key) && len(set[key]) == 0 {
				set[requiredKey(key)] = []string{"true"}
			}
		}
		fixed := gitConfig{}
		if fixed.raw, err = w.edit(now.raw, set); err == nil {
			fixed.risky, err = w.riskySettings(name, fixed.raw)
		}
		if err == nil && len(changedKeys(accepted, fixed.risky)) == 0 {
			return fixed, nil
		}
	}
	if last.raw == nil && now.link == "" {
		return last, errors.New("there is no older version of this file")
	}
	if len(changedKeys(accepted, last.risky)) > 0 {
		return last, errors.New("the older version of this file has such settings too")
	}
	return gitConfig{raw: last.raw, risky: last.risky}, nil
}

// oldFile is the file as it was before, for a new one with very many dangerous
// settings. As in repaired, "git add" must stop without the program of a filter.
func (w *Watch) oldFile(name string, last gitConfig, keys []string) (gitConfig, bool) {
	accepted, strict := w.accepted[name], map[string][]string{}
	for _, key := range keys {
		if filterProgram(key) && len(accepted[key]) == 0 {
			strict[requiredKey(key)] = []string{"true"}
		}
	}
	if last.raw == nil {
		return gitConfig{}, false
	}
	// In one text: with Git, each filter is a write of the whole file. The last value counts.
	wanted := func(key, _ string) bool { return strict[key] != nil }
	on := func(values []string) bool { return len(values) > 0 && values[len(values)-1] == "true" }
	before, _ := w.settings(last.raw, wanted)
	raw := slices.Clone(last.raw)
	for _, key := range slices.Sorted(maps.Keys(strict)) {
		if on(before[key]) {
			continue
		}
		filter := strings.TrimSuffix(strings.TrimPrefix(key, "filter."), ".required")
		raw = fmt.Appendf(raw, "\n[filter \"%s\"]\n\trequired = true\n", strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(filter))
	}
	now, err := w.settings(raw, wanted)
	for key := range strict {
		if err != nil || !on(now[key]) {
			return gitConfig{}, false
		}
	}
	set, err := w.riskySettings(name, raw)
	return gitConfig{raw: raw, risky: set, older: true}, err == nil && len(changedKeys(accepted, set)) == 0
}

// edit gives each key exactly the values in set. Git changes a copy in the
// server's data folder, where no command can write.
func (w *Watch) edit(raw []byte, set map[string][]string) ([]byte, error) {
	present, err := w.settings(raw, func(key, _ string) bool { _, wanted := set[key]; return wanted })
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(config.Dir(), "watch-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "config")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(set)) {
		if slices.Equal(present[key], set[key]) {
			continue
		}
		if len(present[key]) > 0 {
			if _, err := w.git(nil, "config", "--file", file, "--unset-all", key); err != nil {
				return nil, err
			}
		}
		for _, value := range set[key] {
			if _, err := w.git(nil, "config", "--file", file, "--add", key, value); err != nil {
				return nil, err
			}
		}
	}
	return os.ReadFile(file)
}

// set writes accepted settings into one file, for the terminal command.
func (w *Watch) set(name string, set map[string][]string) error {
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	for try := 1; ; try++ {
		now := w.readRaw(root, name, gitConfig{})
		if now.raw == nil {
			return fmt.Errorf("%s in this project cannot be read", printable(name))
		}
		fixed, err := w.edit(now.raw, set)
		if err != nil {
			return err
		}
		if _, err = w.put(root, name, now, fixed, false); err != errBusy || try == gentleTries {
			return err
		}
		time.Sleep(quietTime)
	}
}

// riskyNames are the settings that hold a program, or that lead to more
// settings. The middle part of the full name (a filter or a branch) is left out.
var riskyNames = map[string][]string{
	"core": {"hookspath", "fsmonitor", "sshcommand", "editor", "pager", "askpass", "gitproxy",
		"alternaterefscommand"},
	"alias": nil, "include": nil, "includeif": nil, "hook": nil, "pager": nil, "protocol": nil, // Nil: all of them.
	"credential":  {"helper"},
	"filter":      {"clean", "smudge", "process"},
	"diff":        {"command", "textconv", "external"},
	"merge":       {"driver"},
	"mergetool":   {"cmd", "path"},
	"difftool":    {"cmd", "path"},
	"browser":     {"cmd", "path"},
	"man":         {"cmd", "path"},
	"guitool":     {"cmd"},
	"gpg":         {"program", "defaultkeycommand"},
	"url":         {"insteadof", "pushinsteadof"},
	"remote":      {"uploadpack", "receivepack", "vcs"},
	"sequence":    {"editor"},
	"interactive": {"difffilter"},
	"trailer":     {"command", "cmd"},
	"tar":         {"command"},
	"init":        {"templatedir"},
	"gc":          {"recentobjectshook"},
	"lfs":         {"path", "clean", "smudge"},
	"sendemail":   {"smtpserver", "tocmd", "cccmd", "headercmd", "sendmailcmd"},
	"instaweb":    {"httpd", "browser", "modulepath"},
	"svn":         {"authorsprog"},
	"imap":        {"tunnel"},
}

// mayBeRisky is a quick look for the name of a dangerous setting. It can be
// too careful, but it cannot miss one.
func mayBeRisky(raw []byte) bool {
	text := strings.ToLower(string(raw))
	for section, names := range riskyNames {
		if names == nil {
			names = []string{section}
		}
		if slices.ContainsFunc(names, func(name string) bool { return strings.Contains(text, name) }) {
			return true
		}
	}
	return strings.Contains(text, "worktree") || strings.Contains(text, "update")
}

// risky takes a full name as "git config --list" prints it.
func risky(file, key, value string) bool {
	section, rest, _ := strings.Cut(key, ".")
	name := rest[strings.LastIndex(rest, ".")+1:]
	switch {
	case key == "core.worktree": // Submodules need it, but it must not lead Git out of the project.
		return !filepath.IsLocal(path.Join(path.Dir(file), value)) || path.IsAbs(value)
	case key == "core.fsmonitor" || section == "pager":
		return value != "true" && value != "false" // These two are switches, not programs.
	case section == "submodule" && name == "update":
		return strings.HasPrefix(value, "!")
	}
	names, watched := riskyNames[section]
	return watched && (names == nil || slices.Contains(names, name))
}
