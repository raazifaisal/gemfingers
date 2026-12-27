package runtime

import (
	"testing"
	"time"
)

// The phone page keeps the Mac awake with this, so it must also hear about the end
// of a level that nobody asked for. The callback asks for the level itself.
func TestEachChangeOfTheLevelIsAnnounced(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	heard := make(chan Level, 10)
	rt.OnLevel(func() {
		l, _ := rt.Level()
		heard <- l
	})
	next := func(want Level) {
		t.Helper()
		select {
		case got := <-heard:
			if got != want {
				t.Fatalf("heard %s, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("nothing heard about %s", want)
		}
	}
	if err := rt.SetLevel(Look, 0); err != nil {
		t.Fatal(err)
	}
	next(Look)
	if err := rt.SetLevel(Build, 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	next(Build)
	next(Look) // The timer alone.
}

func TestMoreTimeAndMoreRightsAreMore(t *testing.T) {
	const h = time.Hour
	for _, c := range []struct {
		name  string
		level Level
		left  time.Duration
		// What comes after Wide.
		before     Level
		beforeLeft time.Duration
		to         Level
		d          time.Duration
		more       bool
	}{
		{"down to look", Build, 0, 0, 0, Look, 0, false},
		{"the same", Build, 0, 0, 0, Build, 0, false},
		{"an end", Build, 0, 0, 0, Build, 8 * h, false},
		{"less time", Build, 3 * h, 0, 0, Build, h, false},
		{"more time", Build, h, 0, 0, Build, 3 * h, true},
		{"no end", Build, 8 * h, 0, 0, Build, 0, true},
		{"up from look", Look, 0, 0, 0, Build, h, true},
		{"wide", Build, 0, 0, 0, Wide, WideTime, true},
		{"wide again", Wide, WideTime, Build, 0, Wide, WideTime, true},
		{"wide to look", Wide, WideTime, Look, 0, Look, 0, false},
		{"wide back to build", Wide, WideTime, Build, 0, Build, 0, false},
		{"wide back to build with an end", Wide, WideTime, Build, 0, Build, h, false},
		{"after wide comes look", Wide, WideTime, Look, 0, Build, h, true},
		{"after wide comes a short build", Wide, WideTime, Build, h / 4, Build, h, true},
		{"after wide comes a longer build", Wide, WideTime, Build, 2 * h, Build, h, false},
		{"but not that long", Wide, WideTime, Build, 2 * h, Build, 3 * h, true},
	} {
		lab := newLevelLab(t)
		lab.levels.owner, lab.levels.until = c.level, limitAt(lab.now, c.left)
		lab.levels.before, lab.levels.beforeUntil = c.before, limitAt(lab.now, c.beforeLeft)
		if got := lab.GivesMore(c.to, c.d); got != c.more {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
