package gitpush

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

// lookValue is in the .env of the project, and must be in no result.
const lookValue = "Zx81kPq0vTn5LmWd9RcYh3Bs"

// lookProject is a project with one commit that the address has already.
type lookProject struct {
	t  *testing.T
	s  *Store
	ws string
}

const lookAddress = Address("https://git.example.com/a/demo.git")

func newLookProject(t *testing.T) *lookProject {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	for name, value := range map[string]string{
		"HOME": filepath.Join(root, "home"), "GEMFINGERS_HOME": filepath.Join(root, "data"), "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@localhost", "GIT_COMMITTER_NAME": "a", "GIT_COMMITTER_EMAIL": "a@localhost",
	} {
		t.Setenv(name, value)
	}
	p := &lookProject{t: t, ws: filepath.Join(root, "ws")}
	p.s = Open(p.ws)
	if err := errors.Join(os.Mkdir(p.ws, 0o755), os.Mkdir(filepath.Join(root, "home"), 0o755)); err != nil {
		t.Fatal(err)
	}
	p.write(".env", "API_KEY="+lookValue+"\n")
	p.write("old.txt", "old\n")
	p.sh(`git init -q -b main && echo .env > .git/info/exclude && git add . && git commit -qm first`)
	secretfile.For(p.ws).SetSources(secretfile.Sources{Files: func() []string { return []string{".env"} }})
	if err := p.s.open(t.Context(), lookAddress); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *lookProject) write(name, text string) {
	p.t.Helper()
	path := filepath.Join(p.ws, filepath.FromSlash(name))
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
		p.t.Fatal(err)
	}
}

func (p *lookProject) sh(script string) string {
	p.t.Helper()
	cmd := exec.Command("/bin/sh", "-ec", script)
	cmd.Dir = p.ws
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// known makes the present state the one that the address has.
func (p *lookProject) known(branch string) {
	p.t.Helper()
	p.sh("git push -qf '" + p.s.repo(lookAddress) + "' HEAD:refs/remote/" + branch)
}

// look gives the new commits to the store and looks at them. Each finding is
// "kind|message of the commit|file".
func (p *lookProject) look(ctx context.Context, branch string) (news News, found string, err error) {
	p.t.Helper()
	p.sh("git push -qf '" + p.s.repo(lookAddress) + "' HEAD:refs/new/x")
	news, err = p.s.Look(ctx, lookAddress, branch, p.sh("git rev-parse HEAD"))
	if all := fmt.Sprintf("%+v %v", news, err); strings.Contains(all, lookValue) {
		p.t.Errorf("the value is in the result: %s", all)
	}
	var lines []string
	for _, f := range news.Found {
		title := ""
		if f.Commit != "" {
			title = p.sh("git log -1 --format=%s " + f.Commit)
		}
		lines = append(lines, strings.ReplaceAll(string(f.What)+"|"+title+"|"+f.File, lookValue, "VALUE"))
	}
	return news, strings.Join(lines, "\n"), err
}

func (p *lookProject) want(branch string, commits, behind int, found ...string) {
	p.t.Helper()
	news, got, err := p.look(p.t.Context(), branch)
	if err != nil || news.Commits != commits || news.Behind != behind || got != strings.Join(found, "\n") {
		p.t.Errorf("%d commits, %d behind, %v, found:\n%s\nwant %d, %d:\n%s", news.Commits, news.Behind, err, got, commits, behind, strings.Join(found, "\n"))
	}
}

func TestLookAtEveryNewCommit(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.want("main", 0, 0)

	p.write("a.go", "package a\n")
	p.sh(`git add . && git commit -qm plain && git commit -q --allow-empty -m empty && git revert --no-edit HEAD~1 && git mv old.txt ':new.txt' && git commit -qm move`)
	p.want("main", 4, 0)

	p.sh(`git add -f .env && git commit -qm 'add env' && git rm -q --cached .env && git commit -qm 'remove env'`)
	p.want("main", 6, 0, "secret_file|add env|.env")

	p.write("src/config.go", "package src\n\nconst key = \""+lookValue+"\"\n")
	p.write(".github/workflows/ci.yml", "on: push\n")
	p.sh(`git add src .github && git commit -qm 'add config'`)
	p.write("src/config.go", "package src\n")
	p.sh(`git add src && git commit -qm 'clean config' && git commit -q --allow-empty -m 'title

the key is ` + lookValue + `' && git rm -q .github/workflows/ci.yml && git commit -qm 'no ci'`)
	p.want("main", 10, 0, "secret_file|add env|.env", "secret_value|add config|src/config.go", "secret_value|title|", "workflow|no ci|.github/workflows/ci.yml")
}

func TestLookFindsAWorkflowThatGoes(t *testing.T) {
	p := newLookProject(t)
	p.write(".github/workflows/a b.yml", "on: push\n")
	p.write("docs/.github/workflows/x.yml", "on: push\n")
	p.sh(`git add . && git commit -qm ci`)
	p.known("main")
	p.sh(`git rm -q '.github/workflows/a b.yml' && git commit -qm 'no ci' && git rm -q docs/.github/workflows/x.yml && git commit -qm other`)
	p.want("main", 2, 0, "workflow|no ci|.github/workflows/a b.yml")
}

// Of the commits that change a workflow, the owner must look at the one whose version
// will run. The others can be harmless.
func TestLookNamesTheWorkflowThatWillRun(t *testing.T) {
	const file, commit = ".github/workflows/ci.yml", " > .github/workflows/ci.yml && git add . && git commit -qm "
	p := newLookProject(t)
	p.write(file, "one\n")
	p.sh(`git add . && git commit -qm one && git tag one`)
	p.known("main")
	p.sh(`echo harmless` + commit + `harmless && echo evil` + commit + `evil && git tag evil && echo x > x && git add . && git commit -qm other`)
	p.want("main", 3, 0, "workflow|evil|"+file)

	// A merge that takes all of one side. Both orders, because Git can list either side first.
	for _, last := range []string{"evil", "harmless"} {
		p.sh(`git checkout -q -B a one && echo a` + commit + `harmless && git checkout -q -B b one && echo b` + commit + `evil
[ ` + last + ` = evil ] && git checkout -q a && git merge -q -s ours --no-edit -m merge b && git checkout -q b -- ` + file + ` && git commit -q --amend -m merge ||
git merge -q -s ours --no-edit -m merge a`)
		p.want("main", 3, 0, "workflow|evil|"+file)
	}

	// Changed and changed back: a commit in between can still be evil.
	p.sh(`git checkout -q -B c one && echo evil` + commit + `evil && echo one` + commit + `back`)
	p.want("main", 2, 0, "workflow|back|"+file)
}

// An old version of a workflow can have a hole that is repaired since then. The address
// knows the commit, but a branch would get this version again.
func TestLookFindsAnOldWorkflowThatComesBack(t *testing.T) {
	const file = ".github/workflows/ci.yml"
	p := newLookProject(t)
	p.write(file, "a hole\n")
	p.sh(`git add . && git commit -qm hole`)
	p.write(file, "repaired\n")
	p.write(".github/workflows/b.yml", "b\n") // An old branch does not have it, and what is not there does not run.
	p.sh(`git add . && git commit -qm repaired && git tag repaired`)
	p.known("main")
	p.sh(`git reset -q --hard $(git commit-tree -m merge -p HEAD -p HEAD~1 HEAD~1^{tree})`)
	p.want("main", 1, 0, "workflow|merge|"+file)

	// Without any new commit: a new branch, and a force.
	p.sh(`git checkout -q -B old repaired~1`)
	p.want("old", 0, 0, "workflow|hole|"+file)
	p.want("main", 0, 1, "workflow|hole|"+file)

	// What another branch there has now is not new.
	p.known("old")
	p.want("other", 0, 0)
	p.sh(`git checkout -q -B main repaired`)
	p.want("old", 0, 0)
}

func TestLookAtMerges(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	// Another person has put things there. A merge of them brings nothing new.
	p.write("theirs.txt", "key = "+lookValue+"\n")
	p.write(".github/workflows/ci.yml", "on: push\n")
	p.sh(`git checkout -q -b theirs && git add . && git add -f .env && git commit -qm theirs`)
	p.known("feat/theirs")
	p.sh(`rm -f .env && git checkout -q main && echo mine > mine.txt && git add . && git commit -qm mine && git merge -q --no-edit -m merge theirs`)
	p.want("main", 2, 0)

	// The merge itself changes a file that both sides have.
	p.sh(`git checkout -q -b evil HEAD~1 && git merge -q --no-commit theirs`)
	p.write("old.txt", "key = \""+lookValue+"\"\n")
	p.write("sub/id_rsa", "x\n")
	p.sh(`git add . && git commit -qm 'evil merge'`)
	p.want("evil", 2, 0, "secret_file|evil merge|sub/id_rsa", "secret_value|evil merge|old.txt")
}

func TestLookComparesWithTheAddressOnly(t *testing.T) {
	p := newLookProject(t)
	// The project says that everything is there. The address has nothing.
	p.sh(`git update-ref refs/remotes/origin/main HEAD`)
	p.want("main", 1, 0)

	p.known("main")
	p.sh(`echo 1 > 1 && git add . && git commit -qm 1 && echo 2 > 2 && git add . && git commit -qm 2`)
	p.known("main")
	p.sh(`git reset -q --hard HEAD~2 && echo 3 > 3 && git add . && git commit -qm 3`)
	p.want("main", 1, 2)
	p.want("mai", 1, 0)
	p.want("other", 1, 0)

	// A branch that exists there already tells nothing new with its name.
	p.want("x-"+lookValue, 1, 0, "secret_value|3|")
	p.known("x-" + lookValue)
	p.want("x-"+lookValue, 0, 0)
}

// The repository of the server has no old contents of files, only their names.
func TestLookSkipsContentsThatTheAddressHas(t *testing.T) {
	p := newLookProject(t)
	p.write("big/other.txt", "key = \""+lookValue+"\"\n")
	p.sh(`git add . && git commit -qm second && git init -q --bare ../srv.git && git -C ../srv.git config uploadpack.allowFilter true && git push -q ../srv.git main`)
	p.sh(`GIT_DIR='` + p.s.repo(lookAddress) + `' git fetch -q --no-tags --no-write-fetch-head --filter=blob:none "file://$(cd ../srv.git && pwd)" '+refs/heads/*:refs/remote/*'`)
	if out := p.sh(`ID=$(git rev-parse HEAD:big/other.txt) && echo $ID | GIT_NO_LAZY_FETCH=1 GIT_DIR='` + p.s.repo(lookAddress) + `' git cat-file --batch-check`); !strings.HasSuffix(out, "missing") {
		t.Fatalf("the test shows nothing, the content is there: %s", out)
	}
	p.sh(`git mv big/other.txt moved.txt && git commit -qm move`)
	p.write("new.txt", "key: '"+lookValue+"'\n")
	p.sh(`git add . && git commit -qm new`)
	// Only the new objects, as Import takes them. The push of look finds them there.
	p.sh(`printf '%s\n' HEAD ^HEAD~2 | git pack-objects --revs --stdout --no-sparse -q | GIT_DIR='` + p.s.repo(lookAddress) + `' git index-pack --stdin > /dev/null`)
	id := p.sh("git rev-parse HEAD")
	news, err := p.s.Look(t.Context(), lookAddress, "main", id)
	if err != nil || news.Commits != 2 || len(news.Found) != 1 || news.Found[0] != (Finding{SecretValue, id[:7], "new.txt"}) {
		t.Errorf("%+v %v", news, err)
	}
}

func TestLookHasLimits(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.write("picture.png", "\x89PNG\x00"+strings.Repeat("a", 2<<20))
	p.sh(`git add . && git commit -qm picture`)
	p.want("main", 1, 0)

	p.write("large1.txt", strings.Repeat("some text\n", 200_000))
	p.write("large2.txt", strings.Repeat("more text\n", 200_000))
	p.write("z.txt", "key = \""+lookValue+"\"\n")
	p.write("z.db", "\x00"+lookValue)
	p.sh(`git add . && git commit -qm large && git add -f .env && git commit -qm env`)
	p.want("main", 3, 0, "secret_value|large|z.db", "secret_value|large|z.txt", "secret_file|env|.env", "too_much||")

	defer func(b int64, d time.Duration) { lookBytes, lookTime = b, d }(lookBytes, lookTime)
	lookBytes = 100
	p.sh(`git reset -q --hard HEAD~2 && for i in 1 2 3 4; do echo "a file with more than thirty letters $i" > f$i; done && git add . && git commit -qm many`)
	p.write(".env", "API_KEY="+lookValue+"\n") // The reset took it away.
	p.write("z.txt", "key = \""+lookValue+"\"\n")
	p.sh(`git add . && git add -f .env && git commit -qm env`)
	p.want("main", 3, 0, "secret_file|env|.env", "too_much||") // Names count in any case.
	lookTime = time.Nanosecond
	p.want("main", 3, 0, "too_much||")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if news, err := p.s.Look(ctx, lookAddress, "main", p.sh("git rev-parse HEAD")); err == nil || len(news.Found) > 0 {
		t.Errorf("after the end of the call: %+v %v", news, err)
	}
}

func TestLookRefusesFilesOfLFS(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.write("a.psd", "version https://git-lfs.github.com/spec/v1\noid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\nsize 12345\n")
	p.sh(`git add . && git commit -qm lfs`)
	_, _, err := p.look(t.Context(), "main")
	var forGemini *toolerr.Error
	if !errors.As(err, &forGemini) || !strings.Contains(err.Error(), "Git LFS") || !strings.Contains(err.Error(), "terminal") {
		t.Errorf("%v", err)
	}
}

func TestLookNamesFilesSafely(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.write("dir\n1/x\x1b[2J\u202e/.env.local", "A=b\n")
	p.write("notes-"+lookValue+".md", "nothing\n")
	p.write(":100644 100644 a b M", "key = \""+lookValue+"\"\n")
	p.write("ünï/id_rsa", "x\n")
	p.write("secrets.json", `{"greeting": "hello", "password_label": "Your password", "k": "`+lookValue+`"}`)
	p.write("words/secrets.json", `{"greeting": "hello", "password_label": "Your password"}`)
	p.sh(`cp secrets.json other.txt && git add . && git commit -qm names`)
	p.want("main", 1, 0, "secret_file|names|dir?1/x?[2J?/.env.local", "secret_value|names|notes-[HIDDEN:API_KEY].md", "secret_file|names|ünï/id_rsa",
		"secret_value|names|:100644 100644 a b M", "secret_value|names|other.txt", "secret_value|names|secrets.json")
}

func TestLookTakesOnlyACommit(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.sh(`echo 1 > 1 && git add . && git commit -qm 1 && git tag -a -m "` + lookValue + `" v1 && git push -q '` + p.s.repo(lookAddress) + `' v1:refs/new/tag`)
	for _, id := range []string{"", "HEAD", "--all", strings.Repeat("1", 40), p.sh("git rev-parse HEAD:1"), p.sh("git rev-parse HEAD^{tree}"), p.sh("git rev-parse v1"), p.sh("git rev-parse HEAD") + "\n"} {
		news, err := p.s.Look(t.Context(), lookAddress, "main", id)
		if err == nil || news.Commits > 0 || strings.Contains(err.Error(), lookValue) {
			t.Errorf("%q: %+v %v", id, news, err)
		}
	}
}

func TestLookFindsAValueInABinaryFile(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	wide := func(s string) (out string) {
		for _, c := range []byte(s) {
			out += string([]byte{c, 0})
		}
		return out
	}
	p.write("config.pyc", "\xcb\r\r\n\x00\x00\x00\x00\xda\x03KEY\xda\x18"+lookValue+"\xa9\x00")
	p.write("late.db", strings.Repeat("\x00row", 30_000)+lookValue)
	p.write("utf16.txt", "\xff\xfe"+wide("key = "+lookValue+"\r\n"))
	p.write("utf16be.txt", "\xfe\xff\x00"+strings.TrimSuffix(wide("key = "+lookValue), "\x00"))
	p.write("picture.png", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"+strings.Repeat("\x00\x07\xfesome bytes", 9000))
	p.sh(`git add . && git commit -qm c`)
	p.want("main", 1, 0, "secret_value|c|config.pyc", "secret_value|c|late.db", "secret_value|c|utf16.txt", "secret_value|c|utf16be.txt")
}

func TestLookFindsMoreNames(t *testing.T) {
	p := newLookProject(t)
	p.known("main")
	p.write("a/credentials.json", `{"username": "alice", "password": "Tr0ub4dor&3"}`)
	p.write("Credentials.csv", "user,password\nalice,simple\n")
	for _, name := range []string{"cert.P12", "cert.pfx", "release.jks", "release.keystore"} {
		p.write(name, "0\x82\x00")
	}
	p.write("credentials.example.json", `{"password": "yours"}`)
	p.write("lang/credentials.json.md", "nothing\n")
	p.sh(`git add . && git commit -qm files`)
	p.want("main", 1, 0, "secret_file|files|Credentials.csv", "secret_file|files|a/credentials.json", "secret_file|files|cert.P12",
		"secret_file|files|cert.pfx", "secret_file|files|release.jks", "secret_file|files|release.keystore")
	p.known("main")

	p.sh(`GIT_AUTHOR_NAME=` + lookValue + ` git commit -q --allow-empty -m author && GIT_COMMITTER_EMAIL=` + lookValue + `@localhost git commit -q --allow-empty -m mail && git commit -q --allow-empty -m plain`)
	p.sh(`git update-index --add --cacheinfo 160000,$(git rev-parse HEAD),sub-` + lookValue + ` && git update-index --add --cacheinfo 160000,$(git rev-parse HEAD),sub && git commit -qm submodule`)
	p.want("main", 4, 0, "secret_value|author|", "secret_value|mail|", "secret_value|submodule|sub-[HIDDEN:API_KEY]")
}
