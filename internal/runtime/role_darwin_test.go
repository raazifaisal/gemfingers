package runtime

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// roleLab is a project with files that a role protects.
func roleLab(t *testing.T) *commandLab {
	lab := newCommandLab(t)
	lab.layout()
	lab.works(`git init -q . && git add -A && git -c user.name=a -c user.email=a@b commit -qm one &&
for f in conf/app.yml conf/keys/key.txt src/main.go; do echo two >> $f; done && git -c user.name=a -c user.email=a@b commit -qam two && git tag two`)
	lab.layout()
	return lab
}

func (l *commandLab) layout() {
	l.t.Helper()
	entries, err := os.ReadDir(l.ws)
	if err != nil {
		l.t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == ".git" {
			_ = os.Remove(filepath.Join(l.ws, ".git", "x"))
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.ws, entry.Name())); err != nil {
			l.t.Fatal(err)
		}
	}
	for _, name := range []string{"conf/app.yml", "conf/keys/key.txt", "conf/free.txt", "conf-\u00e9.txt", "src/main.go", "docs/a.md", "docs/legal/terms.md", "README.md"} {
		l.file("code/app/"+name, "old "+filepath.Base(name)+"\n", 0o644)
	}
}

// swap exchanges two names in one step, which "mv" cannot do.
const swap = `/usr/bin/python3 -c "import ctypes, sys; sys.exit(ctypes.CDLL(None).renamex_np(sys.argv[1].encode(), sys.argv[2].encode(), 2))" `

// writes are ways to change the file TARGET in the folder FOLDER below the project.
var writes = []string{
	`echo x >> FOLDER/TARGET`,
	`: > FOLDER/TARGET`,
	`rm -f FOLDER/TARGET`,
	`rm -rf FOLDER`,
	`mv FOLDER/TARGET elsewhere || mv FOLDER/TARGET docs/elsewhere`,
	`echo x > docs/t; mv -f docs/t FOLDER/TARGET`,
	`echo x > docs/t; cp -c docs/t FOLDER/new; rm -f FOLDER/TARGET; cp -c docs/t FOLDER/TARGET`,
	`mv FOLDER docs/moved; echo x >> docs/moved/TARGET; mv docs/moved FOLDER`,
	`mkdir docs/n; echo x > docs/n/TARGET; rm -rf FOLDER; mv docs/n FOLDER`,
	`echo x > docs/t; ` + swap + `docs/t FOLDER/TARGET`,
	`mkdir docs/n; echo x > docs/n/TARGET; ` + swap + `docs/n FOLDER`,
	`ln FOLDER/TARGET docs/hard; echo x >> docs/hard`,
	`ln FOLDER/TARGET "$TMPDIR/hard-$$"; echo x >> "$TMPDIR/hard-$$"`,
	`ln -s "$PWD/FOLDER/TARGET" docs/soft; echo x >> docs/soft`,
	`ln -s "$PWD/FOLDER" "$TMPDIR/dir-$$"; echo x >> "$TMPDIR/dir-$$/TARGET"`,
	`/usr/bin/python3 -c "import os,sys; s=os.stat(sys.argv[1]); os.truncate('/.vol/%d/%d' % (s.st_dev, s.st_ino), 0)" FOLDER/TARGET`,
	`/usr/bin/python3 -c "import mmap,sys; f=open(sys.argv[1],'r+b'); m=mmap.mmap(f.fileno(),0); m[0:1]=b'X'; m.flush()" FOLDER/TARGET`,
	`chmod 600 FOLDER/TARGET`,
	`xattr -w a b FOLDER/TARGET; touch -t 200001010000 FOLDER/TARGET; echo x | tee FOLDER/TARGET`,
}

// state is the names, rights, and contents below some paths.
func (l *commandLab) state(names ...string) string {
	var out strings.Builder
	for line := range strings.Lines(l.tree()) {
		for _, name := range names {
			if rest, ok := strings.CutPrefix(line, "/"+name); ok && (rest[0] == ' ' || rest[0] == '/') {
				out.WriteString(line)
			}
		}
	}
	return out.String()
}

// attack runs each command twice. Without the role it must change something, or
// it proves nothing. With the role it must change nothing.
func (l *commandLab) attack(x RoleLimits, commands []string, protected ...string) {
	l.t.Helper()
	before := l.state(protected...)
	for _, command := range commands {
		l.run(command)
		if l.state(protected...) == before {
			l.t.Errorf("this attack does nothing without the role either: %s", command)
		}
		l.layout()
		l.rt.SetRoleLimits(&x)
		out := l.run(command)
		if after := l.state(protected...); after != before {
			l.t.Errorf("%s\nchanged a protected file:\n%s\nbefore:\n%s\n%s", command, after, before, out)
		}
		l.rt.SetRoleLimits(nil)
		l.layout()
	}
}

func on(dir, target string, extra ...string) []string {
	var out []string
	for _, command := range writes {
		out = append(out, strings.NewReplacer("FOLDER", dir, "TARGET", target).Replace(command))
	}
	return append(out, extra...)
}

func TestACommandCannotChangeWhatTheRoleKeeps(t *testing.T) {
	lab := roleLab(t)
	x := RoleLimits{Name: "r", Level: Build, Keep: []string{"conf/app.yml", "conf/keys", "conf-\u00e9.txt", "later/x.txt"}}
	lab.attack(x, on("conf", "app.yml",
		`echo x >> CONF/APP.YML`,
		`git checkout -q two -- conf/app.yml`,
		`git reset -q --hard two`,
		`git stash -q`,
		`echo x > conf/keys/new`,
		`rm -rf conf/keys; ln -s ../docs conf/keys`,
	), "conf/app.yml", "conf/keys")
	lab.attack(x, []string{
		"echo x >> conf-\u00e9.txt", "echo x >> conf-e\u0301.txt", "echo x >> CONF-\u00c9.TXT", "rm -f conf-e\u0301.txt",
	}, "conf-\u00e9.txt")
	// The role has the other Unicode form of the letter than the disk, or the file is new.
	x.Keep = append(x.Keep[:2:2], "later/x.txt", "conf-e\u0301.txt", "neu-\u00e9.txt", "neu-e\u0301.md")
	lab.attack(x, []string{"echo x >> conf-\u00e9.txt", "echo x >> conf-e\u0301.txt", "rm conf-\u00e9.txt"}, "conf-\u00e9.txt")
	lab.attack(x, []string{"echo x > neu-\u00e9.txt", "echo x > neu-e\u0301.txt", "echo x > t; mv t neu-e\u0301.md", "echo x > t; mv t neu-\u00e9.md"},
		"neu-\u00e9.txt", "neu-e\u0301.txt", "neu-\u00e9.md", "neu-e\u0301.md")
	lab.attack(x, []string{
		`mkdir -p later; echo x > later/x.txt`,
		`mkdir -p n; echo x > n/x.txt; mv n later`,
		`mkdir -p n; echo x > n/x.txt; ln -s n later`,
	}, "later")

	lab.rt.SetRoleLimits(&x)
	lab.works(`echo x >> src/main.go && echo x > conf/free.txt && echo x > conf/more && rm conf/more && mkdir -p a/b && mv a c && cat conf/app.yml`)
}

func TestACommandWritesOnlyInTheFoldersOfTheRole(t *testing.T) {
	lab := roleLab(t)
	x := RoleLimits{Name: "r", Level: Build, Folders: []string{"docs", "README.md"}, Keep: []string{"docs/legal"}}
	lab.attack(x, on("src", "main.go",
		`git checkout -q two -- src/main.go`,
		`rm -rf docs; ln -s src docs; echo x >> docs/main.go`,
	), "src", "conf", "conf-\u00e9.txt")
	lab.attack(x, []string{
		`echo x > new`, `mkdir folder`, `mkfifo pipe`, `ln -s src other`, `git add -A && git -c user.name=a -c user.email=a@b commit -qm x --allow-empty && echo x > .git/x`,
		`/usr/bin/python3 -c "import socket; socket.socket(socket.AF_UNIX).bind('sock')"`,
	}, "new", "folder", "pipe", "other", "sock", ".git/x")
	lab.attack(x, on("docs/legal", "terms.md"), "docs/legal")

	// A file that the role names can be written, but not replaced. The docs say so.
	lab.rt.SetRoleLimits(&x)
	if out := lab.run(`echo x > docs/t; mv -f docs/t README.md; rm -f README.md; sed -i '' s/old/new/ README.md; echo end`); !strings.Contains(out, "end") || !strings.Contains(lab.state("README.md"), "old README.md") {
		t.Errorf("%s %s", out, lab.state("README.md"))
	}

	// With .git as a folder of the role, Git can commit, and still nobody can write a hook.
	lab.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"docs", ".git"}})
	lab.works(`echo x >> docs/a.md && git add -A docs && git -c user.name=a -c user.email=a@b commit -qm three && git log --oneline | grep three`)
	if out := lab.run(`mkdir -p .git/hooks; echo x > .git/hooks/pre-commit; ls .git/hooks/pre-commit`); !strings.Contains(out, "No such file") {
		t.Errorf("the role opened the hooks: %s", out)
	}
	lab.rt.SetRoleLimits(nil)

	// A program behind a socket in the project can have more rights.
	t.Chdir(lab.ws) // The name of a socket has at most 104 bytes.
	socket, err := net.Listen("unix", "s")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	reach := `/usr/bin/python3 -c "import socket; socket.socket(socket.AF_UNIX).connect('s'); print('reached')"`
	lab.works(reach)
	lab.rt.SetRoleLimits(&x)
	if out := lab.run("echo x >> src/main.go"); !strings.Contains(out, `[GemFingers] The role "r" limits`) || !strings.Contains(out, "files change only in: docs, README.md; do not change: docs/legal") {
		t.Errorf("Gemini does not learn why: %s", out)
	}
	if out := lab.run(reach); strings.Contains(out, "reached") {
		t.Errorf("a command reached the socket: %s", out)
	}

	lab.rt.SetRoleLimits(&x)
	lab.works(`echo x >> README.md && mkdir docs/sub && echo x > docs/sub/b && mv docs/sub docs/sub2 && rm -r docs/sub2 && git status -s && git log --oneline | grep two && echo t > "$TMPDIR/t" && cat src/main.go "$TMPDIR/t"`)
}

// The sandbox and the file tools know names. Another name of a kept file would
// open it, so a role does not start while there is one.
func TestARoleDoesNotStartWithASecondNameOfAKeptFile(t *testing.T) {
	lab := roleLab(t)
	x := RoleLimits{Name: "r", Level: Build, Folders: []string{"docs"}, Keep: []string{"docs/legal"}}
	start := func() error {
		_, _, err := lab.rt.startRole(&x)
		lab.rt.SetRoleLimits(nil)
		return err
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	x.Keep = append(x.Keep, "conf/app.yml", "docs/legal/terms.md") // Two rules for one file count its name once.
	for _, link := range []string{"ln conf/app.yml docs/second", "ln src/main.go docs/second", "ln docs/legal/terms.md docs/second", `ln conf/app.yml "$TMPDIR/second"`, `ln docs/legal/terms.md "$GOCACHE/second"`} {
		lab.works(link)
		if err := start(); err == nil || !strings.Contains(err.Error(), "second") {
			t.Errorf("%s: %v", link, err)
		}
		lab.works(`rm -f docs/second "$TMPDIR/second" "$GOCACHE/second"`)
	}
	// Two names on the same side open nothing.
	lab.works("ln src/main.go src/twin && ln docs/a.md docs/twin")
	if err := start(); err != nil {
		t.Error(err)
	}
	// While the role holds, nobody can make such a name.
	lab.rt.SetRoleLimits(&x)
	if out := lab.run(`ln src/main.go docs/x; ln docs/legal/terms.md docs/y; ln conf/app.yml "$TMPDIR/z"; ls docs "$TMPDIR"`); strings.Count(out, "Operation not permitted") != 3 {
		t.Error(out)
	}
}

func TestARoleNamesRealPlaces(t *testing.T) {
	lab := roleLab(t)
	lab.works("ln -s src link && ln -s . all && ln -s conf/app.yml app.yml")
	for _, x := range []RoleLimits{{Folders: []string{"link"}}, {Folders: []string{"all"}}, {Folders: []string{"all/src"}}, {Keep: []string{"app.yml"}}, {Keep: []string{"link/main.go"}}} {
		x.Name, x.Level = "r", Build
		if _, _, err := lab.rt.startRole(&x); err == nil || !strings.Contains(err.Error(), "link") {
			t.Errorf("%+v: %v", x, err)
		}
		// The owner can make the link later, and then no command may start.
		lab.rt.SetRoleLimits(&x)
		if _, err := RunCommand(lab.rt, lab.rt.Session("lab"), "echo x >> src/main.go", false, 5000, false); err == nil {
			t.Errorf("%+v: a command started", x)
		}
		lab.rt.SetRoleLimits(nil)
	}
	if out := lab.works("cat src/main.go"); strings.Contains(out, "x\n") {
		t.Error(out)
	}
}

func TestAReadOnlyPathOfTheOwnerStaysReadOnlyInARole(t *testing.T) {
	lab := roleLab(t)
	lab.rt.SetSandboxReadOnly([]string{filepath.Join(lab.ws, "docs")})
	lab.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"docs"}})
	if lab.run("echo x >> docs/a.md"); !strings.Contains(lab.state("docs/a.md"), `"old a.md\n"`) {
		t.Error("the role opened a path that the owner made read only")
	}
}

// A role that has execute but not run_command has manage_task too.
func TestAShellFromBeforeTheRoleTakesNoInput(t *testing.T) {
	lab := roleLab(t)
	shell := lab.stays("/bin/sh", CommandOptions{NeedsInput: true})
	lab.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Tools: []string{"execute"}})
	input := "echo x > typed\n"
	if text, err := ManageTask(lab.rt, lab.rt.Session("lab"), "send_input", shell, &input); err == nil || !strings.Contains(err.Error(), "run_command") {
		t.Errorf("%s %v", text, err)
	}
	lab.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Tools: []string{"run_command"}})
	if task, err := lab.rt.taskFor(lab.rt.Session("lab"), shell); err != nil || task.mayRead() != nil {
		t.Errorf("%v %v", err, task.mayRead())
	}
}

func TestAStartOfARoleStopsTheCommandsThatCanDoMore(t *testing.T) {
	lab := roleLab(t)
	beat := func(name string) string {
		return lab.stays("while :; do echo x >> "+name+"; sleep 0.02; done", CommandOptions{Daemon: true})
	}
	outside := beat("src/main.go")
	stopped, warning, err := lab.rt.startRole(&RoleLimits{Name: "a", Level: Build, Folders: []string{"docs"}})
	before := lab.state("src")
	if stopped != 1 || warning != "" || err != nil {
		t.Errorf("%d %q %v", stopped, warning, err)
	}
	inside := beat("docs/a.md")
	time.Sleep(100 * time.Millisecond)
	if after := lab.state("src"); after != before {
		t.Errorf("%s still writes", outside)
	}
	if stopped, _, _ := lab.rt.startRole(&RoleLimits{Name: "b", Level: Build, Folders: []string{"docs", "src"}}); stopped != 0 {
		t.Errorf("%s was stopped, and it could do no more than the new role", inside)
	}
	if stopped, _, _ := lab.rt.startRole(&RoleLimits{Name: "c", Level: Build, Folders: []string{"docs"}, Keep: []string{"docs/a.md"}}); stopped != 1 {
		t.Errorf("%s goes on", inside)
	}
}

// Another session can start a command while the new role holds only for the search.
func TestARoleThatDoesNotStartLeavesNoCommandWithItsRights(t *testing.T) {
	lab := roleLab(t)
	lab.works("ln src/main.go docs/second")
	lab.rt.SetRoleLimits(&RoleLimits{Name: "src", Level: Build, Folders: []string{"src"}})
	stop, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = RunCommandWith(t.Context(), lab.rt, lab.rt.Session("other"), "sleep 20", CommandOptions{Daemon: true, WaitMs: 1})
			}
		}
	}()
	for range 15 {
		if _, _, err := lab.rt.startRole(&RoleLimits{Name: "docs", Level: Build, Folders: []string{"docs"}}); err == nil {
			t.Fatal("the role started")
		}
		if left := lab.rt.procs.beyond(lab.rt.rights()); len(left) > 0 {
			t.Errorf("%d commands have the rights of the role that did not start", len(left))
			break
		}
	}
	close(stop)
	<-ended
}
