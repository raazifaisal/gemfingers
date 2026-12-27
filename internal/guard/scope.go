package guard

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/pathid"
)

// scope is where a command runs. All rules in check.go get their answer about a
// target from danger, also for commands inside "bash -c", xargs, find -exec, a
// here document, or a function.
type scope struct {
	workspace string
	sandbox   *cleanup // Nil when the sandbox is off.
	strict    bool     // For Judge: see strictReason.
}

// danger names the dangerous place that a target can be, or "".
func (w scope) danger(target string) string {
	if w.sandbox != nil {
		if place := w.sandbox.reaches(target); place != "" {
			return place
		}
	}
	if isDangerousPath(target, w.workspace) {
		return topOrHome
	}
	return ""
}

// changesFolder finds everything after which a relative path can start in
// another folder. It also looks into quotes, because they can hold a script.
var changesFolder = regexp.MustCompile(`(^|[^\w.-])(cd|chdir|pushd|popd)($|[^\w.-])|(^|\s)(-C|--chdir|-execdir|-okdir)`)

// commandOutput finds a target, or a folder in it, that is the output of another
// command. A name such as "dist-$(date)" is clear enough. The rules split an
// unquoted "$(", so that only its "$" is left.
var commandOutput = regexp.MustCompile("(^|[^\\w-])(\\$\\(|\\$$|`)")

// reaches says how a target can hit the project itself: by its path, by a
// pattern, or from a folder that is not known. The sandbox lets a command change
// the project, so the rules for top-level folders are not enough here.
func (c *cleanup) reaches(target string) string {
	if commandOutput.MatchString(target) {
		return topOrHome // DestructiveReason adds "or not clear".
	}
	if c.moves {
		for _, pwd := range []string{"$PWD/", "${PWD}/"} {
			target = strings.TrimPrefix(target, pwd)
		}
		if strings.Contains(target, "PWD") {
			return topOrHome
		}
	} else if full, ok := expandKnownParams(target, c.project); ok {
		target = full
	}
	if c.moves && !strings.HasPrefix(target, "/") {
		names := folders(path.Clean(target))
		switch {
		case c.named(names, true):
			return wholeProject
		case !slices.ContainsFunc(names, func(name string) bool { return name != "**" && !matchesAll(name) }),
			c.place(target, c.project) >= above: // Such as "*", or a link to the project.
			return topOrHome
		}
		return ""
	}
	if place := c.place(target, c.project); place >= above {
		return place.String()
	}
	if !strings.HasPrefix(target, "/") {
		target = c.project + "/" + target
	}
	// Only the part before the first pattern can go through links.
	target = path.Clean(target)
	if first := strings.IndexAny(target, "*?["); first > 0 {
		end := strings.LastIndexByte(target[:first], '/')
		target = pathid.Canonical(target[:end+1]) + target[end:]
	}
	if c.named(folders(target), false) {
		return wholeProject
	}
	return ""
}

// named compares the names in a target with the path of the project. It reports
// whether the target can be the project or a folder above it. From an unknown
// folder, the target can start at each folder of that path.
func (c *cleanup) named(names []string, anywhere bool) bool {
	for anywhere && len(names) > 0 && names[0] == ".." {
		names = names[1:]
	}
	for len(names) > 0 && matchesAll(names[len(names)-1]) {
		names = names[:len(names)-1]
	}
	project := folders(c.project)
	for start := range project {
		if len(names) > 0 && matchNames(names, project[start:]) {
			return true
		}
		if !anywhere {
			break
		}
	}
	return false
}

func folders(dir string) []string {
	return strings.FieldsFunc(filepath.ToSlash(pathid.Key(dir)), func(r rune) bool { return r == '/' })
}

func matchNames(patterns, names []string) bool {
	if len(patterns) > len(names) {
		return false
	}
	for i, pattern := range patterns {
		if hit, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), names[i]); !hit && err == nil {
			return false
		}
	}
	return true
}

// matchesAll reports whether a pattern has no letter or digit that a name must
// have, such as "*", "[a-z]*", or "*.*". Names that start with a dot are few, so
// ".*" does not count.
func matchesAll(pattern string) bool {
	text := nameSets.ReplaceAllString(pattern, "*")
	return strings.ContainsAny(text, "*?") && text[0] != '.' && strings.Trim(text, "*?.") == ""
}
