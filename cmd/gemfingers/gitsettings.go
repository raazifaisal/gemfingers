package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gemfingers/internal/watchlist"
)

const gitSettingsUsage = `Usage: gemfingers git-settings [--show] [folder ...]

Some Git settings of a project start programs, for example core.hooksPath. The
server removes such a setting when you have not accepted it, whoever set it, and
keeps its value. This command shows what was removed, and sets it again when you
type yes. What you accept counts for this repository and this value only.

Without a folder it takes the project that you are in, or else the one in
config.json. Your global settings (~/.gitconfig) are never touched. To end an
acceptance, remove the setting: git config --unset-all core.hooksPath

Flags:
`

func runGitSettings(args []string, in io.Reader, terminal bool, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("git-settings", flag.ContinueOnError)
	flags.SetOutput(errOut)
	show := flags.Bool("show", false, "Only show the removed and the accepted settings; accept nothing")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), gitSettingsUsage)
		flags.PrintDefaults()
	}
	folders, err := parseMixed(flags, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(folders) == 0 {
		folders = []string{knownProject()}
	}
	answers := bufio.NewReader(in) // One for all questions: it reads ahead.
	code := 0
	for i, folder := range folders {
		if i > 0 {
			fmt.Fprintln(out)
		}
		root, err := settingsFolder(folder)
		if err != nil {
			fmt.Fprintln(errOut, err)
			code = 1
			continue
		}
		code = max(code, gitSettingsOf(root, *show, answers, terminal, out, errOut))
	}
	return code
}

// settingsFolder also takes a name in the present folder. A folder that is not there
// is an error: "nothing was removed" would be a wrong answer to a typing mistake.
func settingsFolder(name string) (string, error) {
	if name != "" && !strings.HasPrefix(name, "~") {
		full, err := filepath.Abs(name)
		if err != nil {
			return "", err
		}
		if info, err := os.Stat(full); err != nil || !info.IsDir() {
			return "", fmt.Errorf("%s is not a folder", visible(full))
		}
		name = full
	}
	return ownerWorkspace(name)
}

// knownProject is the project around the present folder that the server has looked
// at, or nothing.
func knownProject() string {
	dir, err := os.Getwd()
	for last := ""; err == nil && dir != last; last, dir = dir, filepath.Dir(dir) {
		if _, err := watchlist.ReadGrants(dir); !errors.Is(err, fs.ErrNotExist) {
			return dir
		}
	}
	return ""
}

func gitSettingsOf(root string, show bool, answers *bufio.Reader, terminal bool, out, errOut io.Writer) int {
	fmt.Fprintf(out, "Project %s\n", visible(root))
	list, err := watchlist.ReadGrants(root)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(out, "The server has not run in this project yet, so it has removed nothing.")
		return 0
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	if show {
		showAccepted(list.Accepted, out)
	}
	questions := groupSettings(list.Removed)
	if len(questions) == 0 {
		fmt.Fprintln(out, "No removed Git setting waits for you.")
	}
	code := 0
	var accepted []watchlist.Grant
	for _, group := range questions {
		// An older value of something that he has just accepted is no question any more.
		group = slices.DeleteFunc(group, func(old watchlist.Grant) bool {
			return slices.ContainsFunc(accepted, func(now watchlist.Grant) bool { return now.File == old.File && now.Key == old.Key })
		})
		if len(group) == 0 {
			continue
		}
		fmt.Fprint(out, describeSettings(group))
		if show || !terminal {
			continue
		}
		fmt.Fprint(out, "  Accept exactly this for this repository, and set it again? Type yes: ")
		answer, _ := answers.ReadString('\n')
		if strings.TrimSpace(answer) != "yes" {
			fmt.Fprintln(out, "  Not accepted.")
			continue
		}
		if err := watchlist.Accept(root, group); err != nil {
			fmt.Fprintf(errOut, "  Nothing was accepted: %v\n", err)
			code = 1
			continue
		}
		accepted = append(accepted, group...)
		fmt.Fprintln(out, "  Accepted and set again. A running server knows it now.")
	}
	if len(questions) > 0 && show {
		fmt.Fprintf(out, "\nTo accept, type this in a terminal\n  %s\n", watchlist.Command(root, ""))
	} else if len(questions) > 0 && !terminal {
		fmt.Fprintln(errOut, "Accepting needs a person at a terminal. Nothing was accepted.")
		return 1
	}
	return code
}

// groupSettings makes one question for each file and origin. What the owner has
// probably set himself comes first, and in one question each key has one value,
// the newest one first.
func groupSettings(list []watchlist.Grant) (questions [][]watchlist.Grant) {
	for _, gemini := range []bool{false, true} {
		for _, item := range slices.Backward(list) {
			if (item.By == watchlist.ByCommand) != gemini {
				continue
			}
			i := slices.IndexFunc(questions, func(group []watchlist.Grant) bool {
				return group[0].File == item.File && group[0].By == item.By && !slices.ContainsFunc(group, func(other watchlist.Grant) bool { return other.Key == item.Key })
			})
			if i < 0 {
				questions = append(questions, []watchlist.Grant{item})
			} else {
				questions[i] = append(questions[i], item)
			}
		}
	}
	return questions
}

func describeSettings(group []watchlist.Grant) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  %s\n", visible(group[0].File))
	notes := []string{group[0].Explain()}
	note := func(text string) {
		if !slices.Contains(notes, text) {
			notes = append(notes, text)
		}
	}
	for _, item := range group {
		b.WriteString(valueLines(item))
		note(danger(item.Key))
		if item.Strict {
			note(strictNote(item))
		}
	}
	for _, text := range notes {
		fmt.Fprintf(&b, "  %s\n", text)
	}
	return b.String()
}

func valueLines(item watchlist.Grant) (text string) {
	for _, value := range item.Values {
		text += fmt.Sprintf("    %s = %s\n", visible(item.Key), strconv.QuoteToASCII(value))
	}
	return text
}

// danger says what the owner accepts together with a setting.
func danger(key string) string {
	section, last := key[:max(0, strings.Index(key, "."))], key[strings.LastIndex(key, ".")+1:]
	switch {
	case key == "core.hookspath":
		return "Git runs the programs in this folder, with all your rights. Commands of Gemini can change the files there. The server names such a change, but Git still runs them."
	case strings.HasPrefix(key, "include"):
		return "Git reads more settings from this file. When it is in the project, the server also removes the settings in it that start programs, until you accept them too."
	case section == "url", slices.Contains([]string{"remote", "branch"}, section) && slices.Contains([]string{"url", "pushurl", "remote", "pushremote", "pushdefault"}, last):
		return "Git connects to another place with this, and a repository on this computer can start programs."
	}
	return "Git can start a program with this, with all your rights. When the program is a file in the project, commands of Gemini can change it."
}

func strictNote(item watchlist.Grant) string {
	required := visible(item.Key[:strings.LastIndex(item.Key, ".")] + ".required")
	back := "it goes away again"
	if len(item.Required) > 0 {
		back = "it is " + strconv.QuoteToASCII(strings.Join(item.Required, " ")) + " again"
	}
	return "The server has set " + required + ", so that git add stops without the filter. When you accept, " + back +
		". If you do not want the filter, remove it with git config --unset-all " + required + "."
}

func showAccepted(list []watchlist.Grant, out io.Writer) {
	if len(list) == 0 {
		fmt.Fprintln(out, "You have accepted no Git setting here.")
		return
	}
	fmt.Fprintln(out, "Accepted")
	file := ""
	for _, item := range list {
		if item.File != file {
			file = item.File
			fmt.Fprintf(out, "\n  %s\n", visible(file))
		}
		fmt.Fprint(out, valueLines(item))
	}
	fmt.Fprintln(out, "\nRemoved")
}

// visible shows control characters, and letters that only look like others, as
// escapes. It never shortens a text.
func visible(text string) string {
	quoted := strconv.QuoteToASCII(text)
	if quoted[1:len(quoted)-1] == text {
		return text
	}
	return quoted
}
