package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadMissingFile(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	_, err := Load()
	if err != ErrNotFound {
		t.Fatalf("got %v", err)
	}
}

func TestParseWorkspaceAndRejectBadPort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	cfg, err := Parse([]byte(`{"connect":"local","workspace":"~","listenPort":7676,"holdMs":45000}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != home {
		t.Fatalf("workspace %s, want %s", cfg.Workspace, home)
	}
	if _, err := Parse([]byte(`{"listenPort":0}`)); err == nil {
		t.Fatal("port 0 should fail")
	}
	if _, err := Parse([]byte(`{"connect":"public"}`)); err == nil {
		t.Fatal("public mode without a URL should fail")
	}
}

func TestDefaultsHaveNoWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir()) // The same on Windows.
	cfg, err := Defaults()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace != "" || cfg.ListenPort != DefaultPort || cfg.HoldMs != DefaultHold {
		t.Fatalf("%+v", cfg)
	}
	if err := CheckWorkspace(cfg.Workspace); err == nil {
		t.Fatal("a server without a workspace must not start")
	}
}

func TestExpandWorkspaceWindowsEnvQuotesAndDollarDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("USERPROFILE", home)

	gotPercent, err := ExpandWorkspace(`%USERPROFILE%/Desktop`)
	if err != nil {
		t.Fatalf("ExpandWorkspace percent var failed: %v", err)
	}
	if gotPercent != filepath.Join(home, "Desktop") {
		t.Fatalf("got %q, want %q", gotPercent, filepath.Join(home, "Desktop"))
	}

	gotQuoted, err := ExpandWorkspace(`"` + filepath.Join(home, "work") + `"`)
	if err != nil {
		t.Fatalf("ExpandWorkspace quoted path failed: %v", err)
	}
	if gotQuoted != filepath.Join(home, "work") {
		t.Fatalf("got %q, want %q", gotQuoted, filepath.Join(home, "work"))
	}

	// Unset $variables must stay intact so folders like $shared or C$ are not corrupted.
	dollarDir := filepath.Join(home, "$shared_unset_dir")
	gotDollar, err := ExpandWorkspace(dollarDir)
	if err != nil {
		t.Fatalf("ExpandWorkspace dollar dir failed: %v", err)
	}
	if gotDollar != dollarDir {
		t.Fatalf("dollar dir corrupted: got %q, want %q", gotDollar, dollarDir)
	}
}

func TestTypedFolder(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("a backslash is part of each path there")
	}
	home := t.TempDir()
	real := filepath.Join(home, `real\ backslash`)
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	for typed, want := range map[string]string{
		`/a/My\ Project\ \(1\)\&\'s `: `/a/My Project (1)&'s`,
		`'/a/My Project'`:             `/a/My Project`,
		`"/a/My Project"`:             `/a/My Project`,
		`'/a/one\two'`:                `/a/one\two`,
		`/a/one\\two`:                 `/a/one\two`,
		`/a/it's`:                     `/a/it's`,
		`/a/end\`:                     `/a/end\`,
		real:                          real,
		"~/x":                         "~/x",
		"'":                           "'",
		"":                            "",
	} {
		if got := TypedFolder(typed); got != want {
			t.Errorf("%s: got %q, want %q", typed, got, want)
		}
	}
	if IsFolder("") || IsFolder(filepath.Join(home, "missing")) || !IsFolder(home) {
		t.Error("IsFolder")
	}
}

func TestRemoteConsoleSurvivesOtherChanges(t *testing.T) {
	cfg, err := Defaults()
	if err != nil || cfg.RemoteConsole {
		t.Fatalf("the console must be closed by default: %+v %v", cfg, err)
	}
	for _, pair := range []string{"remote-console=true", "language=zh"} {
		updates, err := ParseSetPairs([]string{pair})
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err = ApplyUpdates(cfg, updates); err != nil || !cfg.RemoteConsole {
			t.Fatalf("after %s: %+v %v", pair, cfg, err)
		}
	}
}

func TestABrokenFileIsNamed(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	for _, text := range []string{"", `{"connect":"local","listenPo`, "[]", `{"listenPort":"x"}`, `{"listenPort":0}`, `{"connect":"moon"}`} {
		if err := os.WriteFile(Path(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load()
		var known *Error
		if !errors.As(err, &known) || !strings.Contains(err.Error(), Path()) || strings.Contains(err.Error(), "..") || !strings.Contains(err.Error(), "gemfingers init --connect local --workspace") {
			t.Errorf("%q: the message needs the path and the next step: %v", text, err)
		}
	}
}

func TestApprovalPageIsOffAndHasTwoValues(t *testing.T) {
	cfg, err := Defaults()
	if err != nil || cfg.PhonePage {
		t.Fatalf("the page must be off by default: %+v %v", cfg, err)
	}
	set := func(pair string) error {
		updates, err := ParseSetPairs([]string{pair})
		if err == nil {
			if !NeedsRestart(updates) {
				t.Fatalf("%s needs a new start", pair)
			}
			var next Config
			if next, err = ApplyUpdates(cfg, updates); err == nil {
				cfg = next
			}
		}
		return err
	}
	for _, step := range []struct {
		pair string
		ok   bool
		want bool
	}{
		{"approval-page=tailnet", true, true},
		{"approval-page=public", false, true},
		{"approval-page=true", false, true},
		{"hold-ms=1000", true, true}, // Another change keeps it.
		{"approval-page=off", true, false},
		{"approval-page=Tailnet", true, true},
		{"approval-page=", true, false},
	} {
		if err := set(step.pair); (err == nil) != step.ok || cfg.PhonePage != step.want {
			t.Fatalf("%s: %v, page %v", step.pair, err, cfg.PhonePage)
		}
	}
	old := Config{PhonePage: true}
	cfg.Keep(old)
	if !cfg.PhonePage || !slices.Contains(cfg.Reach(), "approval-page=tailnet") {
		t.Fatalf("init must keep and name the setting: %v", cfg.Reach())
	}
	if again, err := Parse([]byte(`{"approvalPage":"everywhere"}`)); err == nil {
		t.Fatalf("an unknown value in the file: %+v", again)
	}
}
