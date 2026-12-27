//go:build unix

package phone

import (
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

func TestTheMacStaysAwakeOnlyForALevelWithAnEnd(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	real := NewAwake(rt)
	if got := strings.Join(real.hold, " "); !strings.HasPrefix(got, "/usr/bin/caffeinate -i -w ") || len(real.hold) != 4 {
		t.Fatalf("holds with %q", got)
	}
	var power atomic.Bool
	power.Store(true)
	a := &Awake{rt: rt, power: power.Load, every: 20 * time.Millisecond, hold: []string{"/bin/sleep", "60"}}
	defer a.Stop()
	held := func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.running == nil {
			return 0
		}
		return a.running.Process.Pid
	}
	is := func(want bool, why string) {
		t.Helper()
		for end := time.Now().Add(3 * time.Second); (held() != 0) != want; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: held %v", why, !want)
			}
		}
	}
	set := func(l runtime.Level, d time.Duration) {
		t.Helper()
		if err := rt.SetLevel(l, d); err != nil {
			t.Fatal(err)
		}
		a.Update()
	}
	a.Update()
	is(false, "without an end")
	if a.timer != nil {
		t.Fatal("a timer runs without need")
	}
	set(runtime.Build, time.Hour)
	is(true, "with an end")
	pid := held()
	set(runtime.Build, 3*time.Hour)
	if held() != pid {
		t.Fatal("a second program was started")
	}
	power.Store(false)
	is(false, "without power")
	power.Store(true)
	is(true, "with power again")

	// Somebody else ends the program: the next look starts it again.
	pid = held()
	process, _ := os.FindProcess(pid)
	_ = process.Kill()
	for end := time.Now().Add(3 * time.Second); held() == 0 || held() == pid; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not started again")
		}
	}
	set(runtime.Build, 50*time.Millisecond) // The end of the time, with nobody there.
	is(false, "after the end")
	if now, _ := rt.Level(); now != runtime.Look {
		t.Fatalf("the level is %v", now)
	}
	set(runtime.Build, time.Hour)
	is(true, "again")
	a.Stop()
	is(false, "after the server stopped")
	set(runtime.Build, time.Hour)
	is(false, "after the stop nothing starts")
}
