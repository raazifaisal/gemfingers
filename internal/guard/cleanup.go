package guard

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// While the sandbox is active, some clean-up commands need no question: they
// stay inside the project, which a checkpoint holds, or inside the private
// $TMPDIR. This file knows a few exact forms of them, and it follows "cd" only
// where the result is certain. Everything else goes to the rules in check.go,
// which ask when in doubt.

const wholeProject = "the whole project folder"

// place says what a command reaches, from harmless to worst.
type place int

const (
	inside  place = iota // Below the project folder, or below $TMPDIR.
	unclear              // Outside, or not certain.
	above                // A folder that contains the project.
	whole                // The project folder, or everything in it.
)

func (p place) String() string {
	if p == above {
		return "a folder that contains " + wholeProject
	}
	return wholeProject
}

// cleanup follows the commands of one line.
type cleanup struct {
	project string // Canonical.
	tmp     string // Canonical.
	moves   bool   // Some part of the line can change the folder.
	state
	outer []state // One for each open "(".

	loss *Loss // For Judge, else nil: what the line takes away.
	busy bool  // With loss: a command so far can change what the project ignores.
}

type state struct {
	dirs    []string        // Where the next command can run. Empty: not known.
	failed  []string        // Where it runs if a cd of this "&&" list has failed.
	perhaps bool            // After "||", a command may not run at all.
	made    map[string]bool // Variables with the name of a new mktemp folder.
}

func newCleanup(command, workspace, sandboxHome string) *cleanup {
	project := pathid.Canonical(workspace)
	return &cleanup{
		project: project,
		tmp:     pathid.Canonical(filepath.Join(filepath.Dir(sandboxHome), "tmp")),
		moves:   changesFolder.MatchString(command),
		state:   state{dirs: []string{project}, made: map[string]bool{}},
	}
}

// without replaces each harmless clean-up command by "true", and returns the
// rest for the other rules. A reason means that the project itself is at stake.
func (c *cleanup) without(command string) (rest, reason string) {
	parts, ok := splitParts(command)
	if !ok || !followable(parts) || c.loss != nil && patternsChange(parts) {
		return command, ""
	}
	var out strings.Builder
	done := 0
	for i, p := range parts {
		if p.op != "" {
			c.operator(p.op)
			continue
		}
		harmless, reason := c.command(parts, i)
		if reason != "" {
			return "", reason
		}
		if harmless {
			before := p.words[:len(p.words)-len(plainWords(p.words))] // Such as "then".
			out.WriteString(command[done:p.start] + strings.Join(append(slices.Clone(before), "true"), " "))
			done = p.end
		}
		if c.loss != nil {
			c.noteBusy(p)
		}
	}
	return out.String() + command[done:], ""
}

var (
	// reserved words can stand in front of a command.
	reserved = setOf("noglob", "nocorrect", "coproc", "if", "then", "elif", "else", "while", "until", "do", "for", "case", "select", "repeat", "{", "}", "!", "time", "fi", "done", "esac")
	// With one of these, a line can do something else than its words say: they
	// run hidden text, change the folder or the meaning of a name, or put another
	// folder in the place of a known one.
	hidden = setOf("alias", "autoload", "builtin", "chdir", "command", "emulate", "enable", "eval", "exec", "function", "hash",
		"ln", "mv", "popd", "pushd", "source", "trap", "zmodload")
	// These variables decide where the paths of a line lead.
	fixedVariables = []string{"CDPATH", "cdpath", "IFS", "PWD", "TMPDIR"}
)

// followable reports whether the folder of every command can be worked out.
func followable(parts []part) bool {
	moves, compound := false, false
	for _, p := range parts {
		if words := plainWords(p.words); len(words) > 0 {
			name, _, assignment := strings.Cut(words[0], "=")
			if name == "." || strings.ContainsAny(name, "$`") && !(assignment && isIdentifier(name)) {
				return false
			}
		}
		for i, word := range p.words {
			switch {
			case has(hidden, word):
				return false
			case word == "cd":
				if i != 0 || len(p.words) != 2 {
					return false
				}
				moves = true
			}
		}
		compound = compound || len(p.words) > 0 && has(reserved, p.words[0])
	}
	if moves && compound { // A loop comes back to its first command in another folder.
		return false
	}
	return !slices.ContainsFunc(fixedVariables, func(name string) bool { return mentions(parts, name) > 0 })
}

// plainWords is the command without the reserved words in front of it.
func plainWords(words []string) []string {
	for len(words) > 0 && has(reserved, words[0]) {
		words = words[1:]
	}
	return words
}

// mentions counts the words that can set a variable. Its use as $NAME is not one.
func mentions(parts []part, name string) int {
	count := 0
	for _, p := range parts {
		for _, word := range p.words {
			if rest, ok := strings.CutPrefix(word, name); ok && (rest == "" || strings.ContainsRune("=+[", rune(rest[0]))) {
				count++
			}
		}
	}
	return count
}

func (c *cleanup) operator(op string) {
	switch op {
	case "(":
		c.outer = append(c.outer, c.state)
		c.made = maps.Clone(c.made)
	case ")":
		c.state = c.outer[len(c.outer)-1]
		c.outer = c.outer[:len(c.outer)-1]
	case ";", "&", "||":
		if len(c.dirs) > 0 {
			c.dirs = unique(c.dirs, c.failed)
		}
		c.failed, c.perhaps = nil, op == "||"
	}
}

// command judges one command and follows what it changes for the next ones.
func (c *cleanup) command(parts []part, i int) (harmless bool, reason string) {
	words := plainWords(parts[i].words)
	if len(words) == 0 {
		return false, ""
	}
	if words[0] == "cd" { // Not /usr/bin/cd, which changes nothing.
		c.cd(words[1], piped(parts, i))
		return false, ""
	}
	switch args := words[1:]; path.Base(words[0]) {
	case "rm":
		harmless, reason = c.rm(args)
		if c.loss != nil && reason == "" {
			harmless = c.takes(args)
		}
	case "git":
		harmless = c.loss != nil && c.git(args)
	case "chmod":
		harmless, reason = c.chmod(args)
	case "find":
		harmless, reason = c.find(args)
	default:
		name, value, _ := strings.Cut(words[0], "=")
		if len(words) == 1 && isIdentifier(name) && (value == "$(mktemp -d)" || value == "$(mktemp)") && mentions(parts, name) == 1 {
			c.made[name] = true
		}
	}
	if secret, err := sensitiveWords(words, c.project); secret != "" || err != nil {
		harmless = false
	}
	name := path.Base(words[0])
	if c.loss != nil && name != "rm" && slices.ContainsFunc(words, StartsPrograms) {
		harmless = false
	}
	whole := len(words) == len(parts[i].words) || c.loss != nil && (name == "rm" || name == "git")
	return harmless && whole && !parts[i].toFile, reason
}

// piped reports whether the command runs beside others, in a shell of its own.
func piped(parts []part, i int) bool {
	return i > 0 && parts[i-1].op == "|" || i+1 < len(parts) && (parts[i+1].op == "|" || parts[i+1].op == "&")
}

func (c *cleanup) cd(word string, piped bool) {
	var next []string
	for _, dir := range c.dirs {
		target, ok := c.folder(word, dir)
		if !ok {
			c.dirs = nil
			return
		}
		next = append(next, target)
	}
	c.failed = unique(c.failed, c.dirs)
	if piped || c.perhaps {
		next = append(next, c.dirs...)
	}
	c.dirs = unique(next)
}

// unique joins lists of folders. Without it, each cd of a line doubles them.
func unique(lists ...[]string) []string {
	all := slices.Concat(lists...)
	slices.Sort(all)
	return slices.Compact(all)
}

// folder is where cd goes. It must exist now, in the project or in $TMPDIR.
func (c *cleanup) folder(word, dir string) (string, bool) {
	if word == "" || strings.ContainsAny(word, "*?[]{}~=") || strings.ContainsAny(word[:1], "-+") || slices.Contains(strings.Split(word, "/"), "..") {
		return "", false
	}
	base, rest, ok := c.base(word, dir)
	if !ok {
		return "", false
	}
	target := pathid.Canonical(filepath.Join(base, rest))
	info, err := os.Stat(target)
	known := target == c.project || target == c.tmp || c.below(target)
	return target, err == nil && info.IsDir() && known
}

func (c *cleanup) below(target string) bool {
	return pathid.Within(target, c.project) || pathid.Within(target, c.tmp)
}

var tmpVariable = regexp.MustCompile(`^(\$TMPDIR|\$\{TMPDIR(:?-[^{}$]*)?\})(/|$)`)

// base splits a word into the folder where it starts and the rest.
func (c *cleanup) base(word, dir string) (base, rest string, ok bool) {
	switch {
	case tmpVariable.MatchString(word):
		base, rest = c.tmp, word[len(strings.TrimSuffix(tmpVariable.FindString(word), "/")):]
	case word == "$PWD" || word == "${PWD}" || strings.HasPrefix(word, "$PWD/") || strings.HasPrefix(word, "${PWD}/"):
		_, rest, _ = strings.Cut(word, "/")
		base, rest = dir, "/"+rest
	case strings.HasPrefix(word, "/"):
		base, rest = "/", word
	default:
		base, rest = dir, word
	}
	if base == "" || rest != "" && strings.ContainsAny(rest[:1], "~=") || strings.ContainsAny(rest, "$`") {
		return "", "", false
	}
	return base, rest, true
}

// places is the worst place that one of the words can mean.
func (c *cleanup) places(words []string) place {
	worst := inside
	for _, word := range words {
		variants, err := expandBraces(word)
		if err != nil {
			return unclear
		}
		for _, variant := range variants {
			for _, dir := range c.possible() {
				worst = max(worst, c.place(variant, dir))
			}
		}
	}
	return worst
}

func (c *cleanup) possible() []string {
	if len(c.dirs) == 0 {
		return []string{""}
	}
	return c.dirs
}

func (c *cleanup) place(word, dir string) place {
	if name := strings.Trim(word, "${}"); c.made[name] && (word == "$"+name || word == "${"+name+"}") {
		return inside
	}
	base, rest, ok := c.base(word, dir)
	if !ok {
		return unclear
	}
	followed := strings.HasSuffix(rest, "/") // rm goes through a link only with this.
	names := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' })
	names = slices.DeleteFunc(names, func(name string) bool { return name == "." })
	everything := 0 // Levels of "*" at the end.
	for len(names) > 0 && matchesAll(names[len(names)-1]) {
		names, everything = names[:len(names)-1], everything+1
	}
	last := ""
	if everything == 0 && !followed && len(names) > 0 && names[len(names)-1] != ".." {
		names, last = names[:len(names)-1], names[len(names)-1]
	}
	folder := strings.Join(names, "/")
	if strings.ContainsAny(folder, "*?[") {
		return unclear
	}
	target := filepath.Join(pathid.Canonical(base+"/"+folder), last)
	switch {
	case pathid.MaybeSame(target, c.project):
		return whole
	case pathid.MaybeWithin(c.project, target):
		return above
	case everything > 1 || everything == 1 && followed: // Links below can lead anywhere.
		return unclear
	case c.below(target), target == c.tmp && everything == 1:
		return inside
	}
	return unclear
}

func (c *cleanup) rm(args []string) (bool, string) {
	if !hasFlag(args, "r", "recursive") {
		return false, ""
	}
	flags, targets := splitFlags(args)
	where := c.places(targets)
	if where >= above {
		return false, "recursive rm on " + where.String()
	}
	return where == inside && len(targets) > 0 && onlyFlags(flags, "rRfvdiI", "--recursive", "--force", "--verbose"), ""
}

const openPart = `([ugoa]*\+[rwxXst]*|[go]+[-=][rwxXst]*|[ugoa]*=rw[xX])`

var (
	// openModes leave the owner every right on files and folders.
	openModes = regexp.MustCompile(`^(0?7[0-7][0-7]|` + openPart + `(,` + openPart + `)*)$`)
	allModes  = regexp.MustCompile(`^(0?[0-7]{3}|[ugoa]*[-+=][rwxXst]*(,[ugoa]*[-+=][rwxXst]*)*)$`)
	fileModes = regexp.MustCompile(`^0?[67][0-7][0-7]$`)
)

func (c *cleanup) chmod(args []string) (bool, string) {
	flags, rest := splitFlags(args)
	if !hasFlag(args, "R", "recursive") || len(rest) < 2 {
		return false, ""
	}
	mode, where := rest[0], c.places(rest[1:])
	known := onlyFlags(flags, "RfvhP", "--recursive") && allModes.MatchString(mode)
	switch {
	case where == above, where == whole && !(known && openModes.MatchString(mode)):
		return false, "recursive chmod that can close " + where.String()
	}
	return known && where != unclear, ""
}

func splitFlags(args []string) (flags, rest []string) {
	for i, arg := range args {
		if arg == "--" {
			return flags, append(rest, args[i+1:]...)
		}
		if strings.HasPrefix(arg, "-") {
			flags = append(flags, arg)
		} else {
			rest = append(rest, arg)
		}
	}
	return flags, rest
}

func onlyFlags(flags []string, letters string, long ...string) bool {
	return !slices.ContainsFunc(flags, func(flag string) bool {
		return !slices.Contains(long, flag) && (len(flag) < 2 || strings.Trim(flag[1:], letters) != "")
	})
}

func (c *cleanup) find(args []string) (bool, string) {
	action := findAction(args)
	if action == "" {
		return false, ""
	}
	roots := findRoots(args)
	f := &finder{args: args}
	if len(args) > 0 && args[0] == roots[0] {
		f.args = args[len(roots):]
	}
	f.either(false)
	where := c.places(roots)
	// The folder where the search starts is searched for its own name too.
	for _, root := range roots {
		if where == whole && strings.Trim(root, "./") != "" && slices.ContainsFunc(f.names, func(name string) bool {
			hit, err := path.Match(strings.ToLower(name), strings.ToLower(filepath.Base(c.project)))
			return hit || err != nil
		}) {
			f.loose = true
		}
	}
	if where >= above && (f.odd || f.loose) {
		return false, "find " + action + " without a clear name filter on " + where.String()
	}
	return !f.odd && (where == inside || where == whole), ""
}

// findAction names the part of a find command that deletes or changes files.
func findAction(args []string) string {
	if contains(args, "-delete") {
		return "-delete"
	}
	for _, sub := range findExecCommands(args) {
		if has(findDangerous, path.Base(sub[0])) {
			return "-exec " + path.Base(sub[0])
		}
	}
	return ""
}

// finder reads the expression of a find command.
type finder struct {
	args  []string
	odd   bool     // It has something that this code does not know.
	loose bool     // A file without a name filter can be deleted.
	names []string // The name filters.
}

func (f *finder) next() string {
	if len(f.args) == 0 {
		f.odd = true
		return ""
	}
	word := f.args[0]
	f.args = f.args[1:]
	return word
}

func (f *finder) at(words ...string) bool {
	return len(f.args) > 0 && slices.Contains(words, f.args[0])
}

// either reads alternatives (-o). named says that a name filter comes before
// them. It reports whether each of them has one.
func (f *finder) either(named bool) bool {
	all := f.both(named)
	for f.at("-o", "-or") {
		f.next()
		all = f.both(named) && all
	}
	return all
}

// both reads tests and actions that find runs one after the other, for as long
// as they are true.
func (f *finder) both(named bool) bool {
	files := false // Only normal files get here.
	for len(f.args) > 0 && !f.odd && !f.at("-o", "-or", ")") {
		switch word := f.next(); word {
		case "(":
			named = f.either(named)
			f.odd = f.odd || f.next() != ")"
		case "!", "-not":
			f.test(f.next())
		case "-a", "-and":
		case "-delete":
			f.loose = f.loose || !named
		case "-exec":
			f.exec(named, files)
		default:
			value := f.test(word)
			files = files || word == "-type" && value == "f"
			if word == "-name" || word == "-iname" {
				f.names = append(f.names, value)
				named = named || realName(value)
			}
		}
	}
	return named
}

// test reads the value of one test. Tests only leave files out.
func (f *finder) test(word string) string {
	switch word {
	case "-empty", "-print", "-print0", "-prune", "-depth":
		return ""
	case "-name", "-iname", "-type", "-maxdepth", "-mindepth", "-path", "-mtime", "-mmin", "-newer", "-size":
		value := f.next()
		f.odd = f.odd || strings.ContainsAny(value, "$`")
		return value
	}
	f.odd = true
	return ""
}

func (f *finder) exec(named, files bool) {
	var words []string
	for !f.odd && !f.at(";", "+") {
		words = append(words, f.next())
	}
	f.next()
	if len(words) < 2 || words[len(words)-1] != "{}" {
		f.odd = true
		return
	}
	switch args := words[1 : len(words)-1]; words[0] {
	case "rm":
		f.odd = f.odd || !onlyFlags(args, "rRfvd")
		f.loose = f.loose || !named
	case "chmod":
		f.odd = f.odd || len(args) != 1 || !openModes.MatchString(args[0]) && !(files && fileModes.MatchString(args[0]))
	default:
		f.odd = true
	}
}

var (
	nameSets = regexp.MustCompile(`\[[^\]]*\]`)
	nameText = regexp.MustCompile(`[^*?]{2,}`)
)

// realName reports whether a name filter leaves most files out. It needs two
// letters or signs in a row, one of them a letter or a digit: "*" and "*.*" do
// not count, "*.o" does.
func realName(pattern string) bool {
	if strings.ContainsAny(pattern, "$`\\") {
		return false
	}
	return slices.ContainsFunc(nameText.FindAllString(nameSets.ReplaceAllString(pattern, "*"), -1), func(text string) bool {
		return strings.Trim(text, ".-_ ") != ""
	})
}
