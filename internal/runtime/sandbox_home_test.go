//go:build unix

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxDirsRemoveOnlyDeadRuns(t *testing.T) {
	data, ws := Canonical(t.TempDir()), Canonical(t.TempDir())
	live, err := prepareSandboxDirs(data, ws, "")
	if err != nil {
		t.Fatal(err)
	}
	crashed, err := prepareSandboxDirs(data, ws, "")
	if err != nil {
		t.Fatal(err)
	}
	readOnly := filepath.Join(crashed.home, "pkg", "mod")
	if err := os.MkdirAll(readOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readOnly, "file"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	_ = crashed.lock.Close() // The kernel does this when a server dies.

	next, err := prepareSandboxDirs(data, ws, "")
	if err != nil {
		t.Fatal(err)
	}
	if !isDir(live.home) || !isDir(live.tmp) {
		t.Fatal("the folder of a running server was removed")
	}
	if isDir(crashed.root) {
		t.Fatal("the folder of a crashed server stayed")
	}
	if next.cache != live.cache || next.home == live.home {
		t.Fatalf("servers share the cache and nothing else: %+v %+v", live, next)
	}
	live.remove()
	next.remove()
	if isDir(live.root) || isDir(next.root) || !isDir(next.cache) {
		t.Fatal("a stopped server must remove its folder and keep the cache")
	}
}

func TestPrivateHomeHasNoSecrets(t *testing.T) {
	real, data := Canonical(t.TempDir()), Canonical(t.TempDir())
	config := "[user]\n\tname = Ada\n[credential]\n\thelper = osxkeychain\n[HTTP \"https://x\"]\n\textraHeader = TOP_SECRET\n[init]\n\tdefaultBranch = main\n"
	for path, text := range map[string]string{".gitconfig": config, ".ssh/config": "Host demo\n", ".npmrc": "TOP_SECRET\n"} {
		path = filepath.Join(real, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dirs, err := prepareSandboxDirs(data, real, real)
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.remove()
	got, err := os.ReadFile(filepath.Join(dirs.home, ".gitconfig"))
	if err != nil || string(got) != "[user]\n\tname = Ada\n[init]\n\tdefaultBranch = main\n" {
		t.Fatalf("unexpected git config: %q %v", got, err)
	}
	if entries, _ := os.ReadDir(dirs.home); len(entries) != 1 {
		t.Fatalf("only the git config belongs in the private home: %v", entries)
	}
	for name, value := range dirs.env() {
		if filepath.IsAbs(value) && !strings.HasPrefix(value, data) {
			t.Fatalf("%s=%s is not a private folder", name, value)
		}
	}
}
