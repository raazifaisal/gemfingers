package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/gitpush"
	"gemfingers/internal/i18n"
	"gemfingers/internal/pathid"
)

func pushSays(args ...string) (int, string) {
	var out, errOut bytes.Buffer
	code := runPush(args, &out, &errOut)
	return code, out.String() + errOut.String()
}

// There is no server here: the commands work on the files alone.
func TestPushCommands(t *testing.T) {
	newHome(t)
	const address = "github.com/alice/demo.git"
	for _, c := range []struct {
		args string
		code int
		want string
	}{
		{"", 0, "No address is approved."},
		{"list", 0, "No address is approved."},
		{"--help", 0, "Usage: gemfingers push list"},
		{"remove --help", 0, "Usage:"},
		{"remove", 2, "Usage:"},
		{"remove a b", 2, "Usage:"},
		{"list all", 2, "Usage:"},
		{"list --workspace /tmp", 2, "Usage:"},
		{"add " + address, 2, "Usage:"},
		{"--force", 2, "Usage:"},
		{"remove " + address, 1, "There is no approval for " + address + ". To see all of them, run: gemfingers push list"},
		{"remove " + address + " --workspace /nowhere", 1, "The folder /nowhere has no approval for " + address},
	} {
		if code, text := pushSays(strings.Fields(c.args)...); code != c.code || !strings.Contains(text, c.want) {
			t.Errorf("push %s: exit %d, %s", c.args, code, text)
		}
	}
	if _, err := os.Stat(filepath.Join(config.Dir(), "push")); !os.IsNotExist(err) {
		t.Error("a question makes a folder")
	}

	one, two := t.TempDir(), t.TempDir()
	stores := []*gitpush.Store{gitpush.Open(one), gitpush.Open(two)}
	approve := func() {
		t.Helper()
		for _, s := range stores {
			if err := s.Allow("https://" + address); err != nil {
				t.Fatal(err)
			}
		}
	}
	approve()
	for _, args := range [][]string{nil, {"list"}} {
		code, text := pushSays(args...)
		for _, dir := range []string{one, two} {
			if !strings.Contains(text, "  "+address+"  "+pathid.Canonical(dir)+"  (20") {
				t.Errorf("list %v: %d %s", args, code, text)
			}
		}
	}
	// A flag can come before and after the address.
	for _, args := range [][]string{{"remove", address, "--workspace", two}, {"remove", "--workspace=" + two, "https://" + address}} {
		if code, text := pushSays(args...); code != 0 || !strings.Contains(text, "Taken back.") || !strings.Contains(text, pathid.Canonical(two)) || strings.Contains(text, pathid.Canonical(one)) {
			t.Errorf("%v: %d %s", args, code, text)
		}
		if !stores[0].Allows("https://"+address) || stores[1].Allows("https://"+address) {
			t.Errorf("%v took the wrong one", args)
		}
		approve()
	}
	if code, text := pushSays("remove", address); code != 0 || strings.Count(text, address) != 2 {
		t.Errorf("remove: %d %s", code, text)
	}
	if code, text := pushSays("list"); code != 0 || !strings.Contains(text, "No address") {
		t.Errorf("list after remove: %d %s", code, text)
	}
}

// One damaged file must not hide the others.
func TestPushListNamesADamagedFile(t *testing.T) {
	newHome(t)
	if err := gitpush.Open(t.TempDir()).Allow("https://github.com/alice/demo.git"); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(config.Dir(), "push", "aaaa", "bbbb", "allowed.json")
	if err := os.MkdirAll(filepath.Dir(broken), 0o700); err != nil {
		t.Fatal(err)
	}
	putFile(t, broken, "{")
	if code, text := pushSays("list"); code != 1 || !strings.Contains(text, "github.com/alice/demo.git") || !strings.Contains(text, broken+" is damaged") {
		t.Errorf("%d %s", code, text)
	}
}

func TestTheHelpNamesPushInBothLanguages(t *testing.T) {
	for _, language := range []string{"en", "zh"} {
		if !strings.Contains(i18n.TLang(language, "cli.help", nil), "\n  gemfingers push [list|remove]  ") {
			t.Errorf("%s: push is not in the help", language)
		}
	}
}
