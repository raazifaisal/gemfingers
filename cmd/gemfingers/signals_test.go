//go:build darwin || linux

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

// TestHelperStdio is not a test. It is the server that the test below stops.
func TestHelperStdio(t *testing.T) {
	workspace := os.Getenv("GEMFINGERS_TEST_STDIO")
	if workspace == "" {
		t.Skip("helper for TestSignalsStopTheServerAndItsCommands")
	}
	os.Args = []string{"gemfingers", "stdio", "--workspace", workspace, "--no-audit-log"}
	main()
}

func TestSignalsStopTheServerAndItsCommands(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skip("the tests were started with nohup")
			}
			workspace := t.TempDir()
			server := exec.Command(os.Args[0], "-test.run=^TestHelperStdio$")
			server.Env = append(os.Environ(), "GEMFINGERS_TEST_STDIO="+workspace, "GEMFINGERS_HOME="+t.TempDir())
			if runtime.CheckSandbox() != nil {
				server.Env = append(server.Env, "GEMFINGERS_NO_SANDBOX=1") // This test is not about the sandbox.
			}
			in, err := server.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := server.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := server.Start(); err != nil {
				t.Fatal(err)
			}
			defer server.Process.Kill()
			fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
			fmt.Fprintln(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
			fmt.Fprintln(in, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run_command","arguments":{"CommandLine":"echo $$ > pid; sleep 60; :","toolSummary":"wait","WaitMsBeforeAsync":500,"IsDaemon":true}}}`)
			answers := bufio.NewReader(out)
			for range 2 {
				if _, err := answers.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(filepath.Join(workspace, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
			defer syscall.Kill(-pid, syscall.SIGKILL)

			_ = server.Process.Signal(sig)
			if err := server.Wait(); err != nil {
				t.Errorf("the server did not end cleanly: %v", err)
			}
			for end := time.Now().Add(2 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the command still runs")
				}
			}
		})
	}
}
