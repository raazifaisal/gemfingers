package phone

import (
	"context"
	"os/exec"
	"sync"
	"time"

	"gemfingers/internal/i18n"
)

// noticePause is the shortest time between two messages on the Mac.
const noticePause = time.Minute

// Notifier shows a message of macOS when something waits for the owner. The text is
// always the same one and says nothing about the request. So nothing that Gemini
// wrote can get into the script, or on a locked screen.
type Notifier struct {
	program []string // It gets the text as its last argument.
	now     func() time.Time
	mu      sync.Mutex
	last    time.Time
}

// NewNotifier returns a Notifier for this Mac.
func NewNotifier() *Notifier {
	return &Notifier{
		program: []string{"/usr/bin/osascript", "-e", "on run texts", "-e", `display notification (item 1 of texts) with title "GemFingers"`, "-e", "end run"},
		now:     func() time.Time { return time.Now().Round(0) }, // Without the clock that stands still while the Mac sleeps.
	}
}

// Show shows the message, but not more than one a minute. It waits for the program,
// and a problem with it has no effect: the request is in the chat and on the page.
func (n *Notifier) Show() {
	n.mu.Lock()
	now := n.now()
	wait := now.Sub(n.last)
	if wait >= 0 && wait < noticePause {
		n.mu.Unlock()
		return
	}
	n.last = now
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, n.program[0], append(n.program[1:len(n.program):len(n.program)], i18n.T("phone.notice", nil))...).Run()
}
