package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/settings"
	"gemfingers/internal/trust"
)

const openUsage = `Usage: gemfingers open [folder]

Makes a folder the project that Gemini works in, and puts it on your list. Without
a folder it takes the one where you are. A name from "gemfingers projects" works too.
A running server switches to it: its commands end, and Gemini stays connected.
`

const projectsUsage = `Usage: gemfingers projects
       gemfingers projects remove <name or folder>

Lists your projects. "remove" takes one off the list and deletes no files.
To add one, or to switch: gemfingers open [folder]
`

const (
	openTime  = 25 * time.Second // The server asks Tailscale before it says yes.
	againTime = 60 * time.Second // Until the server runs again. It first ends its commands.
)

// openProject is for the panel and the command. A running server switches by itself,
// and when it says no, nothing changes.
func openProject(folder string) (string, error) {
	text, err := instance.ControlFor(openTime, "open", url.Values{"folder": {folder}})
	if errors.Is(err, instance.ErrNoControl) {
		if instance.Find(nil) != nil {
			return "", errors.New(i18n.T("panel.no_answer", nil))
		}
		real, err := settings.OpenProject(folder)
		if err != nil {
			return "", err
		}
		return i18n.T("project.next_start", map[string]any{"path": real}), nil
	}
	if err != nil {
		return "", err
	}
	real, gone := pathid.Canonical(folder), false
	for end := time.Now().Add(againTime); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		s, err := instance.AskState(answerTime)
		switch {
		case err != nil:
			if gone = true; instance.Find(nil) == nil {
				return "", errors.New(i18n.T("project.server_ended", nil))
			}
		case s.Switching: // It says so for a second, so nobody can miss it.
			gone = true
		case !pathid.Same(s.Workspace, real):
			return "", errors.New(i18n.T("project.came_back", map[string]any{"path": s.Workspace}))
		case gone:
			return i18n.T("project.now", map[string]any{"path": real}), nil
		default: // It was the project already.
			return text, nil
		}
	}
	return "", errors.New(i18n.T("panel.no_answer", nil))
}

// removeProject takes a folder off the list, and first away from Gemini.
func removeProject(folder string) (string, error) {
	if s, err := instance.AskState(answerTime); err == nil {
		if served, ok := config.KnownProject(s.Served, folder); ok {
			if _, err := instance.ControlFor(answerTime, "unserve", url.Values{"folder": {served}}); err != nil {
				return "", err
			}
		}
	}
	if err := settings.RemoveProject(folder); err != nil {
		return "", err
	}
	return i18n.T("project.removed", map[string]any{"path": folder}), nil
}

func runOpen(args []string, out, errOut io.Writer) int {
	words, code, done := plainWords("open", openUsage, args, errOut)
	if done {
		return code
	}
	if len(words) > 1 {
		fmt.Fprint(errOut, openUsage)
		return 2
	}
	cfg, ok := projectSettings(errOut)
	if !ok {
		return 1
	}
	folder, err := ".", error(nil)
	if len(words) == 1 {
		folder = words[0]
	}
	if folder, err = namedFolder(folder, cfg.Projects); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	text, err := openProject(folder)
	return tell(out, errOut, text, err)
}

func runProjects(args []string, out, errOut io.Writer) int {
	words, code, done := plainWords("projects", projectsUsage, args, errOut)
	if done {
		return code
	}
	if len(words) != 0 && (len(words) != 2 || words[0] != "remove") {
		fmt.Fprint(errOut, projectsUsage)
		return 2
	}
	cfg, ok := projectSettings(errOut)
	if !ok {
		return 1
	}
	if len(words) == 2 {
		folder, ok := config.ProjectNamed(cfg.Projects, words[1])
		if !ok {
			var err error
			if folder, err = namedFolder(words[1], nil); err != nil {
				fmt.Fprintln(errOut, err)
				return 1
			}
		}
		text, err := removeProject(folder)
		return tell(out, errOut, text, err)
	}
	now := cfg.Workspace
	if s, err := instance.AskState(answerTime); err == nil {
		now = s.Workspace
	}
	present, _ := config.KnownProject(cfg.Projects, now)
	for i, name := range config.ProjectNames(cfg.Projects) {
		mark := "  "
		if cfg.Projects[i] == present {
			mark = "* "
		}
		fmt.Fprintf(out, "%s%s  %s\n", mark, trust.Visible([]byte(name)), trust.Visible([]byte(cfg.Projects[i])))
	}
	if len(cfg.Projects) == 0 {
		fmt.Fprintln(out, i18n.T("project.none", nil))
	}
	return 0
}

// projectSettings also tells a new user what comes first.
func projectSettings(errOut io.Writer) (cfg config.Config, ok bool) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		err = errors.New(i18n.T("project.no_settings", nil))
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
	}
	return cfg, err == nil
}

// plainWords are the arguments of a command without flags.
func plainWords(name, usage string, args []string, errOut io.Writer) (words []string, code int, done bool) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage) }
	words, err := parseMixed(fs, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil, 0, true
	case err != nil:
		return nil, 2, true
	}
	return words, 0, false
}
