package guard

import (
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/pathid"
)

// The guard judges random clean-up lines. For each line that it lets through, a
// real shell prints the targets with "show" in the place of "rm -rf". None of
// them may be the project, a folder above it, or everything in it.
func TestTargetsOfAllowedLinesAreNotTheProject(t *testing.T) {
	ws, sandboxHome := cleanupProject(t)
	project, shell := pathid.Canonical(ws), "/bin/zsh"
	if _, err := os.Stat(shell); err != nil {
		t.Skip("no zsh")
	}
	bin, printed := t.TempDir(), filepath.Join(t.TempDir(), "printed")
	script := "#!/bin/sh\nfor name; do printf '%s\\t%s\\n' \"$(pwd -P)\" \"$name\"; done >>" + printed + "\n"
	if err := os.WriteFile(filepath.Join(bin, "show"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewSource(1))
	pick := func(items ...string) string { return items[random.Intn(len(items))] }
	allowed := 0
	for range 400 {
		line := ""
		for n := random.Intn(4); n > 0; n-- {
			line += pick("cd sub", "cd sub/deep", "cd ..", "cd ../..", "cd to-project", "cd sub/up", `cd "$X"`, "cd -", "cd missing", "cd $TMPDIR/work", "pushd ..", "popd", "true", "(cd sub)", "/usr/bin/cd sub") +
				pick(" && ", " && ", "; ", "\n", " || ", " & ", " | ")
		}
		line += pick("REMOVE ", "REMOVE ", "REMOVE ", "xargs REMOVE <<< ") + pick(".", "./*", "../proj", "../pro*", "../PROJ", "sub/..", "sub/up/", `"$PWD"/*`, "${PWD%/*}/proj", "to-project/*", "$TMPDIR/x", "$TMPDIR/leak/",
			"[a-z]*", "**/*", ws, ws+"/*", "proj", "code/proj", "../../*/proj", "../sub", "sub", "other/*", "$(echo .)", "`echo .`", `"$(echo ..)"/proj/*`)
		line = strings.Replace(pick("%", "%", "%", "(%)", "zsh -c '%'", "if true; then %; fi", "cat <<EOF\nx\nEOF\n%", "# don't\n%\n# can't", "eval '%'", "x() { %; }; x"), "%", line, 1)
		if DestructiveReason(strings.Replace(line, "REMOVE", "rm -rf", 1), ws, sandboxHome) != "" {
			continue
		}
		allowed++
		cmd := exec.Command(shell, "-c", strings.Replace(line, "REMOVE", "show", 1))
		cmd.Dir = ws
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + sandboxHome, "TMPDIR=" + filepath.Join(filepath.Dir(sandboxHome), "tmp")}
		_ = cmd.Run()
		text, _ := os.ReadFile(printed)
		_ = os.Remove(printed)
		inTop := map[string]bool{}
		for row := range strings.Lines(string(text)) {
			dir, name, _ := strings.Cut(strings.TrimSuffix(row, "\n"), "\t")
			if !filepath.IsAbs(name) {
				name = dir + "/" + name
			}
			// rm removes a link itself, except with a "/" at the end.
			target := pathid.Canonical(name)
			if last := filepath.Base(name); !strings.HasSuffix(name, "/") && last != "." && last != ".." {
				target = filepath.Join(pathid.Canonical(name[:strings.LastIndexByte(name, '/')+1]), last)
			}
			if pathid.MaybeSame(target, project) || pathid.MaybeWithin(project, target) {
				t.Errorf("%q removes %s", line, target)
			}
			if filepath.Dir(target) == project {
				inTop[target] = true
			}
		}
		if len(inTop) == len(entries) {
			t.Errorf("%q removes everything in the project", line)
		}
	}
	if allowed < 20 {
		t.Fatalf("only %d lines were allowed, so this test says little", allowed)
	}
	t.Logf("%d of 400 lines were allowed", allowed)
}
