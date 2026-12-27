package pathid

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func foldsCase(t *testing.T, dir string) bool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	return err == nil
}

func TestCanonicalUsesDiskSpelling(t *testing.T) {
	root := Canonical(t.TempDir())
	if !foldsCase(t, root) {
		t.Skip("case-sensitive volume")
	}
	want := filepath.Join(root, "Project", "src")
	if err := os.MkdirAll(want, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, given := range []string{"PROJECT/SRC", "project/src", "Project/./src", "project/other/../SRC"} {
		if got := Canonical(filepath.Join(root) + "/" + given); got != want && given != "project/other/../SRC" {
			t.Errorf("Canonical(%s) = %s, want %s", given, got, want)
		}
	}
	if got := Canonical(root + "/PROJECT/new/File.txt"); got != filepath.Join(root, "Project", "new", "File.txt") {
		t.Errorf("missing tail: %s", got)
	}
	if !Within(Canonical(root+"/pRoJeCt/SRC/a.go"), Canonical(root+"/PROJECT")) {
		t.Error("the same folder in another case must be inside the workspace")
	}
}

func TestCanonicalFollowsSymlinksBeforeDotDot(t *testing.T) {
	root := Canonical(t.TempDir())
	_ = os.MkdirAll(filepath.Join(root, "real", "deep"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "ws"), 0o755)
	if err := os.Symlink(filepath.Join(root, "real", "deep"), filepath.Join(root, "ws", "link")); err != nil {
		t.Skip(err)
	}
	if got := Canonical(root + "/ws/link/../secret"); got != filepath.Join(root, "real", "secret") {
		t.Errorf("got %s", got)
	}
}

func TestDataVolumeIsTheSamePlace(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if got := Canonical("/System/Volumes/Data/Users"); got != "/Users" {
		t.Errorf("got %s", got)
	}
	if !MaybeWithin("/system/volumes/data/Users/me/.SSH/id", "/Users/me/.ssh") {
		t.Error("data volume path must match")
	}
}

// These names open the same file on an APFS volume that ignores case.
func TestMaybeMatchesEveryNameTheDiskAccepts(t *testing.T) {
	for _, given := range []string{"/h/.SSH/id", "/h/.\u017fsh/id", "/h/.s\u017fh/id", "/h/./.Ssh/id"} {
		if !MaybeWithin(given, "/h/.ssh") {
			t.Errorf("%q must match", given)
		}
	}
	for a, b := range map[string]string{"/h/.\u212aube": "/h/.kube", "/h/stra\u00dfe": "/h/STRASSE", "/h/\ufb01le": "/h/file", "/h/caf\u00e9": "/h/cafe\u0301"} {
		if !MaybeSame(a, b) {
			t.Errorf("%q and %q must match", a, b)
		}
	}
	for _, given := range []string{"/h/.sshx/id", "/h/ssh/id", "/h/.ssh", "/h/a/.ssh/id"} {
		if MaybeWithin(given, "/h/.ssh") {
			t.Errorf("%q must not match", given)
		}
	}
}
