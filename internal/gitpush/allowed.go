package gitpush

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/pathid"
)

// Allowed is one approval of the owner: all normal pushes of a project to an address.
// It is a file of its own, folder(a)/allowed.json, so nothing needs a lock between
// the server and the terminal.
type Allowed struct {
	Workspace string  `json:"workspace"`
	Address   Address `json:"address"`
	Added     string  `json:"added"` // 2026-12-27 10:00
}

const allowedFile = "allowed.json"

// Allows reports whether the owner approved this address for this workspace. It reads
// the file each time, so that a removal counts at once. A file that is broken, or that
// names another workspace or address, is no approval.
func (s *Store) Allows(a Address) bool {
	_, err := readAllowed(s.folder(a))
	return err == nil
}

// Allow stores the approval. Only the decision of the owner leads here.
func (s *Store) Allow(a Address) error {
	if s.Allows(a) {
		return nil
	}
	folder := s.folder(a)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(Allowed{pathid.Canonical(s.workspace), a, time.Now().Format("2006-01-02 15:04")})
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(folder, allowedFile+".*") // Mode 0600. Two calls can come at once.
	if err != nil {
		return err
	}
	_, err = temp.Write(raw)
	if err = errors.Join(err, temp.Close()); err == nil {
		err = os.Rename(temp.Name(), filepath.Join(folder, allowedFile))
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// readAllowed reads the approval in a folder. It must be for the workspace and the
// address that this folder belongs to: a copy from somewhere else is no approval.
func readAllowed(folder string) (Allowed, error) {
	var found Allowed
	path := filepath.Join(folder, allowedFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return found, err
	}
	if json.Unmarshal(raw, &found) != nil || found.Workspace == "" || found.Address == "" || Open(found.Workspace).folder(found.Address) != folder {
		return found, errors.New(i18n.T("push.broken", map[string]any{"file": path}))
	}
	return found, nil
}

// folders returns the folder of each workspace that has data about pushes.
func folders() ([]string, error) { return below(filepath.Join(config.Dir(), "push")) }

func below(dir string) (list []string, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	for _, entry := range entries {
		if entry.IsDir() {
			list = append(list, filepath.Join(dir, entry.Name()))
		}
	}
	return list, err
}

func compare(a, b Allowed) int {
	return cmp.Or(cmp.Compare(a.Address, b.Address), cmp.Compare(a.Workspace, b.Workspace))
}

// List returns the approvals of all workspaces, in a fixed order. The error names the
// files that are no approval; the list has the others.
func List() ([]Allowed, error) {
	var list []Allowed
	workspaces, problems := folders()
	for _, workspace := range workspaces {
		addresses, err := below(workspace)
		problems = errors.Join(problems, err)
		for _, folder := range addresses {
			found, err := readAllowed(folder)
			switch {
			case err == nil:
				list = append(list, found)
			case !errors.Is(err, os.ErrNotExist): // A repository without an approval is fine.
				problems = errors.Join(problems, err)
			}
		}
	}
	slices.SortFunc(list, compare)
	return list, problems
}

// Remove takes back the approvals for an address, given as in Address or in Name, and
// deletes the repositories for it. workspace limits it to one project; empty: all.
func Remove(address, workspace string) (removed []Allowed, err error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	a := Address(address)
	name := filepath.Base(Open(workspace).folder(a)) // The same in every workspace.
	workspaces := []string{config.WorkspaceData("push", workspace)}
	if workspace == "" {
		if workspaces, err = folders(); err != nil {
			return nil, err
		}
	}
	for _, dir := range workspaces {
		folder := filepath.Join(dir, name)
		found, readErr := readAllowed(folder)
		if readErr != nil { // Also what nobody can read goes away.
			found = Allowed{Workspace: workspace, Address: a}
		}
		// The approval first: a push that runs now asks for it once more before it sends.
		switch gone := os.Remove(filepath.Join(folder, allowedFile)); {
		case gone == nil:
			removed = append(removed, found)
		case !errors.Is(gone, os.ErrNotExist):
			err = errors.Join(err, gone)
			continue
		}
		// Without "ready", nobody uses a repository of which a part is gone.
		repo := filepath.Join(folder, "repo.git")
		_ = os.Remove(filepath.Join(repo, "ready"))
		err = errors.Join(err, os.RemoveAll(repo))
		_ = os.Remove(folder) // Only when it is empty.
		_ = os.Remove(dir)
	}
	slices.SortFunc(removed, compare)
	return removed, err
}
