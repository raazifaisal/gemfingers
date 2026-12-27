package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheGateLooksAtTheNameAndAtTheRealPlace(t *testing.T) {
	lab := newLevelLab(t)
	for _, dir := range []string{"docs/old", "src"} {
		if err := os.MkdirAll(filepath.Join(lab.Root(), dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"src/in": "../docs", "docs/out": "../src", "keep": "docs/old"} {
		if err := os.Symlink(target, filepath.Join(lab.Root(), name)); err != nil {
			t.Skip(err)
		}
	}
	lab.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"docs", "keep"}, Keep: []string{"docs/old"}})
	for _, tool := range []string{"write_file", "checkpoints.restore"} {
		for _, bad := range []string{
			"src/in", "src/in/a", "docs/out/a", "keep/a", "docs/old", "docs/OLD/a", "docs", ".", "docs/out",
			filepath.Join(lab.Root(), "src/in"), filepath.Join(lab.Root(), "docs/out/a"),
		} {
			if lab.MayUse(tool, bad) == nil {
				t.Errorf("%s %s was allowed", tool, bad)
			}
		}
		for _, ok := range []string{"docs/a", "docs/older", filepath.Join(lab.Root(), "docs/a")} {
			if err := lab.MayUse(tool, ok); err != nil {
				t.Errorf("%s: %v", tool, err)
			}
		}
	}
}
