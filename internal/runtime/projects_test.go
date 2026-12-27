package runtime

import (
	"testing"
	"time"
)

func TestTheLevelToKeepIsNeverHigher(t *testing.T) {
	rt := New(0, t.TempDir())
	now := time.Now()
	rt.levels.clock = func() time.Time { return now }
	check := func(want Level, end time.Duration) {
		t.Helper()
		var until time.Time
		if end != 0 {
			until = now.Round(0).Add(end)
		}
		if l, at := rt.LevelToKeep(); l != want || !at.Equal(until) {
			t.Errorf("%s until %s, want %s until %s", l, at, want, until)
		}
	}
	check(Build, 0)
	if err := rt.SetLevel(Look, 0); err != nil {
		t.Fatal(err)
	}
	check(Look, 0)
	if err := rt.SetLevel(Build, time.Hour); err != nil {
		t.Fatal(err)
	}
	check(Build, time.Hour)
	// Wide over a build with an end.
	rt.mu.Lock()
	rt.levels.before, rt.levels.beforeUntil = rt.levels.owner, rt.levels.until
	rt.levels.owner, rt.levels.until = Wide, limitAt(now, WideTime)
	rt.mu.Unlock()
	check(Build, time.Hour)
	rt.mu.Lock()
	rt.levels.beforeUntil = limitAt(now.Add(-time.Hour), time.Minute)
	rt.mu.Unlock()
	check(Look, 0)
}
