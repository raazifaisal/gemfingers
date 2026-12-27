package guard

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// A checkpoint does not take each new line of a log at once. So before a command that
// can change such a file, it must take all of it. This file reads from a command line
// which files that can be. When in doubt it says yes, which costs one copy. But a
// command that only reads a log or adds to it must not cost a copy each time.
//
// As in loss.go: a program can change a file without its name in the command line, and
// nobody sees that here.

var (
	// lookers change none of the files that they name.
	lookers = setOf(":", "[", "[[", "basename", "break", "cat", "cd", "cksum", "cmp", "column", "comm", "continue", "cut", "date", "df", "diff",
		"dirname", "du", "echo", "egrep", "exit", "export", "false", "fgrep", "file", "grep", "head", "hexdump", "id", "jq", "kill", "less", "ls",
		"lsof", "md5", "mkdir", "more", "nl", "od", "paste", "pgrep", "pkill", "print", "printf", "ps", "pwd", "read", "return", "rev", "rg", "seq",
		"set", "shasum", "sleep", "stat", "strings", "tac", "tail", "test", "touch", "tr", "true", "type", "uname", "unset", "wait", "wc", "which", "zcat", "zgrep")
	gitLookers = setOf("add", "blame", "commit", "diff", "log", "ls-files", "show", "status")
	// gitOthers can name a file or folder by accident, but change no file of the project.
	gitOthers = setOf("branch", "cat-file", "check-ignore", "config", "describe", "fetch", "for-each-ref", "gc", "grep", "help", "init", "ls-remote", "ls-tree",
		"merge-base", "prune", "push", "reflog", "remote", "rev-list", "rev-parse", "shortlog", "show-ref", "tag", "version")
	// writers put something in the place of the files that they name, also when the
	// name is only a folder or not clear.
	writers = setOf("cp", "dd", "ditto", "install", "ln", "mv", "rm", "shred", "srm", "tee", "truncate", "unlink")
	// unnamed ones do not say in the line which files they change.
	unnamed = setOf("bsdtar", "cpio", "find", "patch", "rsync", "tar", "unzip")

	// runners take words that are the name of a task and not of a folder.
	runners = setOf("bun", "cargo", "docker", "go", "make", "npm", "pnpm", "yarn")
	task    = regexp.MustCompile(`^[\w:-]+$`)

	awkWrites = regexp.MustCompile(`[>|]|system|inplace`)
	sedWrites = regexp.MustCompile(`w\s`)
)

type overwrites struct {
	root  string   // Of the project. Canonical.
	any   bool     // It can be any file.
	words []string // What the commands name that can change a file.
	wide  []string // The same for writers.
	texts []string // Code, and other text that is not a path.
}

// Overwrites tells for an absolute path in the project if a command line can change
// more in this file than add to its end.
func Overwrites(command, workspace string) func(file string) bool {
	o := &overwrites{root: pathid.Canonical(workspace)}
	o.line(command, 0)
	return o.reaches
}

func (o *overwrites) line(command string, depth int) {
	rest, docs := splitHereDocs(command)
	parts, ok := splitParts(rest)
	inner, err := extractSubs(rest)
	if !ok || err != nil || depth > maxDepth {
		o.any = true
		return
	}
	reads := true
	for _, p := range parts {
		reads = o.command(p, depth) && reads
	}
	for _, doc := range docs {
		if !reads {
			o.texts = append(o.texts, doc.text)
		}
		if runsAShell.MatchString(rest) {
			inner = append(inner, doc.text)
		} else if !doc.plain { // Quotes do not stop $(…) here.
			more, err := extractSubs(strings.NewReplacer("'", "", `"`, "").Replace(doc.text))
			o.any = o.any || err != nil
			inner = append(inner, more...)
		}
	}
	for _, command := range inner {
		o.line(command, depth+1)
	}
}

// command notes what one command can change. It reports true for one that only reads,
// apart from its redirects.
func (o *overwrites) command(p part, depth int) bool {
	for _, target := range p.over {
		o.any = o.any || unclearWord(target) || strings.HasPrefix(target, "!") // In zsh, ">! file" is ">| file".
		o.words = append(o.words, target)
	}
	words, extra, xargs, _, set, _, _ := stripWrappers(plainWords(p.words))
	for _, value := range set {
		if !strings.HasPrefix(value, "$(") { // Else line reads what is in it.
			o.words = append(o.words, value)
		}
	}
	o.any = o.any || len(extra) > 0
	if len(words) == 0 {
		return true
	}
	name, args := path.Base(words[0]), words[1:]
	script, _ := splitShell(name, args)
	edits := (name == "sed" || name == "perl") && slices.ContainsFunc(args, func(arg string) bool {
		return strings.HasPrefix(arg, "--in-place") || strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "i")
	})
	switch {
	case onlyReads(name, args) && !edits:
		return true
	case xargs, has(unnamed, name), name == "git" && losesFiles(args), unclearWord(words[0]):
		o.any = true
	case script != "" && (name == "eval" || has(shells, name)):
		o.line(script, depth+1)
	case has(shells, name) && !slices.ContainsFunc(args, func(arg string) bool { return !strings.HasPrefix(arg, "-") }):
		o.any = true // The script comes from its input.
	case has(writers, name) || edits:
		o.any = o.any || slices.ContainsFunc(args, unclearWord)
		o.wide = append(o.wide, args...)
	}
	for _, arg := range args {
		if has(runners, name) && task.MatchString(arg) {
			o.texts = append(o.texts, arg)
			continue
		}
		if strings.ContainsAny(arg, "'\"(\n") {
			o.texts = append(o.texts, arg)
		}
		o.words = append(o.words, arg)
	}
	return false
}

// unclearWord reports a word that can be any name, but not one in $TMPDIR.
func unclearWord(word string) bool {
	return strings.ContainsAny(tmpVariable.ReplaceAllString(word, ""), "$`")
}

// losesFiles reports whether a git command can put something else in the place of files
// that it does not name. That is more than gitLoss knows, which decides about questions.
func losesFiles(args []string) bool {
	if loss, _ := gitLoss(args); loss != nil && !loss.History {
		return true
	}
	args, _ = gitSubcommand(args)
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "checkout", "clean", "rm", "switch":
		return false
	case "reset":
		for _, arg := range args[1:] {
			if arg == "--" {
				break
			}
			if len(arg) > 2 && (strings.HasPrefix("--merge", arg) || strings.HasPrefix("--keep", arg)) {
				return true
			}
		}
		return false
	case "stash":
		return len(args) == 1 || !contains([]string{"apply", "branch", "clear", "drop", "list", "pop", "show"}, args[1])
	}
	return !has(gitLookers, args[0]) && !has(gitOthers, args[0])
}

func onlyReads(name string, args []string) bool {
	some := func(fits func(arg string) bool) bool { return slices.ContainsFunc(args, fits) }
	flag := func(letter, long string) bool {
		return some(func(arg string) bool {
			return strings.HasPrefix(arg, long) || strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, letter)
		})
	}
	switch name {
	case "tee":
		return flag("a", "--append")
	case "sort":
		return !flag("o", "--o")
	case "uniq": // A second name is its output.
		return len(args) == 0 || len(args) == 1 && strings.HasPrefix(args[0], "-")
	case "sed":
		return !some(sedWrites.MatchString)
	case "awk", "gawk":
		return !some(awkWrites.MatchString)
	case "find":
		return !some(func(arg string) bool { return arg == "-delete" || arg == "-fls" || strings.HasPrefix(arg, "-fprint") }) &&
			!slices.ContainsFunc(findExecCommands(args), func(sub []string) bool { return !onlyReads(path.Base(sub[0]), sub[1:]) })
	case "git":
		if len(args) > 0 && args[0] == "--no-pager" {
			args = args[1:]
		}
		return len(args) > 0 && has(gitLookers, args[0]) && !flag("\x00", "--output")
	}
	return has(lookers, name)
}

func (o *overwrites) reaches(file string) bool {
	if o.any {
		return true
	}
	base := pathid.Key(filepath.Base(file))
	var dirs []string // The folder of the command is not known. Mostly it is one of these.
	for dir := filepath.Dir(file); pathid.MaybeSame(dir, o.root) || pathid.MaybeWithin(dir, o.root); dir = filepath.Dir(dir) {
		dirs = append(dirs, dir)
	}
	return slices.ContainsFunc(o.texts, func(text string) bool { return o.inCode(text, base, dirs) }) ||
		slices.ContainsFunc(o.words, func(word string) bool { return o.names(word, file, base, dirs, false) }) ||
		slices.ContainsFunc(o.wide, func(word string) bool { return o.names(word, file, base, dirs, true) })
}

// inCode looks for the file in code: by its name, by its ending as in *.log or '.log', or by a
// folder that it is in, right after a quote.
func (o *overwrites) inCode(text, base string, dirs []string) bool {
	text = strings.NewReplacer("../", "", "./", "").Replace(pathid.Key(text))
	if ext := path.Ext(base); strings.Contains(text, base) || ext != "" && regexp.MustCompile(`\*`+regexp.QuoteMeta(ext)+`|['"]`+regexp.QuoteMeta(ext)+`['"]`).MatchString(text) {
		return true
	}
	return slices.ContainsFunc(dirs, func(dir string) bool {
		name, err := filepath.Rel(o.root, dir)
		return err == nil && name != "." && regexp.MustCompile(`['"]`+regexp.QuoteMeta(pathid.Key(name))+`['"/]`).MatchString(text)
	})
}

// names reports whether a word can mean the file or a folder that it is in. Only with
// wide, "." and the folder of the project count: many programs that only read get them.
func (o *overwrites) names(word, file, base string, dirs []string, wide bool) bool {
	variants, err := expandBraces(word)
	if err != nil {
		return true
	}
	if _, value, ok := strings.Cut(word, "="); ok { // As in --dir=logs.
		variants = append(variants, value)
	}
	at := func(name string, fits func(full string) bool) bool {
		return slices.ContainsFunc(dirs, func(dir string) bool {
			if filepath.IsAbs(name) {
				dir = ""
			}
			return fits(pathid.Canonical(filepath.Join(dir, name)))
		})
	}
	for _, variant := range variants {
		if strings.Contains(pathid.Key(variant), base) {
			return true
		}
		if variant == "" || len(variant) > 1024 || strings.Contains(variant, "\n") { // A text and not a path.
			continue
		}
		for len(variant) > 3 && strings.HasPrefix(variant, "../") { // From any other folder.
			variant = variant[3:]
		}
		first := strings.IndexAny(variant, "*?[")
		if first < 0 {
			if last := path.Base(path.Clean(variant)); !wide && (last == "." || last == "..") {
				continue
			}
			if at(variant, func(full string) bool {
				return pathid.MaybeSame(full, file) || pathid.MaybeWithin(file, full) && (wide || pathid.MaybeWithin(full, o.root))
			}) {
				return true
			}
			continue
		}
		start := variant[:strings.LastIndexByte(variant[:first], '/')+1]
		if start != "" && !strings.Contains(start, "$") && !at(start, func(full string) bool { return pathid.MaybeWithin(file, full) }) {
			continue
		}
		pattern := strings.ReplaceAll(pathid.Key(path.Base(variant)), "[!", "[^")
		if fits, err := path.Match(pattern, base); fits || err != nil {
			return true
		}
		for _, dir := range dirs {
			if fits, _ := path.Match(pattern, pathid.Key(filepath.Base(dir))); fits && dir != o.root {
				return true
			}
		}
	}
	return false
}
