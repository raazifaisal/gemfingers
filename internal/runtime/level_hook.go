package runtime

import "time"

// OnLevel calls f after each change of the level, also when its time is over. The
// commands that must stop may still be running then.
func (rt *Runtime) OnLevel(f func()) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.onLevel = f
}

func (rt *Runtime) levelChanged() {
	rt.mu.Lock()
	f := rt.onLevel
	rt.wakeLocked() // A call that waits for the owner may have to end.
	rt.mu.Unlock()
	if f != nil {
		f()
	}
}

// GivesMore reports whether SetLevel(l, d) can give Gemini more than the owner has
// allowed until now. More time is more too. A click on the phone needs Face ID then.
func (rt *Runtime) GivesMore(l Level, d time.Duration) bool {
	if l != Build {
		return l != Look
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.levelTimeLocked()
	x := &rt.levels
	end := x.until // Until when Gemini may change files.
	if x.owner == Wide && x.before == Build && (x.beforeUntil.none() || x.beforeUntil.wall.After(end.wall)) {
		end = x.beforeUntil
	}
	switch {
	case x.owner == Look:
		return true
	case end.none():
		return false
	}
	return d == 0 || limitAt(x.clock(), d).wall.After(end.wall)
}
