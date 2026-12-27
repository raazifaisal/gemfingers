package runtime

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A reader sees the workspace and nothing else, and it changes nothing.
func TestAReaderOnlyReadsTheWorkspace(t *testing.T) {
	lab := newCommandLab(t)
	private := lab.file("Documents/private.txt", "private", 0o644)
	inside := lab.file("code/app/a.txt", "inside", 0o644)
	server, err := net.Listen("tcp", "127.0.0.1:22518")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	run := func(limit int, argv ...string) (string, bool, bool, error) {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = lab.ws, []string{"PATH=/usr/bin:/bin"}
		out, cut, late, err := lab.rt.ReadOnly(t.Context(), cmd, limit)
		return string(out), cut, late, err
	}
	for name, c := range map[string]struct {
		script, want string
	}{
		"the workspace":    {"read -r x < a.txt || [ \"$x\" ]; echo $x", "inside\n"},
		"no other file":    {"read -r x < '" + private + "'; echo \"$x\"", "\n"},
		"no write":         {"echo x > new.txt; echo x >> a.txt; [ -e new.txt ] || echo none", "none\n"},
		"no other program": {"(echo child); echo end", ""},
	} {
		out, _, _, _ := run(1000, "/bin/sh", "-c", c.script)
		if out != c.want {
			t.Errorf("%s: %q, want %q", name, out, c.want)
		}
	}
	go func() {
		for conn, err := server.Accept(); err == nil; conn, err = server.Accept() {
			_, _ = conn.Write([]byte("hello"))
			_ = conn.Close()
		}
	}()
	if out, _ := exec.Command("/usr/bin/nc", "-w", "1", "127.0.0.1", "22518").Output(); string(out) != "hello" {
		t.Fatalf("the port must answer without the sandbox: %q", out)
	}
	if out, _, _, _ := run(1000, "/usr/bin/nc", "-w", "1", "127.0.0.1", "22518"); out != "" {
		t.Errorf("a reader has a network: %q", out)
	}
	if raw, _ := os.ReadFile(inside); string(raw) != "inside" {
		t.Errorf("a.txt is now %q", raw)
	}

	// It stops at the limit for the output, and at the limit for the time.
	if err := os.WriteFile(filepath.Join(lab.ws, "long.txt"), []byte(strings.Repeat("x", 100_000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, cut, late, err := run(500, "/bin/cat", "long.txt"); len(out) != 500 || !cut || late || err != nil {
		t.Errorf("%d bytes, cut %v, late %v, %v", len(out), cut, late, err)
	}
	old := readLimit
	readLimit = 300 * time.Millisecond
	defer func() { readLimit = old }()
	begin := time.Now()
	if out, cut, late, err := run(500, "/bin/sh", "-c", "echo first; while :; do :; done"); out != "first\n" || cut || !late || err != nil {
		t.Errorf("%q, cut %v, late %v, %v", out, cut, late, err)
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("the end came after %s", took)
	}
	lab.rt.SetSandbox(false)
	if _, _, _, err := run(500, "/bin/cat", "a.txt"); err == nil {
		t.Error("a reader ran without the sandbox")
	}
}
