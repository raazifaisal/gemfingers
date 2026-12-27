package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/pathid"
	"gemfingers/internal/toolerr"
)

// Level says how much Gemini may do. Only the owner changes it: with the buttons
// of the console, or with "gemfingers level". No tool can, and none can ask.
type Level int

const (
	// Look is for reading and searching. Commands run, but they cannot write in
	// the project and have no internet.
	Look Level = iota
	// Build adds changes, and the internet hosts on the owner's list. The default.
	Build
	// Wide is Build with every public internet host, for WideTime.
	Wide
)

const (
	// WideTime is how long Wide lasts. Then the level from before comes back.
	WideTime = 30 * time.Minute
	// maxLevelTime is the longest time limit for Build.
	maxLevelTime = 8 * time.Hour
)

// changeWait is how long a step down waits for a file change that has begun.
var changeWait = 20 * time.Second

func (l Level) String() string {
	switch l {
	case Look:
		return "look"
	case Build:
		return "build"
	case Wide:
		return "wide"
	}
	return fmt.Sprintf("level %d", int(l))
}

// ParseLevel is the opposite of String.
func ParseLevel(name string) (Level, error) {
	for _, l := range []Level{Look, Build, Wide} {
		if strings.EqualFold(strings.TrimSpace(name), l.String()) {
			return l, nil
		}
	}
	return Look, fmt.Errorf("%q is not a level. The levels are look, build, and wide", name)
}

// RoleLimits is what a role takes away. It never gives anything: the level of the
// owner is always the upper limit. All paths are relative to the workspace.
type RoleLimits struct {
	Name    string
	Level   Level
	Tools   []string // Empty: all tools.
	Folders []string // Changes are possible only here. Empty: in the whole workspace.
	Keep    []string // No changes here.
}

func (x *RoleLimits) clone() *RoleLimits {
	if x == nil {
		return nil
	}
	c := *x
	c.Tools, c.Folders, c.Keep = slices.Clone(x.Tools), slices.Clone(x.Folders), slices.Clone(x.Keep)
	return &c
}

// limit is the end of a level. The wall clock also counts the sleep of the
// computer. The other clock stands still then, but nobody can set it back.
type limit struct{ wall, awake time.Time }

func limitAt(now time.Time, d time.Duration) limit {
	if d == 0 {
		return limit{}
	}
	return limit{wall: now.Round(0).Add(d), awake: now.Add(d)}
}

func (e limit) none() bool { return e.wall.IsZero() }

func (e limit) passed(now time.Time) bool {
	return !e.none() && (!now.Round(0).Before(e.wall) || !now.Before(e.awake))
}

// levels is the part of the Runtime that belongs to this file. rt.mu guards it.
type levels struct {
	owner       Level
	until       limit
	before      Level // What comes back after Wide.
	beforeUntil limit
	role        *RoleLimits
	timer       *time.Timer
	clock       func() time.Time // Tests replace it.
	changes     map[*change]bool
	console     string // The address of the console on this computer. Empty without one.
	publicHost  string // The name of this server on the internet, if it has one.
	settling    sync.Mutex
}

func newLevels() levels {
	return levels{owner: Build, clock: time.Now, changes: map[*change]bool{}}
}

// rights is what one change or one command may do, from its start to its end.
type rights struct {
	level Level
	role  *RoleLimits
}

// beyond reports whether r allows a change that now does not allow. The hosts of
// Wide are not in it, because the proxy asks for them at each request.
func (r rights) beyond(now rights) bool {
	if r.level == Look {
		return false
	}
	if now.level == Look {
		return true
	}
	if now.role == nil {
		return false
	}
	var had RoleLimits
	if r.role != nil {
		had = *r.role
	}
	if len(now.role.Folders) > 0 && (len(had.Folders) == 0 || slices.ContainsFunc(had.Folders, func(dir string) bool { return !inOne(dir, now.role.Folders) })) {
		return true
	}
	return slices.ContainsFunc(now.role.Keep, func(path string) bool { return !inOne(path, had.Keep) })
}

// inOne allows something, so it compares exactly. The paths are relative to the
// workspace and as the disk writes them.
func inOne(path string, dirs []string) bool {
	return slices.ContainsFunc(dirs, func(dir string) bool {
		path, dir := filepath.FromSlash(path), filepath.FromSlash(dir)
		return pathid.Same(path, dir) || pathid.Within(path, dir)
	})
}

// atOrBelow refuses something, so it also takes names that only could be the same
// place. The paths are relative to the workspace.
func atOrBelow(path, dir string) bool {
	path, dir = filepath.Join("/", filepath.FromSlash(path)), filepath.Join("/", filepath.FromSlash(dir))
	return pathid.MaybeSame(path, dir) || pathid.MaybeWithin(path, dir)
}

// Level returns the level of the owner and when it ends. A zero time means that
// it has no end.
func (rt *Runtime) Level() (l Level, until time.Time) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.levelTimeLocked()
	return rt.levels.owner, rt.levels.until.wall
}

// Effective returns the lower one of the owner's level and the level of the role.
func (rt *Runtime) Effective() Level {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.rightsLocked().level
}

func (rt *Runtime) rightsLocked() rights {
	rt.levelTimeLocked()
	now := rights{level: rt.levels.owner, role: rt.levels.role}
	if now.role != nil {
		now.level = min(now.level, now.role.Level)
	}
	return now
}

// levelTimeLocked ends a level whose time is over. Everyone who asks for the
// level comes through here, so an old level is never used, also not when the
// timer is late because the computer slept.
func (rt *Runtime) levelTimeLocked() {
	x, was := &rt.levels, rt.levels.owner
	now := x.clock()
	for x.until.passed(now) {
		if x.owner == Wide {
			x.owner, x.until = x.before, x.beforeUntil
		} else {
			x.owner, x.until = Look, limit{}
		}
	}
	if x.owner == was {
		return
	}
	rt.waits.falls++
	rt.setLevelTimerLocked(now)
	go func() {
		stopped, err := rt.settle()
		now, _ := rt.Level()
		text := fmt.Sprintf("The time of the level %q is over. The level is %q now.", was, now)
		if stopped > 0 {
			text += fmt.Sprintf(" This stopped %d running command(s).", stopped)
		}
		if err != nil {
			text += " WARNING: " + err.Error()
		}
		fmt.Fprintln(os.Stderr, text)
	}()
}

// setLevelTimerLocked makes one timer for the end of the present level. Between
// a click and that moment nothing runs.
func (rt *Runtime) setLevelTimerLocked(now time.Time) {
	x := &rt.levels
	if x.timer != nil {
		x.timer.Stop()
		x.timer = nil
	}
	if !x.until.none() {
		x.timer = time.AfterFunc(max(0, x.until.awake.Sub(now)), func() { rt.Level() })
	}
}

// AfterLevel is what follows when the time of the present level is over.
func (rt *Runtime) AfterLevel() Level {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.levelTimeLocked()
	if x := &rt.levels; x.owner == Wide && !x.beforeUntil.passed(x.until.awake) {
		return x.before
	}
	return Look
}

// ParseLevelTime reads a time limit for Build as the owner chooses it. Empty means
// that there is none.
func ParseLevelTime(text string) (time.Duration, error) {
	switch text = strings.TrimSpace(text); text {
	case "":
		return 0, nil
	case "1h", "3h", "8h":
		return time.ParseDuration(text)
	}
	return 0, fmt.Errorf("%q is not a time limit for a level. It can be 1h, 3h, or 8h", text)
}

// SetLevel is for the owner alone: the console and the command line call it, and
// never a tool. d is the time limit of Build, and 0 means none. Wide always has
// WideTime. A step down stops the commands that may do more than the new level
// allows. When SetLevel returns, they have ended and no file change is under way.
// An error can also say that this did not work; then the new level counts all the
// same.
func (rt *Runtime) SetLevel(l Level, d time.Duration) error {
	switch {
	case l < Look || l > Wide:
		return fmt.Errorf("%s does not exist", l)
	case d < 0 || d > maxLevelTime:
		return fmt.Errorf("the time limit must be from 0 to %s", maxLevelTime)
	case l == Look && d != 0:
		return fmt.Errorf("the level look has no time limit")
	case l == Wide && d != 0 && d != WideTime:
		return fmt.Errorf("the level wide always ends after %d minutes", int(WideTime.Minutes()))
	case l == Wide && !(rt.SandboxActive() && sandboxSharesLocalhost):
		return fmt.Errorf("the level wide needs the sandbox of macOS, because only there a proxy gives commands the internet")
	}
	if network := rt.Policy().Network; l == Wide && network != "" && network != config.NetworkList {
		return fmt.Errorf("the level wide opens more hosts for network=list, but this server runs with network=%s", network)
	}
	rt.mu.Lock()
	rt.levelTimeLocked()
	x := &rt.levels
	now := x.clock()
	if l == Wide {
		if x.owner != Wide {
			x.before, x.beforeUntil = x.owner, x.until
		}
		d = WideTime
	}
	if l < x.owner {
		rt.waits.falls++
	}
	x.owner, x.until = l, limitAt(now, d)
	rt.setLevelTimerLocked(now)
	rt.mu.Unlock()
	_, err := rt.settle()
	return err
}

// SetRoleLimits starts a role, or ends it with nil. The caller has the owner's
// consent when this allows more than before. Commands that may do more than the
// role allows are stopped.
func (rt *Runtime) SetRoleLimits(x *RoleLimits) {
	rt.setRole(x.clone())
	if _, err := rt.settle(); err != nil {
		fmt.Fprintln(os.Stderr, "WARNING: "+err.Error())
	}
}

// SetAddresses tells the refusals where the owner finds the buttons for the level,
// and names the public host of this server. Wide does not open that one.
func (rt *Runtime) SetAddresses(console, publicHost string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.levels.console, rt.levels.publicHost = console, strings.ToLower(publicHost)
}

// change is a file change of the server, or the start of a command, that has begun.
type change struct {
	rights
	done chan struct{}
}

// Change is MayUse for something that changes files itself. The caller calls end
// after its last write: a step down of the level waits for that. No paths means
// the whole workspace.
func (rt *Runtime) Change(tool string, paths ...string) (end func(), err error) {
	_, end, err = rt.beginChange(tool, paths...)
	return end, err
}

func (rt *Runtime) beginChange(tool string, paths ...string) (rights, func(), error) {
	if len(paths) == 0 {
		paths = []string{"."}
	}
	places := rt.places(paths)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if err := rt.mayUseLocked(tool, places); err != nil {
		return rights{}, nil, err
	}
	c := &change{rights: rt.rightsLocked(), done: make(chan struct{})}
	rt.levels.changes[c] = true
	return c.rights, sync.OnceFunc(func() {
		rt.mu.Lock()
		delete(rt.levels.changes, c)
		rt.mu.Unlock()
		close(c.done)
	}), nil
}

// settle makes the present level true for what runs already.
func (rt *Runtime) settle() (stopped int, err error) {
	rt.levelChanged()
	rt.levels.settling.Lock() // Two at a time would count the same commands twice.
	defer rt.levels.settling.Unlock()
	rt.cutHosts()

	// A command that is just starting, and a file change that has begun. This comes
	// before the first stop: a command that is not here any more is in the list of
	// those that run, and one that gets into that list later is still here.
	var open []*change
	rt.mu.Lock()
	now := rt.rightsLocked()
	for c := range rt.levels.changes {
		if c.beyond(now) {
			open = append(open, c)
		}
	}
	rt.mu.Unlock()
	stopped, left := rt.stopBeyond()
	if len(open) > 0 {
		timeout := time.After(changeWait)
		for _, c := range open {
			select {
			case <-c.done:
			case <-timeout:
				return stopped, toolerr.New("A file change that began before is still being finished. After it, the new level holds.")
			}
		}
		more, also := rt.stopBeyond()
		stopped, left = stopped+more, joinNotes(left, also)
	}
	if left != "" {
		return stopped, toolerr.Newf("Some programs could not be stopped, and they can still change the project: %s", left)
	}
	return stopped, nil
}

// stopBeyond ends the commands that may do more than now, with everything that
// they started. It returns their number, and the programs that did not end.
func (rt *Runtime) stopBeyond() (stopped int, left string) {
	families := rt.procs.beyond(rt.rights())
	if len(families) == 0 {
		return 0, ""
	}
	var canceled []*Task
	for _, task := range rt.tasksOf(families) {
		if task.cancel() {
			canceled = append(canceled, task)
		}
	}
	alive, gone := rt.procs.kill(families...)
	for _, task := range canceled {
		close(task.canceled)
	}
	if !gone {
		left = rt.describe(alive)
	}
	return len(canceled), left
}

func (rt *Runtime) tasksOf(families []*family) []*Task {
	return slices.DeleteFunc(rt.allTasks(), func(t *Task) bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.family == nil || !slices.Contains(families, t.family)
	})
}

// beyond lists the families that may do more than now.
func (w *procWatch) beyond(now rights) []*family {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.families), func(f *family) bool { return !f.rights.beyond(now) })
}

func (rt *Runtime) rights() rights {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.rightsLocked()
}

// StoppedBy lists the running commands that a step to this level would stop, for
// the console to show before the click.
func (rt *Runtime) StoppedBy(l Level) []RunningTask {
	now := rt.rights()
	now.level = min(now.level, l)
	var out []RunningTask
	for _, task := range rt.tasksOf(rt.procs.beyond(now)) {
		if status, command := task.state(); status == "RUNNING" {
			out = append(out, RunningTask{ID: task.ID, Command: rt.ForLog(command)})
		}
	}
	return out
}

// lookTools are the tools that work in Look. A tool that is not here is refused,
// so that a new one cannot be forgotten.
var lookTools = setOfTools("read_file list_dir find_by_name grep_search code_outline git_history " +
	"workspace_context manage_plan role manage_task run_command execute checkpoints")

// writeTools change the files that their paths name.
var writeTools = setOfTools("edit_file write_file checkpoints.restore")

func setOfTools(names string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// MayUse is the one gate. It is asked for each tool call, and for each call
// inside a script. When a tool also has actions that only read, the name of a
// changing one has the action behind a dot: "checkpoints.restore". A role names
// only the part before the dot. paths are what the call changes. A tool that
// changes files asks again with Change, when it knows its paths.
func (rt *Runtime) MayUse(tool string, paths ...string) error {
	if rt == nil {
		return nil
	}
	places := rt.places(paths)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.mayUseLocked(tool, places)
}

// places are the paths relative to the workspace: each one after all links, and
// also as it is named, because a restore replaces a link and does not follow it.
func (rt *Runtime) places(paths []string) []string {
	root := rt.Root()
	var out []string
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		} else if path != root {
			path = filepath.Join(Canonical(filepath.Dir(path)), filepath.Base(path))
		}
		for _, path := range []string{Canonical(path), path} {
			if rel, err := filepath.Rel(root, path); err == nil {
				path = rel
			}
			if !slices.Contains(out, path) {
				out = append(out, path)
			}
		}
	}
	return out
}

func (rt *Runtime) mayUseLocked(tool string, places []string) error {
	now := rt.rightsLocked()
	name, action, _ := strings.Cut(tool, ".")
	if now.level == Look {
		switch {
		case !lookTools[name] || action != "":
			return rt.levelErrorLocked(tool, "only reading and searching work")
		case name == "run_command" && !rt.sandboxEnabled:
			return rt.levelErrorLocked(tool, "without the sandbox, nothing keeps a command from changing files")
		}
	}
	if now.role == nil {
		return nil
	}
	if !now.role.has(name) {
		return toolerr.Newf("The role %q does not have the tool %s. Its tools are: %s.", now.role.Name, name, strings.Join(now.role.Tools, ", "))
	}
	if !writeTools[tool] {
		return nil
	}
	for _, place := range places {
		if len(now.role.Folders) > 0 && !inOne(place, now.role.Folders) {
			return toolerr.Newf("%s was refused for %s: the role %q changes files only in %s.", tool, place, now.role.Name, strings.Join(now.role.Folders, ", "))
		}
		for _, keep := range now.role.Keep {
			if atOrBelow(place, keep) || atOrBelow(keep, place) {
				return toolerr.Newf("%s was refused for %s: the role %q does not change %s.", tool, place, now.role.Name, keep)
			}
		}
	}
	return nil
}

// has reports whether the role leaves a tool. Without role and workspace_context
// nobody could leave it, and a started command or script needs its other tools.
func (x *RoleLimits) has(tool string) bool {
	if len(x.Tools) == 0 || slices.Contains(x.Tools, tool) {
		return true
	}
	any := func(tools ...string) bool {
		return slices.ContainsFunc(tools, func(t string) bool { return slices.Contains(x.Tools, t) })
	}
	switch tool {
	case "role", "workspace_context":
		return true
	case "manage_task":
		return any("run_command", "check", "execute")
	}
	return false
}

// levelErrorLocked says what the owner can do. Gemini cannot ask for a level with
// a call, so the text goes through the chat.
func (rt *Runtime) levelErrorLocked(tool, why string) error {
	tool = strings.ReplaceAll(tool, ".", " ")
	if role := rt.levels.role; role != nil && rt.levels.owner != Look {
		return toolerr.Newf("%s was refused: the role %q has the level look, so %s. Leave the role first.", tool, role.Name, why)
	}
	how := "set the level with \"gemfingers config set level=build\" and start the server again"
	if rt.levels.console != "" {
		how = "press \"Build\" at the top of " + rt.levels.console + ", or run: gemfingers level build"
	}
	if rt.phonePage {
		how = "press \"Build\" on the approval page (saved on the owner's phone), or at the top of " + rt.levels.console
	}
	return toolerr.Newf("%s was refused: the level is look, so %s. Only the owner can change the level. If the task needs it, ask the owner to %s. Then send the call again.", tool, why, how)
}
