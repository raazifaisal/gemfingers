package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gemfingers/internal/runtime"
)

// The full cost that the server adds to one command: a checkpoint and two looks
// at the watched files.
// go test ./internal/tools -run '^$' -bench Protect -benchtime 20x -count 5
func BenchmarkProtect10000Files(b *testing.B) {
	b.Setenv("GEMFINGERS_HOME", b.TempDir())
	ws := b.TempDir()
	for i := range 10_000 {
		name := filepath.Join(ws, fmt.Sprint("pkg", i/100), fmt.Sprintf("f%d.go", i))
		if i%100 == 0 {
			if err := os.Mkdir(filepath.Dir(name), 0o755); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(name, fmt.Append(nil, "package p // ", i), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	if out, err := exec.Command("/bin/sh", "-c", "cd '"+ws+"' && git init -q . && git add . && git -c user.name=a -c user.email=a@localhost commit -qm one && git gc -q").CombinedOutput(); err != nil {
		b.Fatalf("%v %s", err, out)
	}
	rt := runtime.New(1000, ws)
	Protect(rt)
	call := func() {
		if err := rt.BeforeChange("s", "x"); err != nil {
			b.Fatal(err)
		}
		rt.AfterCommand("s", "x")
	}
	call()
	for b.Loop() {
		call()
	}
}
