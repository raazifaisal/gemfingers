package files

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"gemfingers/internal/pathid"
)

func sh(t *testing.T, command string) string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", command).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", command, err, out)
	}
	return string(out)
}

func TestEditKeepsTagsAccessListFlagsAndMode(t *testing.T) {
	for _, mode := range []string{"edit", "overwrite"} {
		dir := pathid.Canonical(t.TempDir())
		path := filepath.Join(dir, "a.txt")
		must(t, os.WriteFile(path, []byte("one\n"), 0o640))
		must(t, unix.Setxattr(path, "com.test.tag", []byte("VALUE"), 0))
		sh(t, "chmod +a 'everyone deny execute' '"+path+"' && chflags hidden '"+path+"' && touch -t 202001010000 '"+path+"'")
		birth := sh(t, "stat -f %B '"+path+"'")
		var err error
		if mode == "edit" {
			_, err = EditFile(dir, path, "one", "two", false, noHook)
		} else {
			_, err = WriteFile(dir, path, "two\n", true, false, noHook)
		}
		must(t, err)
		if got, _ := os.ReadFile(path); string(got) != "two\n" {
			t.Fatalf("%s: %q", mode, got)
		}
		tag := make([]byte, 16)
		n, err := unix.Getxattr(path, "com.test.tag", tag)
		if err != nil || string(tag[:n]) != "VALUE" {
			t.Errorf("%s lost the tag: %q %v", mode, tag[:max(n, 0)], err)
		}
		list := sh(t, "ls -leO '"+path+"'")
		for _, want := range []string{"-rw-r-----", "hidden", "everyone deny execute"} {
			if !strings.Contains(list, want) {
				t.Errorf("%s lost %q: %s", mode, want, list)
			}
		}
		if now := sh(t, "stat -f %B '"+path+"'"); now != birth {
			t.Errorf("%s changed the creation date from %s to %s", mode, birth, now)
		}
		noLitter(t, dir, 1)
	}
}

func TestLockedFileIsRefusedWithoutLitter(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "a.txt")
	must(t, os.WriteFile(path, []byte("one\n"), 0o644))
	sh(t, "chflags uchg '"+path+"'")
	t.Cleanup(func() { sh(t, "chflags nouchg '"+path+"'") })
	if _, err := EditFile(dir, path, "one", "two", false, noHook); err == nil || !strings.Contains(err.Error(), "is locked") {
		t.Fatalf("got %v", err)
	}
	noLitter(t, dir, 1)
}

func TestFileThatMustNotBeDeletedIsWrittenInPlace(t *testing.T) {
	dir := pathid.Canonical(t.TempDir())
	path := filepath.Join(dir, "a.txt")
	must(t, os.WriteFile(path, []byte("a longer first line\n"), 0o644))
	sh(t, "chmod +a 'everyone deny delete' '"+path+"'")
	t.Cleanup(func() { sh(t, "chmod -N '"+path+"'") })
	_, err := EditFile(dir, path, "a longer first line", "two", false, noHook)
	must(t, err)
	if got, _ := os.ReadFile(path); string(got) != "two\n" {
		t.Fatalf("%q", got)
	}
	noLitter(t, dir, 1)
}
