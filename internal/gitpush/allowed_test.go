package gitpush

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/guard"
	"gemfingers/internal/pathid"
)

const (
	demo  Address = "https://github.com/alice/demo.git"
	other Address = "https://github.com/alice/other.git"
)

// project is a data folder and a workspace of their own.
func project(t *testing.T) string {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	return t.TempDir()
}

func allow(t *testing.T, s *Store, a Address) {
	t.Helper()
	if err := s.Allow(a); err != nil {
		t.Fatal(err)
	}
	if !s.Allows(a) {
		t.Fatalf("%s is not approved after Allow", a)
	}
}

// fakeRepo stands for the repository that a push leaves.
func fakeRepo(t *testing.T, s *Store, a Address) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(s.repo(a), "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.repo(a), "ready"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s is still there: %v", path, err)
	}
}

func TestAnApprovalHoldsUntilItIsTakenBack(t *testing.T) {
	ws := project(t)
	open, terminal := Open(ws), Open(ws)
	if open.Allows(demo) {
		t.Fatal("approved without the owner")
	}
	if entries, _ := os.ReadDir(config.Dir()); len(entries) != 0 {
		t.Fatal("a question writes to the disk")
	}
	allow(t, open, demo)
	fakeRepo(t, open, demo)
	file := filepath.Join(open.folder(demo), "allowed.json")
	for path, mode := range map[string]os.FileMode{file: 0o600, open.folder(demo): 0o700, filepath.Dir(open.folder(demo)): 0o700} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", path, info.Mode(), err)
		}
	}
	before, _ := os.Stat(file)
	allow(t, terminal, demo)
	if after, _ := os.Stat(file); !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Error("an approval that is there is written again")
	}
	if entries, _ := os.ReadDir(open.folder(demo)); len(entries) != 2 {
		t.Errorf("something is left beside the approval: %v", entries)
	}
	removed, err := Remove(string(demo), "")
	if err != nil || len(removed) != 1 || removed[0].Address != demo || removed[0].Workspace != pathid.Canonical(ws) || removed[0].Added == "" {
		t.Fatalf("%+v %v", removed, err)
	}
	if open.Allows(demo) {
		t.Error("the open store still allows it")
	}
	gone(t, open.folder(demo))
	allow(t, open, demo)
}

func TestAnApprovalIsForOneProjectAndOneAddress(t *testing.T) {
	ws := project(t)
	s, second := Open(ws), Open(t.TempDir())
	allow(t, s, demo)
	for _, a := range []Address{other, "https://github.com/alice/demo", "https://github.com/Alice/demo.git", "http://github.com/alice/demo.git", ""} {
		if s.Allows(a) {
			t.Errorf("%q is approved too", a)
		}
	}
	if second.Allows(demo) {
		t.Error("another project is approved too")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	if !Open(link).Allows(demo) {
		t.Error("the same folder through a link is not approved")
	}
	// A file that is copied to another place.
	raw, err := os.ReadFile(filepath.Join(s.folder(demo), "allowed.json"))
	if err != nil {
		t.Fatal(err)
	}
	for folder, allows := range map[string]func() bool{
		s.folder(other):     func() bool { return s.Allows(other) },
		second.folder(demo): func() bool { return second.Allows(demo) },
	} {
		put(t, folder, string(raw))
		if allows() {
			t.Errorf("a copy in %s is an approval", folder)
		}
	}
	list, err := List()
	if len(list) != 1 || list[0].Address != demo || err == nil || strings.Count(err.Error(), "allowed.json") != 2 {
		t.Errorf("the list with two copies: %+v %v", list, err)
	}
}

func put(t *testing.T, folder, text string) {
	t.Helper()
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "allowed.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestABrokenFileIsNoApproval(t *testing.T) {
	ws := project(t)
	s := Open(ws)
	if list, err := List(); len(list) != 0 || err != nil {
		t.Fatalf("the empty list: %v %v", list, err)
	}
	allow(t, s, other)
	for _, text := range []string{"", "{", "null", "{}", "[]", `{"workspace":"` + pathid.Canonical(ws) + `"}`, `{"address":"` + string(demo) + `"}`} {
		put(t, s.folder(demo), text)
		if s.Allows(demo) {
			t.Errorf("%q is an approval", text)
		}
		list, err := List()
		if len(list) != 1 || list[0].Address != other || err == nil || !strings.Contains(err.Error(), filepath.Join(s.folder(demo), "allowed.json")) {
			t.Errorf("%q: the list is %v, %v", text, list, err)
		}
	}
	// The owner can approve it again, and take back what nobody can read.
	allow(t, s, demo)
	put(t, s.folder(demo), "{")
	if removed, err := Remove(string(demo), ""); err != nil || len(removed) != 1 || removed[0].Address != demo {
		t.Errorf("%+v %v", removed, err)
	}
	gone(t, s.folder(demo))
	if _, err := List(); err != nil {
		t.Error(err)
	}
}

func TestRemoveTakesBothFormsOfTheAddress(t *testing.T) {
	first := project(t)
	second := t.TempDir()
	one, two := Open(first), Open(second)
	for _, address := range []string{string(demo), demo.Name(), " " + demo.Name() + " "} {
		allow(t, one, demo)
		allow(t, two, demo)
		allow(t, one, other)
		fakeRepo(t, one, demo)
		fakeRepo(t, two, demo)
		if removed, err := Remove(address, second); err != nil || len(removed) != 1 || removed[0].Workspace != pathid.Canonical(second) {
			t.Fatalf("%s: %+v %v", address, removed, err)
		}
		if two.Allows(demo) || !one.Allows(demo) {
			t.Errorf("%s: --workspace took the wrong project", address)
		}
		gone(t, two.folder(demo))
		if _, err := os.Stat(one.repo(demo)); err != nil {
			t.Error(err)
		}
		allow(t, two, demo)
		if removed, err := Remove(address, ""); err != nil || len(removed) != 2 {
			t.Errorf("%s: %+v %v", address, removed, err)
		}
		if one.Allows(demo) || two.Allows(demo) || !one.Allows(other) {
			t.Errorf("%s: the wrong ones are left", address)
		}
		gone(t, one.repo(demo))
	}
	for _, address := range []string{"", "github.com", "github.com/alice", "github.com/alice/demo", "../..", "*"} {
		if removed, err := Remove(address, ""); err != nil || len(removed) != 0 {
			t.Errorf("%q: %+v %v", address, removed, err)
		}
	}
	if !one.Allows(other) {
		t.Error("an unknown address took an approval")
	}
}

// The address of a test server has another start. The project folder can be gone.
func TestRemoveOfALocalAddressAndAFolderThatIsGone(t *testing.T) {
	project(t)
	ws := filepath.Join(pathid.Canonical(t.TempDir()), "gone")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	const local Address = "http://127.0.0.1:1234/demo.git"
	allow(t, Open(ws), local)
	if err := os.Remove(ws); err != nil {
		t.Fatal(err)
	}
	if removed, err := Remove(local.Name(), ws); err != nil || len(removed) != 1 {
		t.Errorf("%+v %v", removed, err)
	}
}

func TestTheListHasAFixedOrder(t *testing.T) {
	first := project(t)
	one, two := Open(first), Open(t.TempDir())
	for _, s := range []*Store{two, one} {
		allow(t, s, other)
		allow(t, s, demo)
	}
	list, err := List()
	if err != nil || len(list) != 4 {
		t.Fatalf("%v %v", list, err)
	}
	if !slices.IsSortedFunc(list, compare) || list[0].Address != demo || list[1].Address != demo || list[2].Address != other {
		t.Errorf("%v", list)
	}
}

// What a command could change here, the owner would never see.
func TestTheApprovalsAreClosedForCommandsAndFileTools(t *testing.T) {
	s := Open(project(t))
	for _, path := range []string{filepath.Join(config.Dir(), "push"), s.folder(demo), filepath.Join(s.folder(demo), "allowed.json"), filepath.Join(s.repo(demo), "config")} {
		if !guard.IsSensitive(path) {
			t.Errorf("%s is open", path)
		}
	}
	allow(t, s, demo)
	if !guard.IsSensitive(filepath.Join(s.folder(demo), "allowed.json")) {
		t.Error("the approval is open")
	}
}
