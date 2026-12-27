package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every name here opens the same key file on a Mac. The file tools must refuse all of them.
func TestFileToolsRefuseKeyFilesInAnyLetterCase(t *testing.T) {
	home := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("GEMFINGERS_HOME", "")
	keys := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "id_rsa"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := New(500, filepath.Join(home, "project"))
	for _, name := range []string{".ssh/id_rsa", ".SSH/id_rsa", ".Ssh/ID_RSA", ".\u017fsh/id_rsa", ".ssh/../.SSH/id_rsa", ".SSH/new_file", ".AWS/credentials", ".GEMINI-HANDS/auth.json", ".GEMFINGERS/auth.json", ".Claude/x"} {
		if _, err := rt.EnsureAllowed(filepath.Join(home) + "/" + name); err == nil || !strings.Contains(err.Error(), "sensitive") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRuntimeRefusesAnUnsafeWorkspace(t *testing.T) {
	home := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	for _, workspace := range []string{home, filepath.Dir(home), "/", "", filepath.Join(home, ".ssh"), strings.ToUpper(home)} {
		rt := New(500, workspace)
		if _, err := rt.EnsureAllowed(filepath.Join(home, "notes.txt")); err == nil {
			t.Errorf("file tools accepted workspace %q", workspace)
		}
		if _, err := RunCommand(rt, rt.Session("a"), "true", false, 500, true); err == nil {
			t.Errorf("run_command accepted workspace %q", workspace)
		}
	}
}

func TestClaimIgnoresLetterCase(t *testing.T) {
	root := Canonical(t.TempDir())
	rt := New(500, root)
	if err := rt.EnsureClaim(rt.Session("a"), filepath.Join(root, "Main.go")); err != nil {
		t.Fatal(err)
	}
	if err := rt.EnsureClaim(rt.Session("b"), filepath.Join(root, "MAIN.GO")); err == nil {
		t.Fatal("the same file in another letter case must be claimed")
	}
}
