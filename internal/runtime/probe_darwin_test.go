//go:build darwin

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

func probeShell(rt *Runtime, script, input string) (string, bool) {
	out, _, ok := rt.Probe([]string{"/bin/sh", "-c", script}, []byte(input))
	return out, ok
}

// A probe gets its text only through its input, and it can change nothing.
func TestAProbeReachesNothing(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	secret := filepath.Join(rt.Workspace, "secret.txt")
	if err := os.WriteFile(secret, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWNER_TOKEN", "hunter2")
	server, err := net.Listen("tcp", "127.0.0.1:22517")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := exec.Command("/usr/bin/nc", "-z", "-w", "1", "127.0.0.1", "22517").Run(); err != nil {
		t.Fatalf("the port must be open without the sandbox: %v", err)
	}
	for name, c := range map[string]struct{ script, want string }{
		"the text":           {"read -r x; echo got $x", "got hello\n"},
		"dev null":           {"echo x > /dev/null && echo ok", "ok\n"},
		"no workspace":       {"read -r x < '" + secret + "' && echo $x", ""},
		"no write there":     {"echo x > '" + rt.Workspace + "/new.txt' && echo wrote", ""},
		"no write in tmp":    {"echo x > /tmp/gh-probe-test && echo wrote", ""},
		"no other program":   {"(echo child)", ""},
		"no own environment": {"echo \"$OWNER_TOKEN$HTTP_PROXY$GEMFINGERS_HOME\"; pwd", "\n/\n"},
	} {
		out, ok := probeShell(rt, c.script, "hello\n")
		var lines []string
		for _, line := range strings.SplitAfter(out, "\n") { // The shell says why, and that is not the point here.
			if !strings.HasPrefix(line, "/bin/sh: ") {
				lines = append(lines, line)
			}
		}
		if got := strings.Join(lines, ""); !ok || got != c.want {
			t.Errorf("%s: %q %v, want %q", name, out, ok, c.want)
		}
	}
	// nc prints that the connection succeeded, or why it did not.
	if out, code, _ := rt.Probe([]string{"/usr/bin/nc", "-v", "-z", "-w", "1", "127.0.0.1", "22517"}, nil); code == 0 || !strings.Contains(out, "not permitted") {
		t.Errorf("network: %q", out)
	}
	for _, name := range []string{filepath.Join(rt.Workspace, "new.txt"), "/tmp/gh-probe-test"} {
		if _, err := os.Stat(name); err == nil {
			t.Errorf("%s was written", name)
		}
	}
	if len(rt.allTasks()) != 0 {
		t.Error("a probe is in the list of tasks")
	}
	if rt.dirs != nil {
		t.Error("a probe made the private folders of commands")
	}
}

func TestAProbeHasATimeLimitAndASmallOutput(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	defer func(old time.Duration) { probeLimit = old }(probeLimit)
	probeLimit = 300 * time.Millisecond
	start := time.Now()
	if _, ok := probeShell(rt, "trap '' TERM HUP INT; while :; do :; done", ""); ok || time.Since(start) > 2*time.Second {
		t.Errorf("it ended after %s, %v", time.Since(start), ok)
	}
	if out, _ := probeShell(rt, "while :; do echo 0123456789; done", ""); len(out) > maxProbeOutput {
		t.Errorf("%d bytes", len(out))
	}
	if _, _, ok := rt.Probe([]string{"/bin/sh", "-c", "echo x"}, make([]byte, MaxProbeInput+1)); ok {
		t.Error("too much text")
	}
	if _, _, ok := rt.Probe([]string{"/nowhere/python3"}, nil); ok {
		t.Error("a program that does not exist")
	}
}

// KillAll is final, also for probes: it waits for one that runs, and no new one starts.
func TestNoProbeRunsAfterTheStop(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	defer func(old time.Duration) { probeLimit = old }(probeLimit)
	probeLimit = 700 * time.Millisecond
	started, ended := make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		_, _ = probeShell(rt, "while :; do :; done", "")
		close(ended)
	}()
	<-started
	eventually(t, "the probe runs", func() bool { return len(probes) == 1 })
	rt.KillAll()
	select {
	case <-ended:
	case <-time.After(50 * time.Millisecond): // The probe has left the gate and returns.
		t.Error("the server stopped while a probe was running")
	}
	if _, ok := probeShell(rt, "echo x", ""); ok {
		t.Error("a probe started after the stop")
	}
}

func TestProgramsOfTheWorkspaceAreNotTaken(t *testing.T) {
	rt := newTestRuntime(t, 5000)
	own := filepath.Join(rt.Workspace, ".venv", "bin")
	other := t.TempDir()
	for _, dir := range []string{own, other} {
		_ = os.MkdirAll(dir, 0o755)
		for _, name := range []string{"python3.99", "labtool", "python3.98-config"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(own, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", own+":"+link+":relative:"+other+":"+os.Getenv("PATH"))
	if got := rt.NewestPython(); got != filepath.Join(other, "python3.99") {
		t.Errorf("python: %s", got)
	}
	if got := rt.FindProgram("labtool"); got != filepath.Join(other, "labtool") {
		t.Errorf("labtool: %s", got)
	}
}
