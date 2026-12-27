package setup

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalFormDropsPublicURL(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	cfg, err := FromForm("local", "7676", "https://ignored.example", project, "en", 45000)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicBaseURL != "" || cfg.Connect != "local" {
		t.Fatalf("%+v", cfg)
	}
	text := Preview("cloudflare", "7676", "", project, "en")
	if !strings.Contains(text, "trycloudflare") {
		t.Fatalf("preview %s", text)
	}
	if !strings.Contains(text, "127.0.0.1:7676/mcp") {
		t.Fatalf("preview %s", text)
	}
}

func TestThePreviewSaysThatAFolderIsMissing(t *testing.T) {
	project := t.TempDir()
	if text := Preview("local", "7676", "", project, "en"); strings.Contains(text, "does not exist") {
		t.Fatalf("preview %s", text)
	}
	if text := Preview("local", "7676", "", filepath.Join(project, "new"), "en"); !strings.Contains(text, "this folder does not exist") {
		t.Fatalf("preview %s", text)
	}
}

func TestPublicRequiresHTTPS(t *testing.T) {
	project := filepath.Join(t.TempDir(), "project")
	if _, err := FromForm("public", "7676", "", project, "en", 45000); err == nil {
		t.Fatal("public without a URL should fail")
	}
	if _, err := FromForm("public", "7676", "http://space.example", project, "en", 45000); err == nil {
		t.Fatal("http should fail")
	}
}

func TestFromFormHandlesWindowsBackslashesAndQuotes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("USERPROFILE", home)

	// Reproduces C:\Users\Administrator (\U and \A invalid JSON escapes if hand-quoted).
	cfg, err := FromForm("local", "7676", "", `~\Users\Administrator`, "en", 45000)
	if err != nil {
		t.Fatalf("FromForm rejected backslash workspace path: %v", err)
	}
	if !strings.Contains(cfg.Workspace, "Administrator") {
		t.Fatalf("unexpected workspace: %q", cfg.Workspace)
	}

	// Reproduces pasting "~\Users\Administrator" from Windows Explorer "Copy as path".
	cfgQuoted, err := FromForm("local", "7676", "", `"~\Users\Administrator"`, "en", 45000)
	if err != nil {
		t.Fatalf("FromForm rejected quoted backslash workspace path: %v", err)
	}
	if cfgQuoted.Workspace != cfg.Workspace {
		t.Fatalf("quoted workspace %q != %q", cfgQuoted.Workspace, cfg.Workspace)
	}
}

func TestFormRefusesTheHomeFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	for _, workspace := range []string{"", "~", home, filepath.Dir(home), "/"} {
		if _, err := FromForm("local", "7676", "", workspace, "en", 45000); err == nil {
			t.Errorf("workspace %q must be refused", workspace)
		}
	}
}
