package main

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/auth"
	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/tui"
	"gemfingers/internal/tunnel"
)

// folder is a data folder with a real program: its server or one of its commands.
type folder struct {
	t    *testing.T
	home string
}

func newFolder(t *testing.T, port int) folder {
	t.Helper()
	f := folder{t, filepath.Join(t.TempDir(), "gh")}
	t.Setenv("GEMFINGERS_HOME", f.home)
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Connect, cfg.ListenPort, cfg.Workspace = "local", port, t.TempDir()
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f folder) command(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), asProgram+"=1", "GEMFINGERS_HOME="+f.home, "GEMFINGERS_LANG=en", "GEMFINGERS_NO_LOGIN_PATH=1")
	return cmd
}

// run is a command of the owner. A server that starts by mistake ends after 10 s.
func (f folder) run(args ...string) (code int, out string) {
	f.t.Helper()
	cmd := f.command(args...)
	limit := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
	defer limit.Stop()
	raw, _ := cmd.CombinedOutput()
	return cmd.ProcessState.ExitCode(), string(raw)
}

// serve starts the server of this folder. gone is closed when it has ended.
func (f folder) serve() (server *os.Process, gone chan struct{}) {
	f.t.Helper()
	cmd := f.command("serve")
	if err := cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
	gone = make(chan struct{})
	go func() { _ = cmd.Wait(); close(gone) }()
	f.t.Cleanup(func() { _ = cmd.Process.Kill(); <-gone })
	f.use()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := instance.AskState(time.Second); err == nil {
			return cmd.Process, gone
		} else if time.Now().After(end) {
			f.t.Fatal("the server does not start")
		}
	}
}

// use makes this process a program of the folder, as if the owner opened its panel.
func (f folder) use() { f.t.Setenv("GEMFINGERS_HOME", f.home) }

func (f folder) record() string { return filepath.Join(f.home, "http.json") }

func ended(gone chan struct{}, wait time.Duration) bool {
	select {
	case <-gone:
		return true
	case <-time.After(wait):
		return false
	}
}

func aFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// Two folders have the same port, which is easy: both start with the usual one.
func TestAServerOfAnotherFolderIsNotOurs(t *testing.T) {
	port := aFreePort(t)
	other, mine := newFolder(t, port), newFolder(t, port)
	server, gone := other.serve()
	mine.use()
	putFile(t, filepath.Join(mine.home, "oauth.json"), `{"clients":{"c1":{"client_id":"c1","client_name":"Gemini"}},
		"grants":{"g1":{"client_id":"c1","refresh":"00","created_at":4000000000,"expires_at":4000000100,"access":{}}}}`)
	uses := "Another GemFingers server uses port " + strconv.Itoa(port)

	o := &owner{}
	if r := o.Look(); r.Server != tui.Foreign || r.State.Address != "" || r.State.Workspace == "" {
		t.Fatalf("the panel shows %+v", r)
	}
	if text, err := o.Stop(); err == nil || !strings.Contains(err.Error(), uses) {
		t.Errorf("Stop in the panel: %q %v", text, err)
	}
	var already *instance.AlreadyRunning
	if err := tunnel.CheckExactPort("127.0.0.1", port); !errors.As(err, &already) || !already.Live.Foreign {
		t.Errorf("a named tunnel to this port: %v", err)
	}
	// What the commands of this folder say.
	password, err := auth.LoadOwnerToken() // Not with the command: that one writes to the clipboard.
	if err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"stop": "Nothing was stopped", "serve": uses, "config show": uses} {
		code, out := mine.run(strings.Fields(args)...)
		if !strings.Contains(out, want) || !strings.Contains(out, "pid "+strconv.Itoa(server.Pid)) || strings.Contains(out, "Already running") || (code == 0) != (args == "config show") {
			t.Errorf("%s: code %d\n%s", args, code, out)
		}
		if strings.Contains(out, password) {
			t.Errorf("%s shows a password that is not for the server on this port:\n%s", args, out)
		}
	}
	// This folder has no server, so nobody writes its connections again.
	if code, out := mine.run("revoke"); code != 0 || !strings.Contains(out, "have ended (1)") {
		t.Errorf("revoke: code %d\n%s", code, out)
	}
	// The folder has the record of a server that died. Its number belongs to nobody, or to another program.
	dead := exec.Command("/bin/sleep", "0")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	busy := exec.Command("/bin/sleep", "60")
	if err := busy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Process.Kill(); _ = busy.Wait() }()
	for _, pid := range []int{dead.Process.Pid, busy.Process.Pid} {
		putFile(t, mine.record(), `{"pid":`+strconv.Itoa(pid)+`,"listenHost":"127.0.0.1","listenPort":`+strconv.Itoa(port)+`,"mcpUrls":[],"controlPort":1,"controlToken":"x"}`)
		if r := o.Look(); r.Server != tui.Foreign {
			t.Errorf("with an old record: %+v", r)
		}
		if _, err := os.Stat(mine.record()); err == nil {
			t.Error("the record of a dead server is still there")
		}
	}
	if _, out := mine.run("serve"); !strings.Contains(out, "gemfingers config set port="+strconv.Itoa(port+1)) {
		t.Errorf("serve does not say how to go on:\n%s", out)
	}
	if busy.ProcessState != nil || ended(gone, 300*time.Millisecond) {
		t.Fatal("a program of somebody else was stopped")
	}
	if _, err := os.Stat(other.record()); err != nil {
		t.Errorf("the other folder has lost its record: %v", err)
	}
	// Another port in Settings, and back.
	for _, step := range []struct {
		port int
		want tui.Server
	}{{aFreePort(t), tui.Stopped}, {port, tui.Foreign}} {
		if _, err := o.Save(map[string]string{"port": strconv.Itoa(step.port)}, nil); err != nil {
			t.Fatal(err)
		}
		if r := o.Look(); r.Server != step.want {
			t.Errorf("port %d: the panel shows %d, want %d", step.port, r.Server, step.want)
		}
	}
}

func TestStopFindsTheServerOfThisFolder(t *testing.T) {
	port := aFreePort(t)
	mine := newFolder(t, port)
	server, gone := mine.serve()
	o := &owner{}
	if r := o.Look(); r.Server != tui.Running {
		t.Fatalf("%+v", r)
	}
	// The Mac has no place for one more program, so ps does not start: always, or one time.
	path, empty := os.Getenv("PATH"), t.TempDir()
	once := t.TempDir()
	putFile(t, filepath.Join(once, "ps"), "#!/bin/sh\n[ -e '"+once+"/failed' ] && exec /bin/ps \"$@\"\n: > '"+once+"/failed'\nexit 1\n")
	if err := os.Chmod(filepath.Join(once, "ps"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, programs := range []string{empty, once} {
		t.Setenv("PATH", programs)
		if live := instance.Find(nil); live == nil || live.PID != server.Pid || live.Foreign {
			t.Errorf("without ps: %+v", live)
		}
	}
	t.Setenv("PATH", path)
	// An older version wrote no control port. And its port in the settings is another one now.
	raw, err := os.ReadFile(mine.record())
	if err != nil {
		t.Fatal("the record is lost: ", err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	delete(record, "controlPort")
	delete(record, "controlToken")
	raw, _ = json.Marshal(record)
	putFile(t, mine.record(), string(raw))
	if r := o.Look(); r.Server != tui.Silent {
		t.Errorf("a server of an older version: %+v", r)
	}
	if code, out := mine.run("config", "set", "port="+strconv.Itoa(aFreePort(t))); code != 0 {
		t.Fatal(out)
	}
	if code, out := mine.run("stop"); code != 0 || !strings.Contains(out, "Stopped pid "+strconv.Itoa(server.Pid)) || !ended(gone, time.Second) {
		t.Fatalf("stop: code %d\n%s", code, out)
	}
	if code, out := mine.run("stop"); code != 0 || !strings.Contains(out, "No GemFingers HTTP server") {
		t.Errorf("stop without a server: code %d\n%s", code, out)
	}

	// The server dies while the panel is open.
	server, gone = mine.serve()
	if r := o.Look(); r.Server != tui.Running {
		t.Fatalf("%+v", r)
	}
	if _ = server.Kill(); !ended(gone, 5*time.Second) {
		t.Fatal("it does not end")
	}
	if r := o.Look(); r.Server != tui.Stopped {
		t.Errorf("a dead server: %+v", r)
	}
	if _, err := os.Stat(mine.record()); err == nil {
		t.Error("its record is still there")
	}
}
