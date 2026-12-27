package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/config"
)

func testBox(workspace, home string) sandbox {
	return sandbox{
		workspace: Canonical(workspace),
		home:      Canonical(home),
		dirs:      &sandboxDirs{home: "/data/run/1/home", tmp: "/data/run/1/tmp", cache: "/data/cache/x"},
	}
}

func TestSeatbeltProfileHidesHomeExceptWorkspaceAndAllowances(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	sshConfig := filepath.Join(home, ".ssh", "config")
	if err := os.MkdirAll(filepath.Dir(sshConfig), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sshConfig, []byte("Host demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	box := testBox(filepath.Join(home, "proj"), home)
	box.policy.AllowSSH = true
	box.readable = []string{filepath.Join(home, ".nvm")}
	box.readOnly = []string{filepath.Join(home, ".myapp")}
	box.denied = []string{filepath.Join(home, "proj", "audit.jsonl")}
	profile := seatbeltProfile(box)

	// The last matching rule wins, so the order is the policy.
	at := 0
	for _, want := range []string{
		`(subpath "` + box.home + `")`,
		`(subpath "` + box.home + `/.nvm")`,
		`(subpath "` + box.home + `/.ssh")`,
		`(subpath "` + box.home + `/.myapp")`,
		`(literal "` + box.home + `/.ssh/config")`,
		`(subpath "` + box.home + `/proj")`,
		`(literal "` + box.home + `/proj")`,
		`(regex #"/\.git/(modules/.+/)?(hooks|commondir)(/|$)")`,
		`(literal "` + box.home + `/proj/audit.jsonl")`,
	} {
		next := strings.Index(profile[at:], want)
		if next < 0 {
			t.Fatalf("%s is missing or too early:\n%s", want, profile)
		}
		at += next
	}

	box.policy = config.Policy{ShowHome: true}
	shown := seatbeltProfile(box)
	if strings.Contains(shown, `(subpath "`+box.home+`")`) || !strings.Contains(shown, `(subpath "`+box.home+`/Documents")`) {
		t.Fatalf("showHome must open the home folder but not the personal folders:\n%s", shown)
	}
}

func TestSeatbeltStringsCannotAddRules(t *testing.T) {
	box := testBox(`/work/a")) (allow default) ("`+"\n", "/home/me")
	if profile := seatbeltProfile(box); strings.Contains(profile, `a")) (allow default)`) {
		t.Fatalf("a folder name added a rule:\n%s", profile)
	}
}

func TestSafeSSHFilesHoldNoKeys(t *testing.T) {
	home := Canonical(t.TempDir())
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "known_hosts", "id_ed25519", "id_rsa"} {
		if err := os.WriteFile(filepath.Join(home, ".ssh", name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := strings.Join(safeSSHFiles(home), " ")
	if want := filepath.Join(home, ".ssh", "config") + " " + filepath.Join(home, ".ssh", "known_hosts"); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
