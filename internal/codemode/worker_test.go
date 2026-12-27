package codemode

import (
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The time limit of a script is in the server, so a worker whose server was
// killed must end by itself, also in the middle of an endless loop.
func TestWorkerEndsWithoutItsServer(t *testing.T) {
	worker := exec.Command(os.Args[0], workerFlag)
	stdin, err := worker.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- worker.Wait() }()
	_, _ = io.WriteString(stdin, `{"type":"run","code":"while True:\n    pass\n"}`+"\n")
	select {
	case err := <-ended:
		t.Fatalf("the script ended too early: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = stdin.Close()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		_ = worker.Process.Kill()
		t.Fatal("the worker still runs after its server is gone")
	}
}
