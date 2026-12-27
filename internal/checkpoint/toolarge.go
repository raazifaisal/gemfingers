package checkpoint

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"gemfingers/internal/rootfs"
	"gemfingers/internal/toolerr"
)

// Over a limit no checkpoint is possible, so nothing may change. The way out is
// a line in .gitignore, and that is a change too. This file lets through exactly
// that step: one of the lines from our own message, at the end of that one file.
//
// The lines are ours and not free text, because .gitignore decides what later
// checkpoints hold: a "*" would switch them off. A line never names a folder
// with files that a checkpoint or the project's Git holds.

const (
	rulesFile = ".gitignore"
	maxLines  = 5 // In one message. More follow when these are not enough.
	mainParts = 3
)

// TooLarge says that the workspace is over a limit of the checkpoints.
type TooLarge struct {
	msg   string
	Lines []string // The lines that a file tool may add. Empty: only the owner can help.
}

func (e *TooLarge) Error() string { return e.msg }

// Unwrap makes it an error that the model should see.
func (e *TooLarge) Unwrap() error { return toolerr.New(e.msg) }

// node is one folder with everything below it.
type node struct {
	weight int64
	files  int
	kept   bool // A checkpoint or Git holds files in it.
	below  map[string]*node
}

func (n *node) add(dir string, weight int64, files int) {
	n.weight, n.files = n.weight+weight, n.files+files
	if dir == "." {
		return
	}
	first, rest, more := strings.Cut(dir, "/")
	if !more {
		rest = "."
	}
	if n.below == nil {
		n.below = map[string]*node{}
	}
	if n.below[first] == nil {
		n.below[first] = &node{}
	}
	n.below[first].add(rest, weight, files)
}

// keep marks every folder on the way to name. A name that is a folder itself is
// a repository of its own: what it tracks is not known here, so it stays closed.
func (n *node) keep(name string) {
	for part := range strings.SplitSeq(name, "/") {
		if n = n.below[part]; n == nil {
			return
		}
		n.kept = true
	}
	n.below = nil
}

// heaviest lists the folders in n, the heaviest first.
func (n *node) heaviest() []string {
	return slices.SortedFunc(maps.Keys(n.below), func(a, b string) int {
		return cmp.Or(cmp.Compare(n.below[b].weight, n.below[a].weight), cmp.Compare(a, b))
	})
}

type large struct {
	name   string
	weight int64
}

// large finds the folders that make n heavy. When few folders in n hold nearly
// everything, it names them and not n, so that a small rest, such as the code
// next to them, stays in the checkpoints.
func (n *node) large(name string) []large {
	parts := n.heaviest()
	if name != "." && !n.kept && printable(name) {
		var weight int64
		files, main := 0, 0
		few := func() bool { return weight*10 < n.weight*9 } // Not yet nearly everything.
		for ; main < min(len(parts), mainParts) && few(); main++ {
			weight += n.below[parts[main]].weight
			files += n.below[parts[main]].files
		}
		if few() || files == n.files {
			return []large{{name, n.weight}}
		}
		parts = parts[:main]
	}
	var all []large
	for _, part := range parts {
		all = append(all, n.below[part].large(path.Join(name, part))...)
	}
	return all
}

func printable(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) })
}

// tooLarge names the largest folders, and the lines that bring the workspace
// below the limit. show writes a weight.
func (s *Store) tooLarge(all *node, now *scan, limit, excess int64, show func(int64) string) error {
	for name := range s.state.files {
		all.keep(name)
	}
	for _, repo := range now.repos {
		all.keep(repo)
	}
	tracked, err := s.git.tracked(s.workspace)
	for _, name := range tracked {
		all.keep(name)
	}
	found := all.large(".")
	slices.SortStableFunc(found, func(a, b large) int { return cmp.Compare(b.weight, a.weight) })
	var lines, sizes []string
	for _, item := range found {
		if err != nil || excess <= 0 || len(lines) == maxLines {
			break
		}
		lines = append(lines, "/"+escape.Replace(item.name)+"/")
		sizes = append(sizes, item.name+"/ ("+show(item.weight)+")")
		excess -= item.weight
	}
	if len(lines) == 0 {
		for _, name := range all.heaviest()[:min(len(all.below), mainParts)] {
			sizes = append(sizes, oneLine(name, 200)+"/ ("+show(all.below[name].weight)+")")
		}
	}
	msg := "The workspace is too large for checkpoints: more than " + show(limit) + " that .gitignore does not name."
	if len(sizes) > 0 {
		msg += " Largest folders: " + strings.Join(sizes, ", ") + "."
	}
	if len(lines) > 0 {
		msg += fmt.Sprintf(" Add these lines at the end of %s with write_file and Append, then try again: %s . Tell the owner, because checkpoints will not hold these folders.",
			filepath.Join(s.workspace, rulesFile), strings.Join(lines, " , "))
	} else {
		msg += " Only the owner can help: with a line in .gitignore, with less data, or with one project folder as the workspace. Tell the owner."
	}
	return &TooLarge{msg: msg + now.brokenRules(), Lines: lines}
}

// brokenRules says why lines in the ignore files may have no effect.
func (now *scan) brokenRules() string {
	text := ""
	for _, skip := range now.skipped {
		if skip.Why == whyRules {
			text += fmt.Sprintf(" The rules in %s do not count, because it is not a normal file.", oneLine(skip.Path, 200))
		}
	}
	if now.unruled {
		text += " Git could not apply the ignore rules, so new files count as not ignored. Look for an unusual pattern in the .gitignore files."
	}
	return text
}

// escape makes a name mean only itself in .gitignore.
var escape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// tracked lists what the project's Git holds, also when the workspace is a folder
// in a larger repository. It reads only the index file: the settings of the
// project stay unused, as in every other call.
func (g *git) tracked(workspace string) ([]string, error) {
	top := workspace
	for {
		info, err := os.Lstat(filepath.Join(top, ".git"))
		if err == nil && info.IsDir() {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("the index of the project is in another place")
		}
		if filepath.Dir(top) == top {
			return nil, nil
		}
		top = filepath.Dir(top)
	}
	names, err := g.index(filepath.Join(top, ".git", "index"))
	if err != nil || top == workspace {
		return names, err
	}
	above, err := filepath.Rel(top, workspace)
	var inside []string
	for _, name := range names {
		if rest, ok := strings.CutPrefix(name, filepath.ToSlash(above)+"/"); ok {
			inside = append(inside, rest)
		}
	}
	return inside, err
}

// SaveRules lets a file tool change .gitignore while the workspace is too large.
// next gives the new content for the old one. Before the change, a checkpoint of
// this one file is made. The text is for the result of the tool.
func (s *Store) SaveRules(reason string, limit *TooLarge, next func(old string) string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var added []string
	err := s.locked(func() error {
		root, err := os.OpenRoot(s.workspace)
		if err != nil {
			return err
		}
		defer root.Close()
		old, _, err := rules(root)
		if err != nil {
			return err
		}
		if added = newLines(string(old), next(string(old)), limit.Lines); len(added) == 0 {
			hint := ""
			if len(old) > 0 && !strings.HasSuffix(string(old), "\n") {
				hint = " Start with a line break, because the file does not end with one."
			}
			return fmt.Errorf("The workspace is too large for checkpoints. Until that is solved, %s can only get these lines at its end, each on a line of its own: %s . No other line can change.%s",
				filepath.Join(s.workspace, rulesFile), strings.Join(limit.Lines, " , "), hint)
		}
		return s.saveRules(root, reason)
	})
	if err != nil {
		return "", toolerr.Newf("Nothing was changed. %s", err)
	}
	return "Tell the owner: from now on, checkpoints leave out " + strings.Join(added, " , ") + " , so files in there cannot be brought back.", nil
}

// newLines returns what next adds to the end of old. It is nil when next does
// anything else than to add some of the allowed lines.
func newLines(old, next string, allowed []string) []string {
	rest, ok := strings.CutPrefix(next, old)
	if !ok || old != "" && !strings.HasSuffix(old, "\n") && !strings.HasPrefix(strings.TrimPrefix(rest, "\r"), "\n") {
		return nil
	}
	var added []string
	for line := range strings.Lines(rest) {
		line = strings.TrimRight(line, "\r\n")
		if line != "" && !slices.Contains(allowed, line) {
			return nil
		}
		if line != "" {
			added = append(added, line)
		}
	}
	return added
}

// rules reads the .gitignore at the top. A link is refused: it leads to another file.
func rules(root *os.Root) ([]byte, entry, error) {
	info, err := root.Lstat(rulesFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, entry{}, nil
	}
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("The " + rulesFile + " at the top of the workspace is not a normal file.")
	}
	if err != nil {
		return nil, entry{}, err
	}
	data, err := rootfs.ReadFile(root, rulesFile, maxFileBytes)
	e := entryOf(info)
	e.id = blobID(data)
	return data, e, err
}

// saveRules makes a checkpoint of the .gitignore at the top. The other files in
// it are those of the checkpoint before, so that the rule in ask still knows
// them, and a restore does not touch them.
func (s *Store) saveRules(root *os.Root, reason string) error {
	data, e, err := rules(root)
	if err != nil {
		return err
	}
	now := &scan{files: maps.Clone(s.state.files), folders: s.state.folders, skipped: s.state.skipped, only: rulesFile}
	if now.files == nil {
		now.files = map[string]entry{}
	}
	importer := &importer{git: s.git}
	defer importer.stop()
	var changed, removed []string
	if e.id != "" {
		if err := importer.blob(e.id, data); err != nil {
			return err
		}
		now.files[rulesFile], changed = e, []string{rulesFile}
	} else if _, had := now.files[rulesFile]; had {
		delete(now.files, rulesFile)
		removed = []string{rulesFile}
	}
	id := s.state.id + 1
	tree, err := importer.commit(ref(id), message(reason, s.last, now, 1), s.state.tree, now.files, changed, removed)
	if err != nil {
		return err
	}
	s.last = ""
	s.state.id, s.state.tree, s.state.files, s.state.parents = id, tree, now.files, folders(now.files)
	return nil
}

// held limits the paths to what checkpoint id holds.
func (s *Store) held(id int, paths []string) ([]string, error) {
	target, err := s.target(id)
	facts := target.facts
	if err != nil || facts.Only == "" {
		return paths, err
	}
	if !wanted(facts.Only, paths) {
		return nil, fmt.Errorf("Checkpoint %d holds only %s, because the workspace was too large.", id, facts.Only)
	}
	return []string{facts.Only}, nil
}
