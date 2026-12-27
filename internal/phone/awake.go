package phone

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/runtime"
)

// Awake keeps the Mac from going to sleep by itself while a level with an end is
// active and the Mac has power. A closed lid still sleeps. macOS has no way to
// say "only on power" that still works (caffeinate -s does nothing in its present
// versions), so this looks at the power again every few minutes, but only during
// such a level.
type Awake struct {
	rt      *runtime.Runtime
	hold    []string // The program that keeps the Mac awake while it runs.
	power   func() bool
	every   time.Duration
	mu      sync.Mutex
	running *exec.Cmd
	timer   *time.Timer
	stopped bool
}

// NewAwake returns a guard that does nothing until Update. With -w, caffeinate
// also ends when this server is killed.
func NewAwake(rt *runtime.Runtime) *Awake {
	return &Awake{
		rt: rt, power: onPower, every: 5 * time.Minute,
		hold: []string{"/usr/bin/caffeinate", "-i", "-w", strconv.Itoa(os.Getpid())},
	}
}

func onPower() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "ps").Output()
	return err == nil && strings.Contains(string(out), "'AC Power'")
}

// Update looks at the level and starts or ends the program. It is called after
// each change of the level, and calls itself again until the level has no end.
func (a *Awake) Update() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	_, until := a.rt.Level()
	limited := !a.stopped && !until.IsZero()
	switch want := limited && a.power(); {
	case want && a.running == nil:
		cmd := exec.Command(a.hold[0], a.hold[1:]...)
		if cmd.Start() == nil {
			a.running = cmd
			go func() {
				_ = cmd.Wait()
				a.mu.Lock()
				defer a.mu.Unlock()
				if a.running == cmd {
					a.running = nil
				}
			}()
		}
	case !want && a.running != nil:
		_ = a.running.Process.Kill()
		a.running = nil
	}
	if limited {
		a.timer = time.AfterFunc(max(time.Millisecond, min(a.every, time.Until(until))), a.Update)
	}
}

// Stop lets the Mac sleep again, for good.
func (a *Awake) Stop() {
	a.mu.Lock()
	a.stopped = true
	a.mu.Unlock()
	a.Update()
}
