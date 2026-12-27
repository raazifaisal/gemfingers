package settings

import (
	"errors"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/pathid"
)

// CheckFolder refuses a project folder that the server could not use now.
func CheckFolder(folder string) (err error) {
	if folder != "" {
		if folder, err = config.ExpandWorkspace(folder); err != nil {
			return err
		}
	}
	if err = config.CheckWorkspaceFor(folder, "/path/to/project"); err == nil && !config.IsFolder(folder) {
		err = errors.New(i18n.T("panel.no_folder", map[string]any{"path": folder}))
	}
	return err
}

// OpenProject makes a folder that the owner names now the project in config.json. It
// stays on the list, and so does the one before. A running server does not see this:
// see server.about.open.
//
// real is the folder itself, without links, and the list has it in this form. So an
// entry that leads to another folder later is not what the owner has chosen.
func OpenProject(folder string) (real string, err error) {
	if err := CheckFolder(folder); err != nil {
		return "", err
	}
	if folder, err = config.ExpandWorkspace(folder); err != nil {
		return "", err
	}
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	real = pathid.Canonical(folder)
	var links []string // Other ways to this folder, from an older config.json.
	for _, one := range cfg.Projects {
		if one != real && pathid.Same(pathid.Canonical(one), real) {
			links = append(links, one)
		}
	}
	_, err = Save(map[string]any{"workspace": real, "projects": config.ListEdit{Was: links, Now: []string{}}}, nil)
	return real, err
}

// AddProject puts a folder that the owner names now on the list. The project stays. real
// is as for OpenProject.
func AddProject(folder string) (real string, err error) {
	if err := CheckFolder(folder); err != nil {
		return "", err
	}
	if folder, err = config.ExpandWorkspace(folder); err != nil {
		return "", err
	}
	real = pathid.Canonical(folder)
	_, err = Save(map[string]any{"projects": config.ListEdit{Was: []string{}, Now: []string{real}}}, nil)
	return real, err
}

// CheckChosen refuses a folder of the list that is not the one that the owner has
// chosen. A command can put a link in its place when it lies inside another project.
func CheckChosen(folder string) error {
	if real := pathid.Canonical(folder); real != folder {
		return errors.New(i18n.T("project.other_folder", map[string]any{"path": folder, "real": real}))
	}
	return CheckFolder(folder)
}

// ReopenProject is OpenProject without the owner. It saves the folder as it is, because
// a link could come between the check and a second look.
func ReopenProject(folder string) error {
	if err := CheckChosen(folder); err != nil {
		return err
	}
	_, err := Save(map[string]any{"workspace": folder}, nil)
	return err
}

// RemoveProject takes a folder off the list. Its files stay as they are.
func RemoveProject(folder string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	entry, ok := config.KnownProject(cfg.Projects, folder)
	switch {
	case !ok:
		return errors.New(i18n.T("project.unknown", map[string]any{"name": folder}))
	case pathid.Same(pathid.Canonical(entry), pathid.Canonical(cfg.Workspace)):
		return errors.New(i18n.T("project.remove_now", nil))
	}
	_, err = Save(map[string]any{"projects": config.ListEdit{Was: []string{entry}, Now: []string{}}}, nil)
	return err
}
