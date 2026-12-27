package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// The owner is asked only when a checkpoint cannot bring the result back. This
// file reads from a command line what it takes away from the project. The store
// of the checkpoints knows whether it holds that. A form that is not read here
// asks, because nobody can say what is lost.
//
// This is a question for the owner and not a wall: a program can delete a file
// without its name in the command line. The sandbox is the wall.

// Loss is what a command line takes away from the project.
type Loss struct {
	Files []string // What rm names: absolute, with all links but the last one followed.
	Git   []GitLoss
}

// GitLoss is a git command that throws work away.
type GitLoss struct {
	What    string   // Such as "git reset --hard".
	Dirs    []string // Where it can run. Absolute.
	Clean   bool     // It deletes files that Git does not know, and not changes in the others.
	Rules   bool     // With Clean: a command before it can change what the project ignores.
	History bool     // Only commits or stashes are at stake.
}

func (l Loss) Empty() bool { return len(l.Files)+len(l.Git) == 0 }

const maxTargets = 10_000 // For the patterns of one line.

// Judge returns a reason when the owner must be asked in any case, and otherwise
// what the command takes away. For the parameters see DestructiveReason. Without
// a sandbox the old rules count, so there is never a loss.
func Judge(command, workspace, sandboxHome string) (reason string, loss Loss) {
	return judge(command, workspace, sandboxHome, false)
}

// JudgeInput is Judge for text that goes into a running program, which can be a
// shell. Nobody knows in which folder it is by now, so every loss asks.
func JudgeInput(text, workspace, sandboxHome string) string {
	reason, loss := judge(text, workspace, sandboxHome, true)
	if reason == "" && !loss.Empty() {
		reason = "it can delete files or throw work away, and it goes into a running program"
	}
	return reason
}

func judge(command, workspace, sandboxHome string, anywhere bool) (reason string, loss Loss) {
	if workspace == "" || sandboxHome == "" {
		return destructive(command, 0, scope{workspace: workspace, strict: true}), loss
	}
	c := newCleanup(command, workspace, sandboxHome)
	c.loss = &loss
	if anywhere {
		c.dirs = nil
	}
	reason = c.judge(command, scope{workspace: workspace, sandbox: c, strict: true})
	return reason, loss
}

// strictReason has the rules that only Judge adds to those of check.go.
func strictReason(name string, args []string, where scope) string {
	switch {
	case !where.strict || where.sandbox == nil:
	case name == "rm":
		return "rm with targets that the server cannot compare with the checkpoint"
	}
	return ""
}

func strictGitReason(sub string, tail []string, where scope) string {
	if !where.strict {
		return ""
	}
	switch {
	case sub == "push", sub == "send-pack", (sub == "subtree" || sub == "lfs") && contains(tail, "push"), sub == "svn" && contains(tail, "dcommit"):
		return "git push sends the project to another computer"
	}
	if loss, _ := gitLoss(append([]string{sub}, tail...)); loss != nil && where.sandbox != nil {
		return loss.What + " can throw work away, and the server cannot compare this form with the checkpoint"
	}
	return ""
}

// changesPatterns are the shell commands after which "*" can mean something else.
var changesPatterns = setOf("setopt", "unsetopt", "shopt")

func patternsChange(parts []part) bool {
	return slices.ContainsFunc(parts, func(p part) bool {
		return slices.ContainsFunc(p.words, func(word string) bool { return has(changesPatterns, word) }) ||
			contains(p.words, "set") && strings.Contains(strings.ToLower(strings.Join(p.words, " ")), "glob")
	})
}

// takes notes what rm deletes. It reports false when it cannot tell.
func (c *cleanup) takes(args []string) bool {
	flags, words := splitFlags(args)
	if !onlyFlags(flags, "rRfvdiI", "--recursive", "--force", "--verbose") {
		return false
	}
	recursive := hasFlag(flags, "r", "recursive")
	for _, word := range words {
		variants, err := expandBraces(word)
		if err != nil {
			return false
		}
		for _, variant := range variants {
			for _, dir := range c.possible() {
				found, ok := c.targets(variant, dir)
				if !ok || len(c.loss.Files)+len(found) > maxTargets {
					return false
				}
				for _, file := range found {
					info, err := os.Lstat(file)
					switch {
					case errors.Is(err, fs.ErrNotExist): // Nothing is there that can be lost.
					case err != nil:
						return false
					case !info.IsDir() || recursive: // Without -r, rm keeps folders.
						c.loss.Files = append(c.loss.Files, file)
					}
				}
			}
		}
	}
	return true
}

// unlikeGo finds the patterns that a shell reads in another way than Go: folders
// of any depth, classes such as [[:alpha:]], and ranges such as {1..3}.
var unlikeGo = regexp.MustCompile(`\*\*|\[[:.=]|[{}]`)

// targets lists what one word of rm means in one folder. Everything must be in
// the project, or in $TMPDIR, which is private and not in the list.
func (c *cleanup) targets(word, dir string) (list []string, ok bool) {
	if name := strings.Trim(word, "${}"); c.made[name] && (word == "$"+name || word == "${"+name+"}") {
		return nil, true
	}
	base, rest, ok := c.base(word, dir)
	if !ok || unlikeGo.MatchString(rest) {
		return nil, false
	}
	names := slices.DeleteFunc(strings.Split(rest, "/"), func(name string) bool { return name == "" || name == "." })
	first := slices.IndexFunc(names, func(name string) bool { return strings.ContainsAny(name, "*?[") })
	fixed, open := names, []string(nil)
	if first >= 0 {
		fixed, open = names[:first], names[first:]
	}
	if slices.Contains(open, "..") {
		return nil, false
	}
	found := []string{strings.TrimSuffix(base, "/") + "/" + strings.Join(names, "/")} // A name can also hold a "[" itself.
	if first >= 0 {
		root := pathid.Canonical(base + "/" + strings.Join(fixed, "/"))
		literal := strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(root)
		more, err := filepath.Glob(literal + "/" + strings.ReplaceAll(strings.Join(open, "/"), "[!", "[^"))
		if err != nil || len(more) > maxTargets {
			return nil, false
		}
		found = append(more, root+"/"+strings.Join(open, "/"))
	}
	followed := strings.HasSuffix(rest, "/") || len(names) == 0 || names[len(names)-1] == ".."
	for _, file := range found {
		if followed { // Only then rm goes through a link.
			file = pathid.Canonical(file)
		} else {
			at := strings.LastIndexByte(file, '/')
			file = filepath.Join(pathid.Canonical(file[:at+1]), file[at+1:])
		}
		switch {
		case pathid.Within(file, c.project) && !pathid.MaybeSame(file, c.project):
			list = append(list, file)
		case !pathid.Within(file, c.tmp):
			return nil, false
		}
	}
	return list, true
}

// git notes what a git command throws away. It reports false when the other
// rules must look at it, also because nothing is lost.
func (c *cleanup) git(args []string) bool {
	loss, plain := gitLoss(args)
	if loss == nil || !plain || len(c.dirs) == 0 || slices.ContainsFunc(args, StartsPrograms) {
		return false
	}
	for _, dir := range c.dirs {
		if dir != c.project && !pathid.Within(dir, c.project) {
			return false
		}
	}
	loss.Dirs, loss.Rules = slices.Clone(c.dirs), loss.Clean && c.busy
	c.loss.Git = append(c.loss.Git, *loss)
	return true
}

// quiet commands change no file that says what the project ignores.
var quiet = setOf("cd", "echo", "false", "git add", "git clean", "git diff", "git log", "git status", "ls", "printf", "pwd", "set", "true")

func (c *cleanup) noteBusy(p part) {
	words := plainWords(p.words)
	name := strings.Join(words[:min(1, len(words))], "")
	if name == "git" && len(words) > 1 {
		name += " " + words[1]
	}
	c.busy = c.busy || p.toFile || !has(quiet, name)
}

// gitLoss reads what a git command throws away: nil for nothing. plain is false
// when it can work on another folder, or on more than the one repository.
func gitLoss(args []string) (loss *GitLoss, plain bool) {
	args, plain = gitSubcommand(args)
	if len(args) == 0 {
		return nil, plain
	}
	letters, long := "", map[string]bool{}
	for _, arg := range args[1:] {
		if arg == "--" {
			break
		}
		if name, ok := strings.CutPrefix(arg, "--"); ok {
			name, _, _ = strings.Cut(name, "=")
			long[name] = true
			plain = plain && !strings.HasPrefix("recurse-submodules", name)
		} else if strings.HasPrefix(arg, "-") {
			letters += arg[1:]
		}
	}
	first := ""
	if len(args) > 1 {
		first = args[1]
	}
	is := func(short, name string) bool {
		return short != "" && strings.Contains(letters, short) || name != "" && slices.ContainsFunc(longNames(long), func(given string) bool {
			return len(given) > 1 && strings.HasPrefix(name, given) // Git takes the start of a long flag too.
		})
	}
	loss = &GitLoss{What: "git " + args[0]}
	switch args[0] {
	case "reset":
		if !is("", "hard") {
			return nil, plain
		}
		loss.What = "git reset --hard"
	case "restore":
	case "checkout":
		if (is("b", "") || is("B", "") || is("", "orphan")) && !is("f", "force") {
			return nil, plain
		}
	case "rm":
		if !is("f", "force") || is("", "cached") {
			return nil, plain
		}
	case "switch":
		if !is("f", "force") && !is("", "discard-changes") {
			return nil, plain
		}
	case "clean":
		if is("n", "dry-run") { // Without -f, a setting decides whether Git deletes.
			return nil, plain
		}
		loss.What, loss.Clean = "git clean", true
		plain = plain && !is("x", "") && !is("X", "") && !is("e", "exclude") && strings.Count(letters, "f")+len(long) < 2
	case "gc", "prune", "filter-branch", "filter-repo":
		loss.History = true
	case "stash", "reflog":
		if !contains([]string{"drop", "clear", "expire", "delete"}, first) {
			return nil, plain
		}
		loss.What, loss.History = loss.What+" "+first, true
	case "branch", "tag":
		if !is("D", "") && !is("d", "delete") {
			return nil, plain
		}
		loss.What, loss.History = loss.What+" -d", true
	default:
		return nil, plain
	}
	return loss, plain
}

// gitSubcommand leaves out the flags before the subcommand. plain as in gitLoss.
func gitSubcommand(args []string) (rest []string, plain bool) {
	plain = true
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if contains([]string{"--no-pager", "-P", "--no-optional-locks"}, args[0]) {
			args = args[1:]
			continue
		}
		plain = false
		if contains([]string{"-c", "-C", "--git-dir", "--work-tree", "--namespace"}, args[0]) && len(args) > 1 {
			args = args[1:]
		}
		args = args[1:]
	}
	return args, plain
}

func longNames(set map[string]bool) (names []string) {
	for name := range set {
		names = append(names, name)
	}
	return names
}
