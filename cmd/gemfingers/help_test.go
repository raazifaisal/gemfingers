//go:build unix

package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
)

// helpPort is not the default port. "stop" ends whatever server of this program
// listens on the port in config.json, and that could be the one of the owner.
const helpPort = 22871

// ownerFolder is the state that a command could change by mistake: a
// configuration and one connected app. There is no owner password yet, so a
// command that makes one shows too.
func ownerFolder(t *testing.T) (home, ws string) {
	t.Helper()
	home, ws = t.TempDir(), t.TempDir()
	t.Setenv("GEMFINGERS_HOME", home)
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workspace, cfg.ListenPort = ws, helpPort
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(home, "oauth.json"), `{"clients":{"c1":{"client_id":"c1"}},"grants":{"g1":{"client_id":"c1","refresh":"00","created_at":4000000000,"expires_at":4000000100,"access":{}}}}`)
	return home, ws
}

// contents returns every file below dir, as one text.
func contents(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		fmt.Fprintf(&all, "%s\n%s\n", path, raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// standIn is a process that "gemfingers stop" takes for the running server. It
// uses no port. The channel closes when it ends.
func standIn(t *testing.T, home string) <-chan struct{} {
	t.Helper()
	program := filepath.Join(t.TempDir(), "gemfingers-stand-in")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nread -r line\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		_ = input.Close()
		<-ended
	})
	putFile(t, filepath.Join(home, "http.json"), fmt.Sprintf(`{"pid":%d,"listenHost":"127.0.0.1","listenPort":%d,"mcpUrls":[]}`, cmd.Process.Pid, helpPort))
	return ended
}

// Somebody who types "gemfingers revoke --help" wants to read about the command.
func TestHelpAndUnknownWordsDoNothing(t *testing.T) {
	bin := t.TempDir()
	copied := filepath.Join(bin, "copied")
	for _, name := range []string{"pbcopy", "wl-copy", "xclip"} { // Never the clipboard of the person who runs this test.
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\ncat > '"+copied+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv(asProgram, "1")
	run := func(args ...string) (int, string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		out, _ := cmd.CombinedOutput()
		return cmd.ProcessState.ExitCode(), string(out)
	}
	check := func(t *testing.T, help bool, args ...string) {
		home, ws := ownerFolder(t)
		for i := range args {
			args[i] = strings.ReplaceAll(args[i], "WS", ws)
		}
		var server <-chan struct{}
		if args[0] == "stop" {
			server = standIn(t, home)
		}
		before := contents(t, home)
		code, out := run(args...)
		if help && (code != 0 || !strings.Contains(out, "Usage")) {
			t.Errorf("code %d, want 0 and the usage:\n%s", code, out)
		}
		if !help && (code <= 0 || out == "") {
			t.Errorf("code %d, want an error:\n%s", code, out)
		}
		if after := contents(t, home); after != before {
			t.Errorf("the data folder has changed from\n%s\nto\n%s", before, after)
		}
		if _, err := os.Stat(copied); err == nil {
			t.Error("the password went to the clipboard")
			_ = os.Remove(copied)
		}
		select {
		case <-server:
			t.Error("the server was stopped")
		default:
		}
	}
	// A command with what it needs to work. "init" and "config set" would write.
	for _, command := range []string{
		"stdio", "serve", "setup", "init --connect local --port 22871 --workspace WS", "doctor", "status", "password",
		"url", "stop", "config", "config show", "config path", "config set language=zh", "checkpoints", "checkpoints list",
		"trust", "git-settings", "allow", "phone", "phone add", "phone list", "phone remove", "push", "push list", "push remove", "pair", "pair --auto", "pair --approve ABCD-EFGH", "pair --deny ABCD-EFGH", "connections", "revoke", "version", "open", "projects",
	} {
		for _, last := range []string{"--help", "-h", "nonsense", "--nonsense"} {
			t.Run(command+" "+last, func(t *testing.T) {
				check(t, last == "--help" || last == "-h", append(strings.Fields(command), last)...)
			})
		}
		t.Run("help "+command, func(t *testing.T) {
			check(t, true, "help", strings.Fields(command)[0])
		})
	}
	// Here --help is in the place of a path or a value.
	for _, command := range []string{
		"checkpoints restore 1 --help",
		"config set bearer-token --help", "config set cf-token --help", "config set listen-host --help",
		"init --connect local --port 22871 --workspace WS --bearer-token --help", "serve --cf-token --help",
	} {
		t.Run(command, func(t *testing.T) { check(t, true, strings.Fields(command)...) })
	}
	// Two words without "=" are also a name and its value.
	for _, name := range []string{"bearer-token", "cf-token", "listen-host", "workspace", "--bearer-token", "--cf-token", "--listen-host"} {
		t.Run("config set "+name+" --nonsense", func(t *testing.T) { check(t, false, "config", "set", name, "--nonsense") })
	}
	// Without the extra word they do work, so this test would see it.
	t.Run("the actions", func(t *testing.T) {
		home, _ := ownerFolder(t)
		server := standIn(t, home)
		if code, out := run("stop"); code != 0 {
			t.Fatalf("stop: code %d, %s", code, out)
		}
		select {
		case <-server:
		case <-time.After(3 * time.Second):
			t.Fatal("stop did not stop the server")
		}
		if code, out := run("revoke"); code != 0 || strings.Contains(contents(t, home), `"c1"`) {
			t.Fatalf("revoke: code %d, %s", code, out)
		}
		if code, out := run("password"); code != 0 {
			t.Fatalf("password: code %d, %s", code, out)
		}
		if _, err := os.Stat(copied); err != nil {
			t.Fatal("password did not call the stand-in for the clipboard")
		}
	})
}

// A click on Allow in the console and a command in a terminal are two processes
// that change the same file.
func TestCommandsWaitForAnotherChangeOfTheConfig(t *testing.T) {
	for _, step := range []struct{ command, want string }{
		{"allow terminal.example", "console.example terminal.example"},
		{"config set port=22872", "console.example"},
	} {
		t.Run(step.command, func(t *testing.T) {
			ownerFolder(t)
			unlock, err := runtime.LockConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(asProgram, "1")
			terminal := exec.Command(os.Args[0], strings.Fields(step.command)...)
			if err := terminal.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- terminal.Wait() }()
			select {
			case <-ended:
				t.Error("the command did not wait")
				ended <- nil
			case <-time.After(700 * time.Millisecond):
			}
			cfg.Policy.AllowHosts = []string{"console.example"}
			if _, err := config.Write(cfg); err != nil {
				t.Fatal(err)
			}
			unlock()
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if cfg, err = config.Load(); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(cfg.Policy.AllowHosts, " "); got != step.want {
				t.Errorf("hosts in the file: %s, want %s", got, step.want)
			}
			if strings.Contains(step.command, "port") != (cfg.ListenPort == 22872) {
				t.Errorf("port in the file: %d", cfg.ListenPort)
			}
		})
	}
}
