package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/gitpush"
	"gemfingers/internal/i18n"
)

const pushUsage = `Usage: gemfingers push list
       gemfingers push remove ADDRESS [--workspace DIR]

Gemini can push with your Git login after you have approved the address once. The
approval is for one project folder and one address, and holds until you remove it.
Both commands also work when the server is stopped.

  list    Shows each approved address, its project folder, and the date.
  remove  Takes the approval back at once. The next push to this address asks you
          again. Without --workspace, this is for all project folders.

Example:
  gemfingers push remove github.com/name/project.git
`

func runPush(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, pushUsage) }
	workspace := fs.String("workspace", "", "")
	words, err := parseMixed(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	switch {
	case *workspace == "" && (len(words) == 0 || len(words) == 1 && words[0] == "list"):
		text, err := pushList()
		return tell(out, errOut, text, err)
	case len(words) == 2 && words[0] == "remove":
		text, err := removePush(words[1], *workspace)
		return tell(out, errOut, text, err)
	}
	fs.Usage()
	return 2
}

func pushList() (string, error) {
	list, err := gitpush.List()
	if len(list) == 0 {
		return i18n.T("push.none", nil), err
	}
	return i18n.T("push.list", nil) + "\n" + pushLines(list) + "\n" + i18n.T("push.how", nil), err
}

func pushLines(list []gitpush.Allowed) string {
	lines := make([]string, len(list))
	for i, a := range list {
		lines[i] = "  " + a.Address.Name()
		if a.Workspace != "" {
			lines[i] += "  " + a.Workspace
		}
		if a.Added != "" {
			lines[i] += "  (" + a.Added + ")"
		}
	}
	return strings.Join(lines, "\n")
}

// removePush does not ask that the project folder is there: it can be deleted.
func removePush(address, workspace string) (string, error) {
	if dir, err := config.ExpandWorkspace(workspace); workspace != "" && err == nil {
		workspace = dir
	}
	removed, err := gitpush.Remove(address, workspace)
	switch {
	case len(removed) > 0:
		return i18n.T("push.removed", nil) + "\n" + pushLines(removed), err
	case err != nil:
		return "", err
	case workspace != "":
		return "", errors.New(i18n.T("push.unknown_in", map[string]any{"address": address, "workspace": workspace}))
	}
	return "", errors.New(i18n.T("push.unknown", map[string]any{"address": address}))
}
