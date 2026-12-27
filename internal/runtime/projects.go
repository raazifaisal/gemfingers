package runtime

import "time"

// Projects is the owner's list for the tool workspace_context. The server sets it
// before it starts. Without it, there is only the one project.
type Projects struct {
	// List has the short names of all projects. now is the present one.
	List func() (now string, all []string)
	// Open starts a switch. The text is the answer for Gemini. It is empty when this is
	// the present project already.
	Open func(name string) (string, error)
}

// SetProjects is for the server, before it starts.
func (rt *Runtime) SetProjects(p Projects) { rt.projects = p }

// Projects returns what SetProjects got.
func (rt *Runtime) Projects() Projects { return rt.projects }

// LevelToKeep is what a server that starts again for another project may take over: the
// level now and its end, but never wide. After wide comes the level from before it.
func (rt *Runtime) LevelToKeep() (l Level, until time.Time) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.levelTimeLocked()
	x := &rt.levels
	if x.owner != Wide {
		return x.owner, x.until.wall
	}
	if x.beforeUntil.passed(x.clock()) {
		return Look, time.Time{}
	}
	return x.before, x.beforeUntil.wall
}
