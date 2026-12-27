package runtime

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gemfingers/internal/toolerr"
)

const (
	maxRoleBytes  = 4 << 10
	maxRoleRules  = 10
	maxRolePlaces = 20
	maxMarks      = 3 // On one letter. More of them cover the lines around it.
)

// Role is a text that the owner has accepted, or a draft of one. The server
// applies the limits. The other lines are for Gemini.
type Role struct {
	RoleLimits
	UseWhen string
	// Text is written again from what the server has read, so the owner sees
	// exactly what holds: no line twice, no empty lines, nothing unknown.
	Text string
}

// The lines of a role, in the order in which they are written.
const (
	keyName     = "name"
	keyUseWhen  = "use when"
	keyLevel    = "level"
	keyTools    = "tools"
	keyFolders  = "folders"
	keyKeep     = "do not change"
	keyChecks   = "checks"
	keyComplete = "complete when"
	keyRules    = "rules"
)

var roleKeys = []string{keyName, keyUseWhen, keyLevel, keyTools, keyFolders, keyKeep, keyChecks, keyComplete, keyRules}

// RoleTools are the tools that a role can name.
var RoleTools = strings.Fields("read_file list_dir find_by_name grep_search code_outline git_history edit_file write_file " +
	"checkpoints run_command manage_task execute check workspace_context manage_plan role")

var roleName = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

func checkRoleName(name string) error {
	if !roleName.MatchString(name) || name == "none" {
		return toolerr.Newf("%q cannot be the name of a role. A name has 1 to 40 characters: a-z, 0-9, and \"-\". The name \"none\" stands for no role.", clip(name, 60))
	}
	return nil
}

// parseRole reads the text of a role. It refuses whatever the owner could miss.
func parseRole(text string) (Role, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n") // A text field of a browser sends these.
	if len(text) > maxRoleBytes {
		return Role{}, toolerr.Newf("The text of a role has at most %d bytes, and this one has %d.", maxRoleBytes, len(text))
	}
	if err := checkVisible(text); err != nil {
		return Role{}, err
	}
	values := map[string]string{}
	var rules []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		_, inRules := values[keyRules]
		if rule, ok := strings.CutPrefix(line, "- "); ok && inRules {
			rules = append(rules, rule)
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch _, twice := values[key]; {
		case !ok || !slices.Contains(roleKeys, key):
			return Role{}, toolerr.Newf("line %d is not a line of a role: %s. The lines are: %s: and below it one \"- \" line for each rule. All but name, use when, and level can be left out.",
				i+1, strconv.QuoteToASCII(clip(line, 80)), strings.Join(roleKeys, ": ..., "))
		case twice:
			return Role{}, toolerr.Newf("the role has two lines %q", key)
		case key == keyRules && value != "":
			return Role{}, toolerr.New("each rule needs its own line below \"rules:\", with \"- \" before it")
		case key != keyRules && value == "":
			return Role{}, toolerr.Newf("the line %q is empty. Fill it, or leave it out", key)
		}
		values[key] = value
	}
	if len(rules) > maxRoleRules {
		return Role{}, toolerr.Newf("a role has at most %d rules, and this one has %d", maxRoleRules, len(rules))
	}
	for _, key := range []string{keyName, keyUseWhen, keyLevel} {
		if values[key] == "" {
			return Role{}, toolerr.Newf("the line %q is missing", key+":")
		}
	}
	r := Role{UseWhen: values[keyUseWhen]}
	r.Name = values[keyName]
	err := checkRoleName(r.Name)
	if err != nil {
		return Role{}, err
	}
	if r.Level, err = ParseLevel(values[keyLevel]); err != nil {
		return Role{}, toolerr.New(err.Error())
	}
	for _, tool := range listed(values[keyTools]) {
		if !slices.Contains(RoleTools, tool) {
			return Role{}, toolerr.Newf("there is no tool %q. The tools are: %s. Without the line \"tools\", the role has all of them", tool, strings.Join(RoleTools, ", "))
		}
		r.Tools = append(r.Tools, tool)
	}
	if r.Folders, err = placesIn(keyFolders, values[keyFolders]); err != nil {
		return Role{}, err
	}
	if r.Keep, err = placesIn(keyKeep, values[keyKeep]); err != nil {
		return Role{}, err
	}

	values[keyLevel] = r.Level.String()
	for key, list := range map[string][]string{keyTools: r.Tools, keyFolders: r.Folders, keyKeep: r.Keep} {
		values[key] = strings.Join(list, ", ")
	}
	var out strings.Builder
	for _, key := range roleKeys {
		if value := values[key]; value != "" {
			out.WriteString(key + ": " + value + "\n")
		}
	}
	if len(rules) > 0 {
		out.WriteString(keyRules + ":\n- " + strings.Join(rules, "\n- ") + "\n")
	}
	r.Text = out.String()
	return r, nil
}

func listed(value string) []string {
	var out []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// placesIn reads folders and files. They are relative to the project.
func placesIn(key, value string) ([]string, error) {
	var out []string
	for _, item := range listed(value) {
		name := path.Clean(item)
		switch {
		case strings.ContainsAny(item, "*?\"`\\"):
			return nil, toolerr.Newf("%s in %q is a pattern or has quotes. Name each folder or file itself", item, key)
		case !filepath.IsLocal(name) || strings.HasPrefix(name, "~"):
			return nil, toolerr.Newf("%s in %q is outside the project. Paths of a role are relative to the project folder, such as src or docs/api", item, key)
		case name == ".":
			return nil, toolerr.Newf("%s in %q is the whole project. Leave the line out, or use the level look", item, key)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) > maxRolePlaces {
		return nil, toolerr.Newf("%q names %d places, and at most %d are possible", key, len(out), maxRolePlaces)
	}
	return out, nil
}

// checkVisible refuses characters that a page does not show, or that change how
// the text around them looks.
func checkVisible(text string) error {
	line, marks := 1, 0
	for i, c := range text {
		switch {
		case c == '\n':
			line++
		case c == utf8.RuneError && !strings.HasPrefix(text[i:], string(utf8.RuneError)):
			return toolerr.Newf("line %d of the role is not UTF-8 text", line)
		case c == '\t':
		case unseen(c) || unicode.Is(unicode.M, c) && marks == maxMarks:
			return toolerr.Newf("line %d of the role has the character U+%04X. The owner cannot see it as it is, so a role must not have it. Take it out", line, c)
		}
		if marks++; !unicode.Is(unicode.M, c) {
			marks = 0
		}
	}
	return nil
}

func unseen(c rune) bool {
	return !unicode.IsPrint(c) || unicode.In(c, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
		c == 0x2800 || c == 0x1D159 // Both print as an empty space.
}

// String says what the server applies, for the owner and for Gemini.
func (x RoleLimits) String() string {
	or := func(list []string, none string) string {
		if len(list) == 0 {
			return none
		}
		var out []string
		for _, item := range list {
			if ascii := strconv.QuoteToASCII(item); ascii != `"`+item+`"` { // Letters of another alphabet can look the same.
				item += " (" + ascii + ")"
			}
			out = append(out, item)
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprintf("level: %s; tools: %s; files change only in: %s; do not change: %s",
		x.Level, or(x.Tools, "all"), or(x.Folders, "the whole project"), or(x.Keep, "nothing named"))
}
