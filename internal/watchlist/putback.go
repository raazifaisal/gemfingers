package watchlist

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"
)

const (
	// While a command runs, a removal must not fail because the file changes all the
	// time: the last of forcedTries writes in any case. While nothing of Gemini runs,
	// only the owner can be at work in the file. Then the server waits for quietTime
	// after each try, and after gentleTries it leaves the file alone until the next
	// tool call.
	forcedTries = 3
	gentleTries = 4
	quietTime   = 250 * time.Millisecond

	// staleLock is longer than Git ever holds the lock on a settings file.
	staleLock = 500 * time.Millisecond

	// maxEdits is how many settings are taken out of a file one by one. Git writes the
	// whole file for each of them, so above this the older file comes back.
	maxEdits = 20

	// longestPause is the longest time between two tries for the same file while a
	// command runs. Each try can write a copy of the file. The end of the command
	// does not wait for it.
	longestPause = time.Minute
)

// restTime is how long nobody has written a settings file when a script of the
// owner seems to be done with it. "git config" takes about 10 ms.
var restTime = 100 * time.Millisecond

// errBusy means that somebody else changes the file at the same time.
var errBusy = errors.New("the file changes all the time")

// errFolder means that a folder stands in the place of the file. No file can replace
// it, and the server deletes no folder.
var errFolder = errors.New("a folder is in its place")

// failure is a file that could not be put back.
type failure struct {
	file  identity // The file right after the try, because a try can change its rights.
	pause time.Duration
	next  time.Time
}

// failed makes the pause before the next try longer.
func (w *Watch) failed(root *os.Root, name string) {
	f := w.failures[name]
	f.pause = min(max(2*f.pause, 2*lookEvery), longestPause)
	f.file, f.next = identityAt(root, name), time.Now().Add(f.pause)
	if w.failures == nil {
		w.failures = map[string]failure{}
	}
	w.failures[name] = f
}

// waits reports whether it is too early to try this file again. A file that changed
// does not wait.
func (w *Watch) waits(root *os.Root, name string) bool {
	f, ok := w.failures[name]
	return ok && time.Now().Before(f.next) && f.file == identityAt(root, name)
}

func identityAt(root *os.Root, name string) identity {
	info, err := root.Lstat(filepath.FromSlash(name))
	if err != nil {
		return identity{}
	}
	return identityOf(info)
}

// putBack removes the settings in one file that can start programs and that the
// owner has not accepted, and keeps the rest. It returns the keys, the entry for
// the new state, and a text when it did something. When it fails, the old entry
// stays, so that the harmless old values are not lost.
func (w *Watch) putBack(name string, current, last gitConfig, known bool, by string, force bool) (removed []string, clean gitConfig, text string) {
	root, err := os.OpenRoot(w.workspace)
	if err != nil {
		return nil, last, ""
	}
	defer root.Close()
	tries := gentleTries
	if force {
		tries = forcedTries
	}
	if !force && len(changedKeys(w.accepted[name], current.risky)) > 0 && rest(root, filepath.FromSlash(name)) {
		current = w.readConfig(root, name, current)
	}
	stored := true
	var gone []string // What an earlier try removed before it found one more setting.
	for try := 1; ; try++ {
		odd := known && current.odd(last)
		keys := changedKeys(w.accepted[name], current.risky)
		if len(keys) > 0 {
			// The owner may have accepted it just now. The list is written first, so
			// after this it is known.
			_ = w.load()
			keys = changedKeys(w.accepted[name], current.risky)
		}
		if current.failed { // The list of places that could not be checked names it.
			return nil, last, ""
		}
		if len(keys) == 0 && !odd || current.raw == nil && !odd {
			if len(gone) > 0 {
				return w.outcome(name, current, last, gone, false, stored, nil)
			}
			return nil, current, ""
		}
		list := slices.DeleteFunc(w.entries(name, current, keys, by), func(item Grant) bool { return slices.ContainsFunc(w.noted, item.same) })
		stored = w.remember(list) && stored
		fixed, err := w.repaired(name, current, last, odd, keys)
		if err == nil {
			var written []byte
			written, err = w.put(root, name, current, fixed.raw, force && try == tries)
			if err == nil && !bytes.Equal(written, fixed.raw) {
				fixed = w.check(name, gitConfig{raw: written, older: fixed.older})
				if fixed.failed || len(changedKeys(w.accepted[name], fixed.risky)) > 0 {
					gone, err = append(gone, keys...), errBusy
				}
			}
		}
		if err != errBusy || try == tries {
			if err != nil && err != errBusy {
				w.failed(root, name)
			} else {
				delete(w.failures, name)
			}
			return w.outcome(name, fixed, last, append(gone, keys...), odd, stored, err)
		}
		if !force {
			time.Sleep(quietTime)
		} else if try+1 == tries {
			// From here to the end no "git config" can write, so the forced write does
			// not take away what one has just written. One that is writing now is done
			// in a few milliseconds. A command that never lets go does not stop us.
			for end := time.Now().Add(quietTime); time.Now().Before(end); time.Sleep(time.Millisecond) {
				if free, ok := gitLock(root, filepath.FromSlash(name)); ok {
					defer free()
					break
				}
			}
		}
		current = w.readConfig(root, name, current)
	}
}

// outcome puts the end of putBack into words. No value is in them.
func (w *Watch) outcome(name string, fixed, last gitConfig, keys []string, odd, stored bool, err error) (removed []string, clean gitConfig, text string) {
	var short []string
	filter := false
	for _, key := range keys {
		short = append(short, shortKey(key))
		filter = filter || filterProgram(key) && len(w.accepted[name][key]) == 0
	}
	slices.Sort(short)
	what := nameList(slices.Compact(short))
	if err == errBusy {
		return nil, last, fmt.Sprintf("WARNING, tell the owner: %s has settings that can start programs, and they are still there, because somebody else is writing this file: %s. The server tries again before the next change.", printable(name), what)
	}
	if err != nil {
		if odd {
			what = "the file itself was replaced by something that is not a normal file"
		}
		return nil, last, fmt.Sprintf("WARNING, tell the owner now: %s has settings that can start programs, and they could not be removed (%s): %s. Nobody should use Git in this project before the owner has looked at the file.", printable(name), reason(err), what)
	}
	if odd {
		text = fmt.Sprintf("Put back %s: it was replaced by something that is not a normal file. Tell the owner.", printable(name))
	}
	if len(keys) > 0 {
		text = joinLines(text, fmt.Sprintf("Removed from %s: %s. Such a setting can start a program outside the sandbox. Only the owner can allow it, in a terminal: gemfingers git-settings. Tell the owner if the project needs it.", printable(name), what))
		if fixed.older {
			text += " There were so many that the server put the file back as it was before, so other new settings in it are gone too."
		}
		if filter {
			text += " Until then, git add stops with an error for the files of this filter, so that nothing is committed unfiltered."
		}
		if !stored {
			text += " The value could not be stored; the terminal of the server shows it."
		}
	}
	return keys, fixed, text // Not a new read of the file: a command can have changed it again by now.
}

// entries are the settings of keys for the list of removed ones.
func (w *Watch) entries(name string, current gitConfig, keys []string, by string) []Grant {
	var list []Grant
	for _, key := range keys {
		item := Grant{File: name, Key: key, Values: current.risky[key], When: time.Now(), By: by}
		if filterProgram(key) && len(w.accepted[name][key]) == 0 {
			item.Strict = true
			old, _ := w.settings(current.raw, func(other, _ string) bool { return other == requiredKey(key) })
			item.Required = old[requiredKey(key)]
		}
		list = append(list, item)
	}
	return list
}

// put writes raw, which was made from old, in place of the file, and returns what
// it has written. When somebody has changed the file since old was read, put makes
// the same change in the new text: a setting that Git has written in the meantime
// must not get lost. With force it writes in any case: raw as it is when the new
// text cannot be used. The caller then holds Git's lock, if he could get it. A
// command can close the file or its folder to stop this, so after a failure put
// opens both again.
func (w *Watch) put(root *os.Root, name string, old gitConfig, raw []byte, force bool) (written []byte, err error) {
	write := func() error {
		for range 10 { // Git holds its lock for a few milliseconds.
			now := old
			written = raw
			if now = w.readRaw(root, name, old); !now.same(old) {
				again, ok := redo(old.raw, raw, now.raw)
				ok = ok && now.link == old.link && !now.unread
				if ok && force { // There is no later try that removes a new dangerous setting.
					next := w.check(name, gitConfig{raw: again})
					ok = !next.failed && len(changedKeys(w.accepted[name], next.risky)) == 0
				}
				if ok {
					written = again
				} else if !force {
					return errBusy
				}
			}
			unchanged := func() bool { return force || w.readRaw(root, name, now).same(now) }
			if err := swap(root, name, written, !force, unchanged); err != errBusy {
				return err
			}
			time.Sleep(time.Millisecond)
		}
		return errBusy
	}
	if err = write(); err != nil && err != errBusy && err != errFolder {
		unlock(root, path.Dir(name))
		unlock(root, name)
		err = write()
	}
	return written, err
}

// redo makes the change from old to fixed in now, a newer text of the same file.
// It works when the lines that change are there exactly once. The caller lets Git
// check the result, because only Git knows for sure what the lines mean.
func redo(old, fixed, now []byte) ([]byte, bool) {
	from, to := slices.Collect(bytes.Lines(old)), slices.Collect(bytes.Lines(fixed))
	for len(from) > 0 && len(to) > 0 && bytes.Equal(from[0], to[0]) {
		from, to = from[1:], to[1:]
	}
	for len(from) > 0 && len(to) > 0 && bytes.Equal(from[len(from)-1], to[len(to)-1]) {
		from, to = from[:len(from)-1], to[:len(to)-1]
	}
	// Git removes a section with its last setting. Somebody can have written a new
	// setting into this section, so here the first line of the section stays.
	header := func(line []byte) bool { return bytes.HasPrefix(bytes.TrimSpace(line), []byte("[")) }
	if len(from) > 0 && len(to) == 0 && header(from[0]) {
		from = from[1:]
	}
	lines := bytes.Join(from, nil)
	at := bytes.Index(now, lines)
	if len(lines) == 0 || slices.ContainsFunc(from, header) || at < 0 || at != bytes.LastIndex(now, lines) || at > 0 && now[at-1] != '\n' {
		return nil, false
	}
	return slices.Concat(now[:at], bytes.Join(to, nil), now[at+len(lines):]), true
}

// swap puts raw in place of the file in one step, and never writes through a
// link. Nil removes the file. With lock it holds Git's own lock from the last look
// at the file to the end, so that no "git config" falls in between.
func swap(root *os.Root, name string, raw []byte, lock bool, unchanged func() bool) (err error) {
	local := filepath.FromSlash(name)
	if info, err := root.Lstat(local); err == nil && info.IsDir() && raw != nil {
		return errFolder // Before the new file is written: this can come again and again.
	}
	temp := local + "." + rand.Text()
	defer func() {
		if err != nil && raw != nil {
			_ = root.Remove(temp)
		}
	}()
	if raw != nil {
		perm := fs.FileMode(0o644)
		if info, err := root.Lstat(local); err == nil && info.Mode().IsRegular() {
			perm = info.Mode().Perm()
		}
		f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if err != nil {
			return err
		}
		_, err = f.Write(raw)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	if lock {
		free, ok := gitLock(root, local)
		if !ok {
			return errBusy
		}
		defer free()
	}
	switch {
	case !unchanged():
		return errBusy
	case raw == nil:
		return root.Remove(local)
	}
	return root.Rename(temp, local)
}

// gitLock takes the lock that Git itself takes before it writes a settings file.
// While it is there, "git config" stops with an error. A lock that Git has left
// behind, or that a command made to stop the server, does not count.
func gitLock(root *os.Root, local string) (free func(), ok bool) {
	name := local + ".lock"
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_ = f.Close()
		return func() { _ = root.Remove(name) }, true
	}
	if errors.Is(err, fs.ErrExist) {
		info, err := root.Lstat(name)
		return func() {}, err == nil && stale(info)
	}
	return func() {}, true // The folder is closed, and the write will say so.
}

func stale(info fs.FileInfo) bool { return time.Since(changedAt(info)).Abs() > staleLock }

// changedAt is the time of the last change of the entry, because a program can set
// the other times to what it wants.
func changedAt(info fs.FileInfo) time.Time {
	if id := identityOf(info); id.changed != 0 {
		return time.Unix(0, id.changed)
	}
	return info.ModTime()
}

// rest waits until nobody has written the file for restTime, but not longer than a
// second, and reports whether it had to wait. Otherwise the lock of the server would
// now and then stop a "git config" in a script of the owner.
func rest(root *os.Root, local string) (waited bool) {
	for end := time.Now().Add(time.Second); time.Now().Before(end); waited = true {
		info, err := root.Lstat(local)
		if err != nil {
			break
		}
		left := restTime - time.Since(changedAt(info))
		if left <= 0 || left > restTime {
			break
		}
		time.Sleep(left)
	}
	return waited
}

// unlock gives the owner of a file or folder the rights to use it back.
func unlock(root *os.Root, name string) {
	local := filepath.FromSlash(name)
	info, err := root.Lstat(local)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 {
		return
	}
	rights := fs.FileMode(0o600)
	if info.IsDir() {
		rights = 0o700
	}
	for range 2 { // A lock can stop the change of the rights, and the other way round.
		_ = root.Chmod(local, info.Mode().Perm()|rights)
		clearLocks(root, local, info.IsDir())
	}
}
