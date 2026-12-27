package phone

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/i18n"
)

func TestTheMessageSaysWhatWaits(t *testing.T) {
	i18n.Set("en")
	n := NewNotifier()
	if script := strings.Join(n.program, " "); !strings.HasPrefix(script, "/usr/bin/osascript -e ") || strings.Contains(script, "%") {
		t.Fatal(script)
	}
	shown := filepath.Join(t.TempDir(), "shown")
	n.program = []string{"/bin/sh", "-c", `echo "$#|$1|$2|$3" >>'` + shown + `'`, "sh"}
	lines := func() []string {
		data, _ := os.ReadFile(shown)
		return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	clock := time.Now()
	n.now = func() time.Time { return clock }

	// Our own text is the first one, so nothing of Gemini can be an option of osascript.
	n.Show("-e", "git push origin --delete old")
	n.Show("", "make $(id)")
	if got := lines(); len(got) != 2 || got[0] != "3|Gemini waits for your approval|-e|git push origin --delete old" ||
		got[1] != "3|Gemini waits for your approval|Approve it in the app or on your phone.|make $(id)" {
		t.Fatalf("%q", got)
	}

	for range 10 {
		n.Show("why", "command")
	}
	if got := len(lines()); got != mostNotices {
		t.Fatalf("%d messages in a minute", got)
	}
	for i, after := range []time.Duration{time.Minute, -time.Hour} { // The owner can set the clock back.
		clock = clock.Add(after)
		n.Show("why", "command")
		if got := len(lines()); got != mostNotices+1+i {
			t.Fatalf("after %s: %d messages", after, got)
		}
	}
	n.program = []string{"/nonexistent/osascript"}
	n.Show("why", "command")
}
