package checkpoint

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/secretfile"
)

// Holds returns the number of the newest checkpoint if it has this file exactly
// as it is on the disk now, and 0 if not.
func (s *Store) Holds(file string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	name, err := filepath.Rel(s.workspace, file)
	if s.off || err != nil {
		return 0
	}
	info, err := os.Lstat(file)
	if e, ok := s.state.files[filepath.ToSlash(name)]; err != nil || !ok || e.stat != statOf(info) {
		return 0
	}
	return s.state.id
}

// The limits for ignored files that a checkpoint holds because of their name.
const (
	maxExtra      = 100
	maxExtraFile  = 1 << 20
	maxExtraBytes = 5 << 20
)

// ignoredSecret is a file such as .env that the project ignores, and the text
// that says so when it has no place in the checkpoint.
type ignoredSecret struct {
	found
	why string
}

func canHoldSecrets(item found) bool {
	return item.info != nil && item.info.Mode().IsRegular() && item.info.Size() <= maxExtraFile && secretfile.FormatOf(item.path) != secretfile.None
}

// keepSecrets takes ignored secret files into the checkpoint, because Git has no
// copy of them and a wrong change would lose a password for good. They get a mark:
// the project does not count them, and a restore touches them only by name. The
// files that the last checkpoint holds come first, so that a command cannot push
// them out with many new ones.
func (s *Store) keepSecrets(root *os.Root, now *scan, v view, secrets []ignoredSecret) {
	slices.SortFunc(secrets, func(a, b ignoredSecret) int {
		order := func(item ignoredSecret) int {
			if _, saved := s.state.files[item.path]; saved {
				return -1
			}
			return strings.Count(item.path, "/")
		}
		return cmp.Or(order(a)-order(b), cmp.Compare(a.path, b.path))
	})
	count, size := 0, int64(0)
	for _, item := range secrets {
		switch {
		case count == maxExtra || size+item.info.Size() > maxExtraBytes:
			now.skip(item.path, item.why)
		case !v.canRead(root, &item.found):
			now.skip(item.path, whyUnread)
		default:
			e := entryOf(item.info)
			e.extra = true
			now.files[item.path] = e
			count++
			size += item.info.Size()
		}
	}
}

// marked lists the ignored secret files of a checkpoint.
func marked(files map[string]entry) (names []string) {
	for name, e := range files {
		if e.extra {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// maxExcluded limits the length of a command line for git.
const maxExcluded = 100 << 10

// DiffHidden is Diff for Gemini. It only names the secret files that changed, and
// shows no value of them in the other files.
func (s *Store) DiffHidden(id int, paths []string, values *secretfile.Values) (string, error) {
	return s.diff(id, paths, values)
}

// diffWithout runs the diff args for the files names, but not for secret files. A
// value that is not in a file any more is not known, so no filter could find it.
func (s *Store) diffWithout(values *secretfile.Values, args []string, target loaded, names []string) (string, error) {
	var secret, places []string
	for _, name := range names {
		places = append(places, ":(top,literal)"+name)
	}
	size := 0
	all := maps.Clone(target.files)
	maps.Copy(all, s.state.files)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if !wanted(name, names) || !values.Secret(filepath.Join(s.workspace, filepath.FromSlash(name))) {
			continue
		}
		old, had := target.files[name]
		now, has := s.state.files[name]
		if had && has && old.id == now.id && old.mode == now.mode {
			continue
		}
		what := "changed"
		if !had {
			what = "new"
		} else if !has {
			what = "deleted"
		}
		secret = append(secret, oneLine(name, 200)+" ("+what+")")
		places = append(places, ":(top,exclude,literal)"+name)
		if size += len(name) + 25; size > maxExcluded {
			return "", errors.New("Too many secret files changed. Name fewer paths.")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := s.git.Command(ctx, append(args, places...)...)
	cmd.Env = append(cmd.Env, "GIT_LITERAL_PATHSPECS=0")
	raw, err := output(ctx, cmd)
	if err != nil {
		return "", err
	}
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	if len(text) > maxDiffBytes {
		text = values.HidePart(text, 0, maxDiffBytes) + diffCut
	} else {
		text = values.Hide(text)
	}
	if len(secret) > 0 {
		text = "Secret files that differ. Their lines are not shown: " + nameList(secret) + "\n\n" + text
	}
	return text, nil
}
