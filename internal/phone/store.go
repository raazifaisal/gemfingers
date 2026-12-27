package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
)

// store is phone.json: which phones may approve. It has no secret, but whoever
// can write it can approve, so it is in the data folder, which is closed to
// commands and to the file tools. It is written only when a phone comes or goes,
// and read for each request, so that a removed phone is out at once.
type store struct {
	Host   string  `json:"rpId"`  // The name of the Mac for which the passkeys were made.
	Login  string  `json:"login"` // The Tailscale user of the owner.
	Phones []phone `json:"phones"`
}

type phone struct {
	ID    []byte `json:"id"`
	Key   []byte `json:"publicKey"`
	Name  string `json:"name"`
	Added string `json:"added"`
}

func storePath() string { return filepath.Join(config.Dir(), "phone.json") }

// loadStore refuses a file that it does not understand. An empty list would let
// anybody with a new code take over the login.
func loadStore() (store, error) {
	data, err := os.ReadFile(storePath())
	if errors.Is(err, os.ErrNotExist) {
		return store{}, nil
	}
	var s store
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return store{}, fmt.Errorf("%s cannot be read: %w", storePath(), err)
	}
	return s, nil
}

func (s store) save() error {
	if len(s.Phones) == 0 {
		return os.Remove(storePath())
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	temp := storePath() + ".tmp"
	if err := os.WriteFile(temp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(temp, storePath())
}

// change loads, changes, and saves the list. The terminal and the server are two
// programs, so both take the same lock.
func change(edit func(s *store) error) error {
	unlock, err := runtime.LockConfig()
	if err != nil {
		return err
	}
	defer unlock()
	s, err := loadStore()
	if err != nil {
		return err
	}
	if err := edit(&s); err != nil {
		return err
	}
	return s.save()
}

var goodName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,39}$`)

// newName checks the name for a new phone, or finds a free one.
func (s store) newName(name string) (string, error) {
	taken := func(name string) bool {
		return slices.ContainsFunc(s.Phones, func(p phone) bool { return strings.EqualFold(p.Name, name) })
	}
	if name == "" {
		name = "phone"
		for n := 2; taken(name); n++ {
			name = fmt.Sprintf("phone-%d", n)
		}
	}
	switch {
	case !goodName.MatchString(name):
		return "", errors.New(i18n.T("phone.bad_name", nil))
	case taken(name):
		return "", errors.New(i18n.T("phone.name_taken", map[string]any{"name": name}))
	}
	return name, nil
}

// Phone is one entry of the list for the panel.
type Phone struct{ Name, Added string }

// Phones is the list. host is the name of the Mac for which these phones can
// approve: after a new name, none of them can.
func Phones() (list []Phone, host string, err error) {
	s, err := loadStore()
	for _, p := range s.Phones {
		list = append(list, Phone{Name: p.Name, Added: p.Added})
	}
	return list, s.Host, err
}

// List names the phones that can approve, one in each line.
func List() (string, error) {
	s, err := loadStore()
	if err != nil {
		return "", err
	}
	if len(s.Phones) == 0 {
		return i18n.T("phone.none", nil), nil
	}
	lines := []string{i18n.T("phone.list", map[string]any{"login": s.Login, "host": s.Host})}
	for _, p := range s.Phones {
		lines = append(lines, fmt.Sprintf("  %s  (%s)", p.Name, p.Added))
	}
	return strings.Join(lines, "\n"), nil
}

// Remove takes the right to approve from a phone, also while the server runs.
func Remove(name string) (string, error) {
	remove := func(s *store) error {
		left := slices.DeleteFunc(slices.Clone(s.Phones), func(p phone) bool { return p.Name == name })
		if len(left) == len(s.Phones) {
			return errors.New(i18n.T("phone.unknown", map[string]any{"name": name}))
		}
		s.Phones = left
		return nil
	}
	s, err := loadStore() // A wrong name changes nothing, so it makes no lock file either.
	if err == nil {
		err = remove(&s)
	}
	if err == nil {
		err = change(remove)
	}
	if err != nil {
		return "", err
	}
	return i18n.T("phone.removed", map[string]any{"name": name}), nil
}
