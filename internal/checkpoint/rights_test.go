package checkpoint

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// modes lists the rights of everything in the workspace. A folder ends with "/".
func modes(t *testing.T, ws string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(ws, func(name string, item fs.DirEntry, err error) error {
		if err != nil || name == ws {
			return err
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(ws, name)
		if item.IsDir() {
			rel += "/"
		}
		fmt.Fprintf(&b, "%s %o\n", rel, info.Mode().Perm())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

const oddRights = `
	echo x > ro.txt; echo x > group.txt; echo x > private.txt; echo x > open.txt; echo x > run.sh; echo x > own.sh
	mkdir -p empty/deep private shared closed; echo x > private/x; echo x > shared/x; echo x > closed/x
	chmod 444 ro.txt; chmod 640 group.txt; chmod 600 private.txt; chmod 666 open.txt; chmod 755 run.sh; chmod 700 own.sh
	chmod 700 private empty/deep; chmod 775 shared; chmod 555 closed`

func TestRightsAndEmptyFoldersComeBack(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	shell(t, ws, oddRights)
	defer shell(t, ws, "chmod -R u+w .")
	id, before := save(t, s, "one"), modes(t, ws)
	shell(t, ws, "chmod -R u+w . && rm -rf ./*")
	result := restore(t, reopen(ws), Options{ID: id}) // As the command line does it.
	if after := modes(t, ws); after != before {
		t.Fatalf("before:\n%s\nafter:\n%s\n%s", before, after, result)
	}
	contains(t, result.String(), "Made 2 empty folder(s) again: empty, empty/deep")
}

// A command changes only the rights. That is a change like any other.
func TestAChangeOfRightsCanBeUndone(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "a.txt", "one")
	shell(t, ws, oddRights)
	defer shell(t, ws, "chmod -R u+w .")
	id, before := save(t, s, "one"), modes(t, ws)
	shell(t, ws, "chmod 666 private.txt ro.txt; chmod 600 a.txt; chmod 777 private closed; rmdir empty/deep; mkdir -p new/deep")
	changed := modes(t, ws)
	if next := save(t, s, "two"); next != id+1 {
		t.Fatal("no checkpoint for new rights")
	}
	result := restore(t, s, Options{ID: id})
	contains(t, result.String(), "Put back the rights of 5: a.txt, private.txt, ro.txt", "newer than the checkpoint: new/deep/, new/")
	result = restore(t, s, Options{ID: id, DeleteNew: true})
	if after := modes(t, ws); after != before {
		t.Fatalf("before:\n%s\nafter:\n%s\n%s", before, after, result)
	}
	restore(t, s, Options{ID: id + 1, DeleteNew: true})
	if after := modes(t, ws); after != changed {
		t.Fatalf("want:\n%s\nafter the undo:\n%s", changed, after)
	}
	// A named file leaves the others alone.
	restore(t, s, Options{ID: id, Paths: []string{"ro.txt"}})
	if want := strings.Replace(changed, "ro.txt 666", "ro.txt 444", 1); modes(t, ws) != want {
		t.Fatalf("want:\n%s\ngot:\n%s", want, modes(t, ws))
	}
}

// The usual rights of this project are not the usual ones of a Mac. The names of
// all files must not go into each checkpoint because of that.
func TestTheUsualRightsNeedNoList(t *testing.T) {
	s, ws := newStore(t)
	for i := range 300 {
		put(t, ws, fmt.Sprintf("d%d/a_long_name_%d", i%10, i), "x")
	}
	shell(t, ws, "chmod -R go-rwx . && chmod 644 d1/a_long_name_1")
	save(t, s, "one")
	raw := shell(t, s.dir, "git --git-dir=. cat-file commit refs/cp/000001")
	if len(raw) > 600 || !strings.Contains(raw, "a_long_name_1") {
		t.Fatalf("%d bytes: %.800s", len(raw), raw)
	}
}

func TestTooManyDifferentRights(t *testing.T) {
	s, ws := newStore(t)
	put(t, ws, "key.pem", "secret")
	put(t, ws, "stays.txt", "one")
	for i := range maxNamedRights + 1 {
		if err := os.Mkdir(filepath.Join(ws, fmt.Sprint("empty", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shell(t, ws, "chmod 600 key.pem && chmod 640 stays.txt")
	id := save(t, s, "one")
	before := files(t, s.dir)
	s = reopen(ws)
	if save(t, s, "again"); files(t, s.dir) != before {
		t.Fatal("a call without a change wrote something")
	}
	contains(t, overview(t, s), "more than 1000 of them differ: file rights and empty folders")
	shell(t, ws, "rm key.pem && rmdir empty* && echo two > stays.txt")
	result := restore(t, s, Options{ID: id})
	contains(t, result.String(), "does not hold the rights of files and the empty folders. A file that was gone is readable only for you now.")
	if got := modes(t, ws); got != "key.pem 600\nstays.txt 640\n" {
		t.Fatalf("a file must not become readable for others:\n%s", got)
	}
}

func TestUnreadableFilesAndFoldersComeBack(t *testing.T) {
	s, ws := newStore(t)
	for _, name := range []string{"b/a.txt", "b/deep/c.txt", "closed/x", "locked.txt", "z1.txt", "z2.txt"} {
		put(t, ws, name, "one")
	}
	id, before := save(t, s, "one"), modes(t, ws)
	shell(t, ws, "rm z1.txt z2.txt closed/x; echo two > b/a.txt; chmod 000 locked.txt b/deep b; chmod 555 closed")
	defer shell(t, ws, "chmod -R u+rwx .")
	contains(t, overview(t, s), "cannot be read: locked.txt, b")
	save(t, s, "ls")
	contains(t, overview(t, s), "cannot be read: locked.txt, b")
	result := restore(t, s, Options{ID: id})
	for _, name := range []string{"b/a.txt", "b/deep/c.txt", "closed/x", "locked.txt", "z1.txt", "z2.txt"} {
		if got := text(t, ws, name); got != "one" {
			t.Errorf("%s holds %q", name, got)
		}
	}
	if after := modes(t, ws); after != before {
		t.Errorf("before:\n%s\nafter:\n%s", before, after)
	}
	contains(t, result.String(), "Your own rights were missing here, so they were added first: locked.txt, b, b/deep")
	restore(t, s, Options{ID: result.Undo})
	if got := text(t, ws, "b/a.txt"); got != "two\n" {
		t.Errorf("the undo must hold what could not be read: %q", got)
	}
}
