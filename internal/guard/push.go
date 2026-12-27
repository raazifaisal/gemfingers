package guard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// Push is a "git push" that the server can do itself, with the login of the owner.
type Push struct {
	Dir      string // Where Git runs: absolute, after all links, the workspace or a folder in it.
	Remote   string // Empty: the one that Git chooses.
	Branch   string // Empty: the present one, also for HEAD. Never empty with Delete.
	Upstream bool   // -u
	Force    bool   // --force, -f, or --force-with-lease without a value.
	Delete   bool   // --delete or -d
}

var (
	pushRemote = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	pushBranch = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*$`)
)

// ReadPush reads a command line that is one push and nothing else:
//
//	[cd FOLDER &&] git [-C FOLDER] push [-u|--set-upstream] [REMOTE [BRANCH]] [2>&1]
//	... push --force|-f|--force-with-lease [REMOTE [BRANCH]]
//	... push --delete|-d REMOTE BRANCH
//
// It is not ok for everything else: another command or option, a variable, a
// pattern, a refspec with ":" or "+", a tag option, a folder outside of the
// workspace. Nobody runs the line, so what is read here must be all that it says.
func ReadPush(command, workspace string) (Push, bool) {
	// splitParts drops comments, escaped line ends, and redirects without a file. So
	// the text must not have them, also not between quotes.
	line := strings.Trim(command, " \t\n")
	if rest, found := strings.CutSuffix(line, "2>&1"); found {
		line = strings.TrimRight(rest, " \t")
		if line == rest {
			return Push{}, false // The 2 is the end of a word.
		}
	}
	if strings.ContainsAny(line, "\\#$`<>;|()*?[{~") || strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
		return Push{}, false
	}
	parts, ok := splitParts(line)
	if !ok {
		return Push{}, false
	}
	dir := pathid.Canonical(workspace)
	if len(parts) == 3 && parts[1].op == "&&" {
		cd := parts[0].words
		if len(cd) != 2 || cd[0] != "cd" {
			return Push{}, false
		}
		if dir, ok = folderIn(dir, cd[1], workspace); !ok {
			return Push{}, false
		}
		parts = parts[2:]
	}
	if len(parts) != 1 || len(parts[0].words) < 2 || parts[0].words[0] != "git" {
		return Push{}, false
	}
	words := parts[0].words[1:]
	if words[0] == "-C" && len(words) > 2 {
		if dir, ok = folderIn(dir, words[1], workspace); !ok {
			return Push{}, false
		}
		words = words[2:]
	}
	if words[0] != "push" {
		return Push{}, false
	}
	p := Push{Dir: dir}
	var names []string
	for _, word := range words[1:] {
		switch word {
		case "-u", "--set-upstream":
			p.Upstream = true
		case "-f", "--force", "--force-with-lease":
			p.Force = true
		case "-d", "--delete":
			p.Delete = true
		default:
			names = append(names, word) // An unknown option is no name of a remote or a branch.
		}
	}
	if len(names) > 2 || len(names) > 0 && !pushRemote.MatchString(names[0]) || len(names) > 1 && !isBranch(names[1]) {
		return Push{}, false
	}
	if len(names) > 0 {
		p.Remote = names[0]
	}
	if len(names) > 1 && names[1] != "HEAD" {
		p.Branch = names[1]
	}
	if p.Delete && (p.Branch == "" || p.Force || p.Upstream) {
		return Push{}, false
	}
	return p, true
}

// folderIn returns the folder that name means in dir, when it is there and in the
// workspace. ".." is refused, because after a link "cd" and Git read it differently.
func folderIn(dir, name, workspace string) (string, bool) {
	if name == "" || name[0] == '-' || slices.Contains(strings.Split(filepath.ToSlash(name), "/"), "..") {
		return "", false
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(dir, name)
	}
	real, top := pathid.Canonical(name), pathid.Canonical(workspace)
	info, err := os.Stat(real)
	return real, err == nil && info.IsDir() && (pathid.Same(real, top) || pathid.Within(real, top))
}

// isBranch takes the names that Git allows and that are plain letters. "refs/" at the
// start would be a full name and not a branch.
func isBranch(name string) bool {
	if !pushBranch.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") || strings.HasPrefix(name, "refs/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// IsPush reports whether a reason of Judge is about a push. Such a line can be more
// than a push, or a form that ReadPush does not take.
func IsPush(reason string) bool { return strings.HasPrefix(reason, "git push ") }
