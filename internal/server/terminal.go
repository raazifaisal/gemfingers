package server

import (
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// terminal shows lines to the owner without a wait. A terminal can take no more text, for
// example after Ctrl+S or when the program that shows it hangs. A request that prints
// there itself would then never end, and the next ones would wait for it.
type terminal struct {
	out io.Writer // Nil: the terminal of this program.

	mu     sync.Mutex
	lines  chan string // Nil before the first line.
	missed int
	open   atomic.Int64 // Lines that are not on the screen yet.
}

// maxLines is how many lines wait for a terminal that takes no text.
const maxLines = 500

// screen is the terminal of this server.
var screen = &terminal{}

func (t *terminal) print(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lines == nil {
		t.lines = make(chan string, maxLines)
		go t.show()
	}
	if t.missed > 0 && len(t.lines) < maxLines-1 {
		t.open.Add(1)
		t.lines <- fmt.Sprintf("%d lines are not here, because the terminal took no text.", t.missed)
		t.missed = 0
	}
	t.open.Add(1)
	select {
	case t.lines <- line:
	default:
		t.open.Add(-1)
		t.missed++
	}
}

// drain waits for the last lines at the end of the server, but not for a terminal that
// takes no text.
func (t *terminal) drain(limit time.Duration) {
	for end := time.Now().Add(limit); t.open.Load() > 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

func (t *terminal) show() {
	for line := range t.lines {
		out := t.out
		if out == nil {
			out = os.Stdout
		}
		_, _ = fmt.Fprintln(out, line)
		t.open.Add(-1)
	}
}
