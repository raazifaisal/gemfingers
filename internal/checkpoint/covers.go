package checkpoint

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/guard"
)

// Uncovered says what a command can take away that the newest checkpoint cannot
// bring back, or "" when it holds all of it. Call it right after Save.
func (s *Store) Uncovered(loss guard.Loss) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case loss.Empty():
		return ""
	case s.off:
		return "the checkpoints are switched off, so nothing can bring back what this command deletes"
	case s.failed != nil || s.state.id == 0:
		return "there is no checkpoint that can bring back what this command deletes"
	}
	for _, file := range loss.Files {
		if why := s.missing(file); why != "" {
			return "no checkpoint can bring back " + why
		}
	}
	for _, git := range loss.Git {
		for _, dir := range git.Dirs {
			if why := s.missingForGit(git, dir); why != "" {
				return git.What + " can throw away what no checkpoint can bring back: " + why
			}
		}
	}
	return ""
}

// missing compares one file or folder with the newest checkpoint. A name that is
// spelled in another way than on the disk is not found, and so it asks.
func (s *Store) missing(file string) string {
	rel, err := filepath.Rel(s.workspace, file)
	name := filepath.ToSlash(rel)
	if err != nil || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return file + ", which is outside the project"
	}
	info, err := os.Lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if repo, inGit := repoOf(name); inGit {
		return s.missingHistory(repo)
	}
	for _, skip := range s.state.skipped {
		if concerns(skip.Path, []string{name}) {
			return skip.Path + " (" + skip.Why + ")"
		}
	}
	if err == nil && !info.IsDir() {
		e, saved := s.state.files[name]
		switch {
		case path.Base(name) == ".DS_Store":
			return ""
		case !saved || e.stat != statOf(info):
			return name
		case e.extra:
			return name + ", because the project ignores it: only a restore by name does"
		}
		return ""
	}
	if _, saved := s.state.folders[name]; err != nil || !saved {
		return name
	}
	first := "" // Always the same one: the owner approves this reason, and another one asks again.
	for other, e := range s.state.files {
		if e.extra && strings.HasPrefix(other, name+"/") && (first == "" || other < first) {
			first = other
		}
	}
	if first != "" {
		return first + ", because the project ignores it: only a restore by name does"
	}
	for _, repo := range s.state.repos {
		if repo == name || strings.HasPrefix(repo, name+"/") {
			if why := s.missingHistory(repo); why != "" {
				return why
			}
		}
	}
	return ""
}

// repoOf splits a name in a .git folder: the folder of the repository.
func repoOf(name string) (repo string, inGit bool) {
	names := strings.Split(name, "/")
	at := slices.IndexFunc(names, func(name string) bool { return strings.EqualFold(name, ".git") })
	if at < 0 {
		return "", false
	}
	return path.Join(append([]string{"."}, names[:at]...)...), true
}

// missingHistory says why the store does not have the whole .git of a repository.
func (s *Store) missingHistory(repo string) string {
	dir := path.Join(repo, ".git")
	for _, skip := range s.state.skipped {
		if concerns(skip.Path, []string{dir}) {
			return skip.Path + " (" + skip.Why + ")"
		}
	}
	if !slices.Contains(s.state.repos, repo) {
		return dir
	}
	return ""
}

// missingForGit finds what a git command in dir can change or delete, and the
// checkpoint left out.
func (s *Store) missingForGit(loss guard.GitLoss, dir string) string {
	rel, err := filepath.Rel(s.workspace, dir)
	repo := path.Clean(filepath.ToSlash(rel))
	if err != nil || repo == ".." || strings.HasPrefix(repo, "../") {
		return dir
	}
	for !slices.Contains(s.state.repos, repo) {
		if repo == "." {
			return "the Git folder of " + dir + " is not in the project"
		}
		repo = path.Dir(repo)
	}
	if why := s.missingHistory(repo); why != "" || loss.History {
		return why
	}
	var left []Skip
	for _, skip := range s.state.skipped {
		if !concerns(skip.Path, []string{repo}) || s.nested(skip.Path, repo) {
			continue
		}
		if !wanted(skip.Path, []string{repo}) { // The repository is in a folder that was left out.
			return skip.Path + " (" + skip.Why + ")"
		}
		left = append(left, skip)
	}
	if loss.Clean && loss.Rules && len(left) > 0 {
		return left[0].Path + " (" + left[0].Why + "), when a command before it changes what the project ignores"
	}
	return s.reachable(repo, left, loss.Clean)
}

// nested reports whether a name belongs to another repository below this one. Git
// keeps away from those.
func (s *Store) nested(name, repo string) bool {
	return slices.ContainsFunc(s.state.repos, func(other string) bool {
		return other != repo && wanted(other, []string{repo}) && wanted(name, []string{other})
	})
}

const reachTimeout = 5 * time.Second

// reachable asks git which of the files that the checkpoint left out are in
// danger: for "git clean" those that Git neither knows nor ignores, and for the
// other commands those that Git knows and that have changed.
//
// Git reads the index and the ignore files of the project here, and no setting.
func (s *Store) reachable(repo string, left []Skip, clean bool) string {
	left = slices.DeleteFunc(slices.Clone(left), func(skip Skip) bool {
		_, err := os.Lstat(filepath.Join(s.workspace, filepath.FromSlash(skip.Path)))
		return errors.Is(err, fs.ErrNotExist)
	})
	if len(left) == 0 {
		return ""
	}
	unsure := left[0].Path + " (" + left[0].Why + ")"
	folder := filepath.Join(s.workspace, filepath.FromSlash(repo))
	normal := func(file string) (there, ok bool) {
		info, err := os.Lstat(filepath.Join(folder, ".git", file))
		return err == nil, err == nil && info.Mode().IsRegular() || errors.Is(err, fs.ErrNotExist)
	}
	if info, err := os.Lstat(filepath.Join(folder, ".git")); err != nil || !info.IsDir() || len(left) > maxListedSkips*10 {
		return unsure // A submodule or a linked worktree: its index is in another folder.
	}
	index, ok := normal("index")
	exclude, plain := normal("info/exclude")
	args := []string{"-c", "core.bare=false", "ls-files", "-z"}
	switch {
	case !ok || !plain:
		return unsure
	case clean:
		args = append(args, "--others", "--directory", "--exclude-per-directory=.gitignore")
		if exclude {
			args = append(args, "--exclude-from="+filepath.Join(folder, ".git", "info", "exclude"))
		}
	case !index:
		return "" // Git does not know a single file.
	default:
		args = append(args, "--modified")
	}
	args = append(args, "--")
	for _, skip := range left {
		name, err := filepath.Rel(filepath.FromSlash(repo), filepath.FromSlash(skip.Path))
		if err != nil {
			return unsure
		}
		args = append(args, filepath.ToSlash(name))
	}
	ctx, cancel := context.WithTimeout(context.Background(), reachTimeout)
	defer cancel()
	cmd := s.git.Command(ctx, args...)
	cmd.Dir = folder
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_WORK_TREE="+folder, "GIT_INDEX_FILE="+filepath.Join(folder, ".git", "index"))
	out, err := output(ctx, cmd)
	if err != nil {
		return unsure
	}
	for _, name := range strings.Split(string(out), "\x00") {
		name = path.Join(repo, name)
		if _, err := os.Lstat(filepath.Join(s.workspace, filepath.FromSlash(name))); name == repo || errors.Is(err, fs.ErrNotExist) {
			continue // Git has a file that is not on the disk any more. That is no loss.
		}
		for _, skip := range left {
			if concerns(skip.Path, []string{name}) {
				return name + " (" + skip.Why + ")"
			}
		}
		return name
	}
	return ""
}
