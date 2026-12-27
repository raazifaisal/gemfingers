package guard

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// StartsPrograms reports whether a path names a file that starts programs by
// itself: a hook of Git, a task of VS Code, or an .envrc. It can be relative, and
// it can have a pattern. package.json is not one of them: it changes all the time.
func StartsPrograms(file string) bool {
	names := strings.FieldsFunc(filepath.ToSlash(pathid.Key(file)), func(r rune) bool { return r == '/' })
	for i, name := range names {
		next, last := "", i+1 == len(names)
		if !last {
			next = names[i+1]
		}
		switch {
		case name == ".husky", name == ".githooks", name == ".git" && next == "hooks", last && names[i] == ".envrc":
			return true
		case name == ".vscode" && (last || couldBe(next, "tasks.json") || couldBe(next, "launch.json")):
			return true
		case last && strings.HasPrefix(name, ".") && couldBe(name, ".envrc"):
			return true
		}
	}
	return false
}

func couldBe(pattern, name string) bool {
	hit, err := path.Match(pattern, name)
	return hit || err != nil || strings.Contains(pattern, "[:")
}

// readers do not change a file that they get as an argument.
var readers = setOf("[", "[[", ".", "basename", "bat", "bash", "cat", "cksum", "cmp", "cut", "diff", "dirname", "du", "echo", "egrep", "eval", "export", "fgrep", "file",
	"grep", "head", "jq", "less", "ls", "md5", "md5sum", "more", "nl", "printf", "readlink", "realpath", "rg", "rm", "sh", "sha256sum", "shasum", "sort", "source",
	"stat", "tail", "test", "tree", "true", "type", "uniq", "wc", "which", "zsh")

var gitReaders = setOf("add", "blame", "check-ignore", "commit", "diff", "grep", "log", "ls-files", "show", "status")

// startersReason asks when a command writes to a file that starts programs, or
// gives its name to a program that can do so.
func startersReason(name string, args []string) string {
	reads := has(readers, name) || name == "find" && findAction(args) == ""
	if name == "sed" {
		reads = !slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "-i") || strings.HasPrefix(arg, "--in-place") })
	}
	if name == "git" {
		reads = slices.ContainsFunc(args[:min(1, len(args))], func(sub string) bool { return has(gitReaders, sub) })
	}
	for i := 0; i < len(args); i++ {
		word, writes := args[i], !reads
		if op := redirPrefix.FindString(word); op != "" {
			writes = strings.Contains(op, ">")
			if word = word[len(op):]; word == "" && i+1 < len(args) {
				i++
				word = args[i]
			}
		}
		if !writes {
			continue
		}
		variants, err := expandBraces(word)
		if err != nil {
			continue // The other rules ask.
		}
		for _, variant := range variants {
			_, value, _ := strings.Cut(variant, "=")
			for _, file := range []string{variant, value} {
				if file != "" && StartsPrograms(file) {
					return "a change of " + file + ", which starts programs by itself"
				}
			}
		}
	}
	return ""
}
