//go:build darwin || linux

package runtime

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// guardian is a small shell that outlives this server for a moment. The server
// tells it which processes belong to commands. When the server dies without
// stopping them (kill -9, a crash), the pipe closes and the guardian does it.
// It is /bin/sh and not this program, so "killall gemfingers" does not hit it,
// and it has its own session, so closing the terminal does not either.
type guardian struct {
	in   *os.File
	last string
}

const guardianScript = `while read -r line; do last=$line; done; for p in $last; do kill -KILL "$p"; done`

// set replaces the list. The first list starts the guardian.
func (g *guardian) set(targets string) {
	if targets == g.last {
		return
	}
	g.last = targets
	if g.in != nil && g.send() == nil {
		return
	}
	g.close() // there is none yet, or somebody stopped it
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	cmd := exec.Command("/bin/sh", "-c", guardianScript)
	cmd.Stdin = r
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/bin:/usr/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	_ = r.Close()
	if err != nil {
		_ = w.Close()
		return
	}
	go func() { _ = cmd.Wait() }()
	g.in = w
	_ = g.send()
}

// send has a time limit, so a guardian that hangs cannot stop the server.
func (g *guardian) send() error {
	_ = g.in.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	_, err := g.in.WriteString(g.last + "\n")
	return err
}

// close ends the guardian. It stops whatever is still on its list.
func (g *guardian) close() {
	if g.in != nil {
		_ = g.in.Close()
		g.in = nil
	}
}
