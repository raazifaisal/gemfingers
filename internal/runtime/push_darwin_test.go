package runtime

import (
	"bytes"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/gitcmd"
)

type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("nobody takes it") }

// The new commits leave the project as a stream, from a Git in the sandbox.
func TestTheSandboxGivesNewCommitsAsAStream(t *testing.T) {
	rt := newTestRuntime(t, 2000)
	ws := rt.Root()
	sh := exec.Command("/bin/sh", "-c", `git init -q -b main . && git config user.name A && git config user.email a@localhost &&
echo one > a && git add a && git commit -qm one && head -c 400000 /dev/urandom > b && git add b && git commit -qm two && git rev-parse HEAD HEAD~1`)
	sh.Dir = ws
	ids, err := sh.Output()
	if err != nil {
		t.Skip("no git: ", err)
	}
	id := strings.Fields(string(ids))
	program, err := gitcmd.Find(ws, "/")
	if err != nil {
		t.Fatal(err)
	}
	export := func(want string) *exec.Cmd {
		cmd := program.Reading(t.Context(), ws, filepath.Join(ws, ".git"), "-c", "pack.useBitmaps=false", "pack-objects", "--revs", "--stdout", "--no-sparse", "--delta-base-offset", "-q")
		cmd.Stdin = strings.NewReader(want)
		return cmd
	}
	var pack bytes.Buffer
	if problems, late, err := rt.confined(t.Context(), export(id[0]+"\n^"+id[1]+"\n"), &pack, 20*time.Second, ""); err != nil || late || pack.Len() < 400_000 || !bytes.HasPrefix(pack.Bytes(), []byte("PACK")) {
		t.Fatalf("%d bytes, late %v, %v: %s", pack.Len(), late, err, problems)
	}
	if n := pack.Bytes()[11]; n != 3 { // A commit, a list of files, and b.
		t.Errorf("%d objects, not only the new ones", n)
	}
	if problems, _, err := rt.confined(t.Context(), export(strings.Repeat("1", 40)+"\n"), &pack, 20*time.Second, ""); err == nil || !strings.Contains(string(problems), "fatal: bad object") {
		t.Errorf("an unknown commit: %v %s", err, problems)
	}
	if _, _, err := rt.confined(t.Context(), export(id[0]+"\n"), closedWriter{}, 20*time.Second, ""); err == nil || err.Error() != "nobody takes it" {
		t.Errorf("the end of the import does not end the export: %v", err)
	}

	set := func(writable string) error {
		_, _, err := rt.confined(t.Context(), program.Reading(t.Context(), ws, filepath.Join(ws, ".git"), "update-ref", "refs/remotes/origin/main", id[0]), &pack, 5*time.Second, writable)
		return err
	}
	if set("") == nil {
		t.Error("it wrote without the right")
	}
	if err := set(filepath.Join(ws, ".git")); err != nil {
		t.Error(err)
	}
}
