package secretfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemfingers/internal/pathid"
	"gemfingers/internal/rootfs"
)

const (
	maxFile   = 1 << 20 // A larger secret file is not learned.
	maxFiles  = 200
	maxValues = 1_000 // For each file.
	maxOld    = 2_000

	// recent is longer than one tick of the clock of any disk: a file that changed
	// just now can change again and keep the same time.
	recent = 100 * time.Millisecond
	// margin is how far HidePart looks beyond the part. A key of 4096 bits has 3300 bytes.
	margin   = 8 << 10
	maxNotes = 100
)

// Values holds the values of the secret files of one workspace. They stay known
// until the server stops, also when a file is renamed or a key is changed.
type Values struct {
	workspace string
	known     atomic.Pointer[known]

	mu    sync.Mutex
	from  Sources
	files map[string]*source
	order int
	old   []pair // Values that are in no file any more, oldest first.
	env   map[string]string
	left  string // What the last look left out.

	noteMu sync.Mutex
	notes  []string
}

// Sources says where the values come from. The server sets them once.
type Sources struct {
	Files func() []string          // The names of all secret files, with slashes.
	Env   func() map[string]string // Variables that the owner gives to commands.
	Warn  func(text string)        // For the owner and Gemini.
	Saved func(path string) int    // The checkpoint that holds this file as it is now, or 0.
}

type source struct {
	order int
	info  fs.FileInfo
	link  string // Where a link leads.
	pairs []pair
	why   string // Why it was not learned.
}

const whyClosed = "leads out of the project, or cannot be opened"

var (
	openMu sync.Mutex
	opened = map[string]*Values{}
)

// For returns the values of a workspace. Everyone in this process gets the same
// ones.
func For(workspace string) *Values {
	openMu.Lock()
	defer openMu.Unlock()
	if v := opened[workspace]; v != nil {
		return v
	}
	real := pathid.Canonical(workspace)
	v := opened[real]
	if v == nil {
		v = &Values{workspace: real, files: map[string]*source{}}
		v.known.Store(v.build())
		opened[real] = v
	}
	opened[workspace] = v
	return v
}

// SetSources connects the values with the rest of the server and reads the files.
func (v *Values) SetSources(from Sources) {
	v.mu.Lock()
	v.from = from
	v.mu.Unlock()
	v.Refresh()
}

// Refresh reads the secret files that changed. Do not call it while you hold the
// lock of a task or of the watch.
func (v *Values) Refresh() {
	v.mu.Lock()
	from := v.from
	v.mu.Unlock()
	if from.Files == nil {
		return
	}
	names := from.Files() // This takes the lock of the watch.
	var env map[string]string
	if from.Env != nil {
		env = from.Env()
	}
	v.mu.Lock()
	changed := v.read(names)
	if !maps.Equal(env, v.env) {
		for name, value := range v.env {
			if env[name] != value {
				v.forget([]pair{{name: name, value: value}})
			}
		}
		v.env, changed = env, true
	}
	warning := ""
	if changed {
		now := v.build()
		v.known.Store(now)
		if left := v.leftOut(); left != v.left {
			v.left, warning = left, left
		}
	}
	v.mu.Unlock()
	if warning != "" && from.Warn != nil {
		from.Warn(warning)
	}
}

// read brings files up to date and reports whether something changed.
func (v *Values) read(names []string) (changed bool) {
	root, err := os.OpenRoot(v.workspace)
	if err != nil {
		return false // Closed or gone for a moment. What is known stays.
	}
	defer root.Close()
	// Those that are known come first, so that a command cannot push the files of
	// the owner out with many new ones. Then those near the top.
	names = slices.Clone(names)
	slices.SortStableFunc(names, func(a, b string) int {
		order := func(name string) int {
			if f := v.files[name]; f != nil {
				return f.order
			}
			return v.order + 1
		}
		if d := order(a) - order(b); d != 0 {
			return d
		}
		if d := strings.Count(a, "/") - strings.Count(b, "/"); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	there := map[string]bool{}
	for i, name := range names {
		there[name] = true
		old := v.files[name]
		if i >= maxFiles {
			if old == nil {
				v.files[name] = &source{order: v.next(), why: "too many files"}
				changed = true
			}
			continue
		}
		info, err := root.Stat(filepath.FromSlash(name))
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // Commands can perhaps read what it leads to.
			if old == nil || old.why != whyClosed {
				v.set(name, old, &source{why: whyClosed})
				changed = true
			}
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			there[name] = false
			continue
		}
		if old != nil && old.why == "" && os.SameFile(info, old.info) && info.Size() == old.info.Size() && info.ModTime().Equal(old.info.ModTime()) && time.Since(info.ModTime()) > recent {
			continue
		}
		now := v.load(root, name, info)
		changed = changed || old == nil || !slices.Equal(old.pairs, now.pairs) || old.why != now.why || old.link != now.link
		v.set(name, old, now)
	}
	for name, f := range v.files {
		if !there[name] {
			v.forget(f.pairs)
			delete(v.files, name)
			changed = true
		}
	}
	return changed
}

// set replaces what is known of a file. Values that are not in it any more stay
// known, and the file keeps its place in the order.
func (v *Values) set(name string, old, now *source) {
	if old == nil {
		now.order = v.next()
	} else {
		now.order = old.order
		if gone := slices.DeleteFunc(slices.Clone(old.pairs), func(p pair) bool { return slices.Contains(now.pairs, p) }); len(gone) > 0 {
			v.forget(gone)
		}
	}
	v.files[name] = now
}

func (v *Values) next() int {
	v.order++
	return v.order
}

// forget keeps the values that are in no file any more: the old key can still
// stand in the output of a command, and "mv .env x.txt" must not show it.
func (v *Values) forget(pairs []pair) {
	v.old = append(slices.DeleteFunc(v.old, func(p pair) bool { return slices.Contains(pairs, p) }), pairs...)
	v.old = v.old[max(0, len(v.old)-maxOld):]
}

func (v *Values) load(root *os.Root, name string, info fs.FileInfo) *source {
	f := &source{info: info}
	if at, err := root.Lstat(filepath.FromSlash(name)); err == nil && at.Mode()&fs.ModeSymlink != 0 {
		f.link = pathid.Canonical(filepath.Join(v.workspace, filepath.FromSlash(name)))
	}
	raw, err := rootfs.ReadFile(root, name, maxFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return f
	case err != nil && info.Size() > maxFile:
		f.why = "over 1 MB"
		return f
	case err != nil:
		f.why = "cannot be read"
		return f
	case bytes.IndexByte(raw[:min(len(raw), 8192)], 0) >= 0: // No tool shows a binary file as text.
		return f
	}
	var all bool
	if f.pairs, all = pairsOf(FormatOf(name), string(raw)); !all {
		f.why = "too many values"
	}
	return f
}

// pairsOf returns the names and values in a secret file, and whether these are all.
func pairsOf(format Format, raw string) (pairs []pair, all bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	spans := parse(format, raw)
	var other func(s span) [4]string
	if format == Lines {
		other = otherForms(raw, spans)
	}
	for _, s := range spans {
		p := pair{name: s.name, value: s.value, bare: s.bare, loose: format == Loose}
		if other != nil {
			p.other = other(s)
		}
		if onlyMark(p.value) || slices.Contains(pairs, p) {
			continue
		}
		if len(pairs) >= maxValues {
			return pairs, false
		}
		pairs = append(pairs, p)
		if format != Bare {
			continue
		}
		words := strings.Fields(p.value)
		for i := 1; i < len(words); i++ {
			if words[i-1] != "password" {
				continue
			}
			if len(pairs) >= maxValues {
				return pairs, false
			}
			pairs = append(pairs, pair{name: netrcName, value: words[i]})
		}
	}
	return pairs, true
}

// build makes the index from everything that is known.
func (v *Values) build() *known {
	own := []string{v.workspace + "/", v.workspace + string(filepath.Separator)}
	if home, err := os.UserHomeDir(); err == nil {
		own = append(own, home+string(filepath.Separator))
	}
	if who, err := user.Current(); err == nil {
		own = append(own, who.Username)
	}
	k := newKnown(own...)
	k.linked, k.shared = map[string]Format{}, map[string]bool{}
	first := map[string]string{} // For each name the first value.
	names := slices.SortedFunc(maps.Keys(v.files), func(a, b string) int { return v.files[a].order - v.files[b].order })
	for _, name := range names {
		f := v.files[name]
		if f.link != "" {
			k.linked[f.link] = FormatOf(name)
		}
		for _, p := range f.pairs {
			k.learn(p)
			name := label60(p.name)
			if value, known := first[name]; !known {
				first[name] = p.value
			} else if value != p.value {
				k.shared[name] = true
			}
		}
		if k.full && f.why == "" {
			f.why = "too many values"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v.env)) {
		k.learn(pair{name: name, value: v.env[name]})
	}
	for _, p := range slices.Backward(v.old) {
		k.learn(p)
	}
	k.index()
	return k
}

func (v *Values) leftOut() string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(v.files)) {
		if why := v.files[name].why; why != "" {
			names = append(names, name+" ("+why+")")
		}
	}
	if len(names) == 0 {
		return ""
	}
	if len(names) > 5 {
		names = append(names[:5], "and more")
	}
	return "The values of these files are not removed from the output of commands: " + strings.Join(names, ", ") + ". Tell the owner."
}

// Note marks a text as written by the server itself. Nothing is hidden in it: a
// command could otherwise make a warning about its own work unreadable. The result
// of a script holds the text as a JSON string, so that form counts too.
func (v *Values) Note(text string) string {
	v.noteMu.Lock()
	defer v.noteMu.Unlock()
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if len(line) < 20 || slices.Contains(v.notes, line) {
			continue
		}
		v.notes = append(v.notes, line)
		if quoted := inJSON(line); quoted != line {
			v.notes = append(v.notes, quoted)
		}
	}
	v.notes = v.notes[max(0, len(v.notes)-maxNotes):]
	return text
}

func inJSON(s string) string {
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(s) != nil {
		return s
	}
	return strings.TrimSuffix(strings.TrimSpace(out.String()), `"`)[1:]
}

// Hide is for content, such as the output of a command. It also hides simple
// values next to their own name, and the lines of any private key.
func (v *Values) Hide(s string) string {
	return cover(s, 0, len(s), v.known.Load().find(s, fromOutput))
}

// Net is for a text that can hold sentences of the server. It hides only what
// looks random, tokens with a known form, and logins in an address.
func (v *Values) Net(s string) string {
	hits := v.known.Load().find(s, fromServer)
	if len(hits) == 0 {
		return s
	}
	v.noteMu.Lock()
	notes := slices.Clone(v.notes)
	v.noteMu.Unlock()
	for _, note := range notes {
		for at := 0; ; {
			i := strings.Index(s[at:], note)
			if i < 0 {
				break
			}
			from, to := at+i, at+i+len(note)
			hits = slices.DeleteFunc(hits, func(h hit) bool { return h.start < to && h.end > from })
			at = to
		}
	}
	return cover(s, 0, len(s), hits)
}

// HidePart returns s[from:to] as Hide shows it, and looks beyond both ends, so
// that a cut through a value does not show the rest of it.
func (v *Values) HidePart(s string, from, to int) string {
	low, high := max(0, from-margin), min(len(s), to+margin)
	hits := v.known.Load().find(s[low:high], fromOutput)
	return cover(s[low:high], from-low, to-low, hits)
}

// HideBytes is HidePart for the output of a command.
func (v *Values) HideBytes(b []byte, from, to int) string {
	low, high := max(0, from-margin), min(len(b), to+margin)
	return v.HidePart(string(b[low:high]), from-low, to-low)
}

// cover writes placeholders over the hits in s[from:to]. The line ends in a hit
// stay, because the lines of an output have numbers.
func cover(s string, from, to int, hits []hit) string {
	var out strings.Builder
	at := from
	for _, h := range hits {
		if h.end <= from || h.start >= to {
			continue
		}
		out.WriteString(s[at:max(at, h.start)])
		out.WriteString(mark(h.label))
		at = max(at, h.start)
		out.WriteString(strings.Repeat("\n", strings.Count(s[at:min(h.end, to)], "\n")))
		at = min(h.end, to)
	}
	if at == from && out.Len() == 0 {
		return s[from:to]
	}
	out.WriteString(s[at:to])
	return out.String()
}
