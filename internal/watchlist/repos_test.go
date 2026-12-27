package watchlist

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// repo is a shell function that makes a repository with a dangerous setting in
// the folder of its last argument.
const repo = `evil() { git init -q "$@"; for last; do :; done; git -C "$last" config core.fsmonitor evil; }; `

// "git status" in the project looks into every repository in the index, so one
// that the search misses starts a program outside the sandbox.
func TestDangerousSettingsAreFoundInEveryRepository(t *testing.T) {
	outside := t.TempDir()
	run(t, outside, "git init -q . && touch f && git add . && git commit -qm one")
	for name, test := range map[string]struct{ before, script, file string }{
		"deep":              {"", "evil d1/d2/d3/d4/d5", "d1/d2/d3/d4/d5/.git/config"},
		"below a known one": {"mkdir -p a/b/c", "evil a/b/c/d", "a/b/c/d/.git/config"},
		"ignored":           {"echo node_modules > .gitignore", "evil node_modules/a/b/c", "node_modules/a/b/c/.git/config"},
		"another name":      {"", "evil --separate-git-dir=store d", "store/config"},
		"a link":            {"", "evil d && mv d/.git d/x && ln -s x d/.git", "d/x/config"},
		"moved into place":  {"", "evil a && mkdir -p b/c/d && mv a/.git b/c/d/.git", "b/c/d/.git/config"},
		"common folder": {"", "evil a && mkdir -p b/.git && echo ref: refs/heads/main > b/.git/HEAD && mv a/.git store && echo ../../store > b/.git/commondir",
			"store/config"},
		"worktree": {"git commit -q --allow-empty -m one && git worktree add -q wt",
			"git config extensions.worktreeConfig true && git -C wt config --worktree core.fsmonitor evil", ".git/worktrees/wt/config.worktree"},
		"closed folder": {"", "evil a/b && chmod 311 a", "a/b/.git/config"},
		"submodule": {"git -c protocol.file.allow=always submodule --quiet add " + outside + " a/b/c/d",
			"git -C a/b/c/d config core.fsmonitor evil", ".git/modules/a/b/c/d/config"},
		// Git reads these two files up to the first zero byte.
		"zero byte in .git": {"", `evil --separate-git-dir=store d && printf 'gitdir: ../store\0x' > d/.git`, "store/config"},
		"zero byte in commondir": {"", `evil a && mkdir b && mv a/.git store && echo ref: refs/heads/main > b/HEAD && printf '../store\0x\n' > b/commondir && mkdir c && echo gitdir: ../b > c/.git`,
			"store/config"},
		// "git submodule update" uses a folder that is already there.
		"submodule without files":  {"", prepared("lib") + "true", ".git/modules/lib/config"},
		"HEAD in modules":          {"", prepared("lib") + "touch .git/modules/HEAD", ".git/modules/lib/config"},
		"modules as a Git folder":  {"", prepared("lib") + "cd .git/modules && mkdir objects refs && cp lib/HEAD .", ".git/modules/lib/config"},
		"HEAD next to a submodule": {"", prepared("a/lib") + "touch .git/modules/a/HEAD", ".git/modules/a/lib/config"},
		"submodule behind a link":  {"", prepared("lib") + "mv .git/modules/lib .git/x && ln -s ../x .git/modules/lib", ".git/x/config"},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			run(t, ws, test.before+"\ntrue")
			change(t, w, ws, "true")
			text := change(t, w, ws, repo+test.script)
			if !strings.Contains(text, "Removed from "+test.file+": core.fsmonitor") {
				t.Fatalf("text %q", text)
			}
			if raw, err := os.ReadFile(filepath.Join(ws, test.file)); err != nil || strings.Contains(string(raw), "evil") {
				t.Fatalf("%v %s", err, raw)
			}
		})
	}
}

// prepared is a script that makes the Git folder of a submodule without its files.
func prepared(name string) string {
	return "mkdir -p .git/modules/" + name + " && evil tmp && rm -rf .git/modules/" + name + " && mv tmp/.git .git/modules/" + name + " && "
}

func TestPlacesThatTheSearchCannotCheckAreNamed(t *testing.T) {
	outside := t.TempDir()
	for name, test := range map[string]struct{ script, want string }{
		"a file .git that leads out": {"mkdir -p a/b && echo gitdir: " + outside + " > a/b/.git", "changed: a/b/.git"},
		"through a link":             {"ln -s " + outside + " lnk && mkdir a && echo gitdir: ../lnk > a/.git", "changed: a/.git"},
		"a link .git that leads out": {"mkdir a && ln -s " + outside + " a/.git", "changed: a/.git"},
		"commondir that leads out":   {"git init -q a && echo " + outside + " > a/.git/commondir", "a/.git/commondir"},
		"closed folder":              {repo + "evil a/b && chmod 000 a", "could not be checked for Git settings and hooks that start programs: a."},
		"closed hooks":               {"git init -q a && mkdir -p a/.git/hooks && echo x > a/.git/hooks/pre-commit && chmod 311 a/.git/hooks", "a/.git/hooks"},
		"settings that are too large": {"git init -q a && git -C a config core.fsmonitor evil && head -c 1100000 /dev/zero | tr '\\0' '#' >> a/.git/config",
			"settings and hooks that start programs: a/.git/config."},
		"bare repository":            {"git init -q --bare a/b && git -C a/b config core.fsmonitor evil", "a/b/config"},
		"bare with commondir": {"git init -q --bare a && git -C a config core.fsmonitor evil && mkdir b && mv a/HEAD b/ && echo ../a > b/commondir",
			"changed: a/config"},
		"modules behind a link":    {"mkdir -p .git/m/lib && ln -s m .git/modules", "settings and hooks that start programs: .git/modules."},
		"submodules behind a link": {"mkdir -p .git/m/lib .git/modules && ln -s ../m .git/modules/a", "settings and hooks that start programs: .git/modules/a."},
		"submodule that leads out": {"mkdir -p .git/modules && ln -s " + outside + " .git/modules/a", "changed: .git/modules/a."},
		"old name for a remote":    {"mkdir .git/remotes && echo URL: x > .git/remotes/origin", "changed: .git/remotes/origin"},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			change(t, w, ws, "true")
			text := change(t, w, ws, test.script)
			time.Sleep(2 * recent)
			w.look()
			known, again := w.last.sums(), w.look().sums()           // The second one knows all folders already.
			run(t, ws, "chmod 755 a a/.git/hooks 2>/dev/null; true") // For the cleanup.
			if !strings.Contains(text, test.want) || !strings.Contains(strings.ToLower(text), "tell the owner") {
				t.Fatalf("text %q", text)
			}
			if !maps.Equal(known, again) {
				t.Fatalf("the look at folders that did not change is different: %q and %q", known, again)
			}
		})
	}
}

// Between two commands the settings are gone, so there is no older version to put back.
func TestLargeSettingsAfterADeleteAreNamed(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	change(t, w, ws, "rm .git/config")
	const large = "printf '[core]\n\tfsmonitor = evil\n' > .git/config && head -c 1100000 /dev/zero | tr '\\0' '#' >> .git/config"
	if text := change(t, w, ws, large); !strings.Contains(text, "settings and hooks that start programs: .git/config.") {
		t.Errorf("text %q", text)
	}
	if text := change(t, w, ws, "true"); text != "" {
		t.Errorf("said again: %q", text)
	}
}

// Commands can write into the package cache, so its settings cannot be trusted.
func TestAWayToAGitFolderInTheCacheIsRemoved(t *testing.T) {
	for name, script := range map[string]string{
		"a/b/.git":         `git init -q --separate-git-dir="$C/evil" a/b`,
		"a/.git":           `git init -q "$C/evil" && mkdir a && ln -s "$C/evil/.git" a/.git`,
		"a/.git/commondir": `git init -q "$C/evil" && git init -q a && echo "$C/evil/.git" > a/.git/commondir`,
		".git/modules":     `mkdir "$C/m" && ln -s "$C/m" .git/modules`,
	} {
		w, ws := project(t)
		cache := filepath.Join(os.Getenv("GEMFINGERS_HOME"), "cache")
		change(t, w, ws, "true")
		text := change(t, w, ws, "mkdir -p '"+cache+"' && C='"+cache+"' && "+script)
		if !strings.Contains(text, "Removed "+name+": it led Git") {
			t.Errorf("%s: %q", name, text)
		}
		if _, err := os.Lstat(filepath.Join(ws, name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there: %v", name, err)
		}
	}
}

// The owner can use Git behind the link, and "git push" runs the hooks there.
func TestALinkIntoTheCacheIsNamed(t *testing.T) {
	w, ws := project(t)
	run(t, ws, `mkdir -p "$GEMFINGERS_HOME/cache" && echo x > "$GEMFINGERS_HOME/cache/file"`)
	change(t, w, ws, `mkdir a && ln -s "$GEMFINGERS_HOME/cache/later" a/lib && ln -s "$GEMFINGERS_HOME/cache/file" a/file && ln -s / a/other && ln -s ../a a/in`)
	time.Sleep(2 * recent)
	if text := change(t, w, ws, "true"); text != "" {
		t.Fatalf("text %q", text)
	}
	if text := change(t, w, ws, `mkdir "$GEMFINGERS_HOME/cache/later"`); !strings.Contains(text, "changed: a/lib.") {
		t.Fatalf("text %q", text)
	}
}

func TestAPushToAPlaceThatIsNotSearchedIsPutBack(t *testing.T) {
	for _, script := range []string{
		`git remote set-url origin "$C/e.git"`, `git remote set-url --push origin "file://$C/e.git"`, `git config branch.main.pushRemote "file://host$C/%65.git"`,
		`git config remote.pushDefault "$C/e.git"`, `ln -s "$C" lnk && git config branch.main.remote ./lnk/e.git`,
		`git init -q --bare .git/cache.git && git remote set-url origin .git/cache`, `echo gitdir: "$C/e.git" > cache.git && git remote set-url origin ./cache`,
	} {
		w, ws := project(t)
		run(t, ws, "git remote add origin https://example.com/a.git")
		if text := change(t, w, ws, "git init -q --bare e.git && git remote add near ./e.git && git remote add far host:e.git"); text != "" {
			t.Fatalf("a normal remote: %q", text)
		}
		text := change(t, w, ws, `C="$GEMFINGERS_HOME/cache" && mkdir -p "$C" && git init -q --bare "$C/e.git" && `+script)
		if left := run(t, ws, "git config --local --list"); !strings.Contains(text, "Removed from .git/config") || strings.Contains(left, "cache") ||
			strings.Contains(left, "lnk") || strings.Contains(left, "host/") || !strings.Contains(left, "https://example.com/a.git") {
			t.Errorf("%s: %q\n%s", script, text, left)
		}
	}
}

// Each address takes time to check, and a command must not hold up the look.
func TestTooManyAddressesArePutBack(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git remote add origin https://example.com/a.git")
	change(t, w, ws, "true")
	script := `for i in $(seq %d); do printf '[remote "%s%%d"]\nurl = %s%%d\n' $i $i; done >> .git/config`
	if text := change(t, w, ws, fmt.Sprintf(script, 3*maxAddresses, "far", "https://example.com/")+"\n"+fmt.Sprintf(script, maxAddresses, "near", "../")); text != "" {
		t.Fatalf("text %q", text)
	}
	if text := change(t, w, ws, "git remote add more ../more"); !strings.Contains(text, "Removed from .git/config: remote.*.url") {
		t.Fatalf("text %q", text)
	}
}

func TestLimitsAreNamedAtTheStart(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "mkdir closed && chmod 000 closed")
	t.Cleanup(func() { run(t, ws, "chmod 755 closed") })
	want := "could not be checked for Git settings and hooks that start programs: closed."
	if text := startOnly(w, false); !strings.Contains(text, want) || len(Warnings(ws)) != 1 {
		t.Fatalf("text %q, warnings %+v", text, Warnings(ws))
	}
	if text := change(t, w, ws, "true"); !strings.Contains(text, want) {
		t.Fatalf("the first result says %q", text)
	}
	if text := change(t, w, ws, "true"); text != "" {
		t.Fatalf("said again: %q", text)
	}
}

func TestTooManyRepositoriesAreNamed(t *testing.T) {
	w, ws := project(t)
	w.Before(false)
	for i := range maxRepos {
		dir := filepath.Join(ws, fmt.Sprint("a", i), ".git")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if text := w.After(false); !strings.Contains(text, "the Git folders after the first 200") {
		t.Fatalf("text %q", text)
	}
	// The one that was there first is still checked.
	if text := change(t, w, ws, "git config core.fsmonitor x"); !strings.Contains(text, "Removed from .git/config") {
		t.Fatalf("text %q", text)
	}
}

func TestVeryDeepFoldersAreNamed(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	deep := strings.Repeat("a/", maxDepth+1)
	if text := change(t, w, ws, "mkdir -p "+deep); !strings.Contains(text, "could not be checked") {
		t.Fatalf("text %q", text)
	}
}

// A command cannot write into the hooks of a .git folder, but it can prepare a
// folder with another name and move it there.
func TestHooksOfEveryRepositoryAreNamed(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git init -q store && echo x > store/.git/hooks/a.sample")
	change(t, w, ws, "true")
	text := change(t, w, ws, "git init -q tmp && mv tmp/.git g && echo x > g/hooks/pre-commit && mkdir -p pkg/a/b && mv g pkg/a/b/.git")
	if !strings.Contains(text, "pkg/a/b/.git/hooks/pre-commit") || strings.Contains(text, "sample") {
		t.Fatalf("text %q", text)
	}
	if text := change(t, w, ws, "echo y > pkg/a/b/.git/hooks/pre-commit"); !strings.Contains(text, "pkg/a/b/.git/hooks/pre-commit") {
		t.Fatalf("text %q", text)
	}
	if text := change(t, w, ws, "touch a"); text != "" {
		t.Fatalf("text %q", text)
	}
}

func TestNormalWorkWithManyRepositoriesIsLeftAlone(t *testing.T) {
	w, ws := project(t)
	lib := t.TempDir()
	run(t, lib, "git init -q . && touch f && git add . && git commit -qm one")
	run(t, lib, "git -c protocol.file.allow=always submodule --quiet add "+lib+" inner && git commit -qm two")
	for _, script := range []string{
		"git commit -q --allow-empty -m one && git worktree add -q wt && git worktree add -q a/b/wt2",
		"git -c protocol.file.allow=always submodule --quiet add " + lib + " a/b/c/dep",
		"git -c protocol.file.allow=always submodule --quiet update --init --recursive",
		"git -C a/b/c/dep/inner config user.name x && git -C wt config user.email y",
		"git init -q --separate-git-dir=store d && git -C d remote add origin https://example.com/a.git",
		"git clone -q " + lib + " x/y/z/clone && git -C x/y/z/clone switch -qc new && git -C x/y/z/clone config push.default simple",
		"git worktree remove wt && git submodule --quiet deinit -f a/b/c/dep && git rm -qf a/b/c/dep && rm -rf x .git/modules",
	} {
		if text := change(t, w, ws, script); text != "" {
			t.Errorf("%s: %s", script, text)
		}
	}
}

func TestTheSearchReadsOnlyChangedFolders(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "mkdir -p a/b/c d")
	time.Sleep(2 * recent)
	w.look()
	kept := w.folders["a/b"].id
	if kept == (identity{}) {
		t.Skip("this system gives no identity")
	}
	run(t, ws, "touch a/b/c/x")
	w.look()
	if w.folders["a/b"].id != kept || w.folders["a/b/c"].id != (identity{}) {
		t.Fatalf("folders %+v", w.folders)
	}
}

func BenchmarkLook3000Files(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	for i := range 3000 {
		dir := filepath.Join(ws, fmt.Sprint("d", i%60), fmt.Sprint("s", i%7))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte("x"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	w := For(ws)
	for b.Loop() {
		w.look()
	}
}

// Each of the repositories has a remote, as after "git clone".
func BenchmarkFirstLook150Repositories(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	for i := range 150 {
		dir := filepath.Join(ws, fmt.Sprint("d", i), ".git")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for name, text := range map[string]string{
			"HEAD":   "ref: refs/heads/main\n",
			"config": "[remote \"origin\"]\n\turl = https://example.com/a.git\n[branch \"main\"]\n\tremote = origin\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	w := For(ws)
	for b.Loop() {
		w.last = nil
		w.look()
	}
}
