package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The owner can send the call log to a terminal or a pipe (--audit-log /dev/stderr).
// A read of it would wait for ever and hold up every call that wants to write a row.
func TestALogThatIsNoFileIsNotRead(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "log")
	if err := exec.Command("mkfifo", pipe).Run(); err != nil {
		t.Skip("no named pipes here:", err)
	}
	both, err := os.OpenFile(pipe, os.O_RDWR, 0) // Like a terminal: open for reading and writing.
	if err != nil {
		t.Fatal(err)
	}
	defer both.Close()
	rt := New(1000, t.TempDir())
	rt.SetAuditLog(pipe)
	done := make(chan int, 1)
	go func() {
		calls, _ := rt.ClientCalls(time.Now().Add(-time.Hour))
		rt.RecordClientCall("s", "read_file", "{}", "x", false, time.Millisecond, 1)
		done <- len(calls)
	}()
	select {
	case n := <-done:
		if n != 0 {
			t.Errorf("%d calls", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the page and the next call wait for the pipe")
	}
}
