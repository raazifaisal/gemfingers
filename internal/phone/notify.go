package phone

import (
	"cmp"
	"context"
	"os/exec"
	"slices"
	"sync"
	"time"

	"gemfingers/internal/i18n"
)

// Not more than mostNotices messages come in noticeTime, also when Gemini asks for much.
const (
	noticeTime  = time.Minute
	mostNotices = 5
)

// Notifier shows a message of macOS when something waits for the owner. While a call
// waits, Gemini writes nothing, so this message says what it is.
type Notifier struct {
	program []string // It gets the texts as its last arguments.
	now     func() time.Time
	mu      sync.Mutex
	shown   []time.Time
}

// NewNotifier returns a Notifier for this Mac.
func NewNotifier() *Notifier {
	return &Notifier{
		program: []string{"/usr/bin/osascript", "-e", "on run texts", "-e", `display notification (item 3 of texts) with title (item 1 of texts) subtitle (item 2 of texts) sound name "Glass"`, "-e", "end run"},
		now:     func() time.Time { return time.Now().Round(0) }, // Without the clock that stands still while the Mac sleeps.
	}
}

// Show shows what waits: why in the words of Gemini, and the command. Both are one line
// without secrets. It waits for the program, and a problem with it has no effect: the
// request is in the app and on the page.
func (n *Notifier) Show(why, command string) {
	n.mu.Lock()
	now := n.now()
	n.shown = slices.DeleteFunc(n.shown, func(at time.Time) bool { return now.Before(at) || now.Sub(at) >= noticeTime })
	if len(n.shown) >= mostNotices {
		n.mu.Unlock()
		return
	}
	n.shown = append(n.shown, now)
	n.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// The title must stay the first text, and it is ours. After it, osascript takes every
	// text as a text. Before it, a text such as "-e" would be a part of the script.
	args := append(slices.Clone(n.program[1:]), i18n.T("phone.notice", nil), cmp.Or(why, i18n.T("phone.notice_open", nil)), command)
	_ = exec.CommandContext(ctx, n.program[0], args...).Run()
}
