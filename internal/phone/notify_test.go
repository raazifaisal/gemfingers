package phone

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/i18n"
)

func TestOneFixedMessageAMinute(t *testing.T) {
	i18n.Set("en")
	n := NewNotifier()
	if script := strings.Join(n.program, " "); !strings.HasPrefix(script, "/usr/bin/osascript -e ") || strings.Contains(script, "%") {
		t.Fatal(script)
	}
	shown := filepath.Join(t.TempDir(), "shown")
	n.program = []string{"/bin/sh", "-c", `echo "$#:$1" >>'` + shown + `'`, "sh"}
	clock := time.Now()
	n.now = func() time.Time { return clock }
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {0, 1}, {59 * time.Second, 1}, {time.Second, 2}, {-time.Hour, 3}, {time.Minute, 4}} { // The owner can set the clock back.
		clock = clock.Add(step.after)
		n.Show()
		data, _ := os.ReadFile(shown)
		if got := strings.Count(string(data), "1:Gemini waits for your approval. Open the approval page on your phone.\n"); got != step.want || strings.Count(string(data), "\n") != got {
			t.Fatalf("after %s: %d messages, want %d\n%s", step.after, got, step.want, data)
		}
	}
	n.program = []string{"/nonexistent/osascript"}
	clock = clock.Add(time.Hour)
	n.Show()
}
