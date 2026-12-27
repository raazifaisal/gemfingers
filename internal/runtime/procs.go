package runtime

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/census"
)

// markerEnv is set for every command. Programs inherit it, so it finds the ones
// that left the process group and whose parent is already gone.
const markerEnv = "GEMFINGERS_TASK"

const (
	minLook   = 20 * time.Millisecond
	maxLook   = 2 * time.Second
	killTime  = time.Second
	calmLooks = 6 // On a busy Mac, one look in four misses a program that forks and exits all the time.
)

// proc is one running process of this user.
type proc struct {
	pid, ppid, pgid int
	start           int64 // separates a reused pid from the process we know
	zombie          bool
	profile         string // mark of the command whose sandbox profile it has
	identity
}

// identity is read once for each process, because it costs a system call.
type identity struct {
	id, parent uint64 // unique numbers of the process and of its first parent; 0 if the system has none
	mark       string // value of markerEnv
}

// family is every process that one command started, directly or not.
type family struct {
	mark    string
	group   int    // process group of the shell; 0 once it is empty, because the number can be reused
	since   int64  // start of the shell; older processes cannot belong to it
	members []proc // alive at the last look
	calm    int    // how many looks in a row found nothing
	rights  rights // what its sandbox profile allows, for its whole life

	// task is what only the profile of this command allows. Without a census it is
	// the zero value, which nobody carries.
	task census.Name
}

// gone reports that nothing of f is left.
func (f *family) gone() bool { return f.calm > 0 && !f.unsure() }

// unsure reports that the last look found nothing, but that this is no proof yet.
func (f *family) unsure() bool {
	return f.calm > 0 && f.calm < calmLooks && f.task != census.Name{}
}

// procWatch follows the processes of all commands. It looks often while a
// command is new and every two seconds later, and not at all without commands.
type procWatch struct {
	list     func() ([]proc, error)
	mu       sync.Mutex
	looked   sync.Cond
	families []*family
	known    map[int]proc
	newest   time.Time
	wake     chan struct{}
	running  bool
	guard    guardian
	run      census.Name // What the profiles of all commands allow.
	tick     func()      // Runs after each look. The timer of a level is late after a sleep, and this is not.
}

func newProcWatch() *procWatch {
	w := &procWatch{list: listProcs, wake: make(chan struct{}, 1)}
	w.looked.L = &w.mu
	return w
}

// add follows a shell that has just started as the leader of its own group. A
// command without a sandbox has the zero value for run.
func (w *procWatch) add(f *family, run census.Name) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if run != (census.Name{}) {
		w.run = run
	}
	w.families = append(w.families, f)
	w.newest = time.Now()
	w.look()
	if !w.running {
		w.running = true
		go w.loop()
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *procWatch) remove(f *family) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.families = slices.DeleteFunc(w.families, func(other *family) bool { return other == f })
	w.guard.set(w.targets())
}

func (w *procWatch) loop() {
	for {
		w.mu.Lock()
		if len(w.families) == 0 {
			w.running = false
			w.mu.Unlock()
			return
		}
		pause := min(max(time.Since(w.newest)/4, minLook), maxLook)
		w.mu.Unlock()
		select {
		case <-time.After(pause):
		case <-w.wake:
			continue
		}
		w.mu.Lock()
		w.look()
		w.mu.Unlock()
		if w.tick != nil {
			w.tick()
		}
	}
}

// look updates every family. The caller holds w.mu. When one seems to be empty, it
// looks again at once, until that is sure. After an error the families stay as
// they were: an error never means "gone".
func (w *procWatch) look() error {
	for try := 1; try == 1 || try <= 4*calmLooks && slices.ContainsFunc(w.families, (*family).unsure); try++ {
		if err := w.scan(); err != nil {
			return err
		}
	}
	w.guard.set(w.targets())
	w.looked.Broadcast()
	return nil
}

func (w *procWatch) scan() error {
	table, err := w.list()
	if err != nil {
		return err
	}
	var since []int64
	for _, f := range w.families {
		if f.since == 0 {
			for _, p := range table {
				if p.pid == f.group {
					f.since = p.start
				}
			}
		}
		since = append(since, f.since)
	}
	known := map[int]proc{}
	groups := map[int]bool{} // Also those of zombies: their numbers are still in use.
	var young []proc
	for _, p := range table {
		groups[p.pgid] = true
		if len(since) == 0 || p.zombie {
			continue
		}
		old, seen := w.known[p.pid]
		if seen = seen && old.start == p.start; seen {
			p.identity, p.profile = old.identity, old.profile
		}
		if p.profile == "" { // Always again: sandbox-exec has no profile until it has read it.
			p.profile = w.profileOf(p.pid)
		}
		if p.profile == "" && p.start < slices.Min(since) {
			continue
		}
		if !seen {
			p.identity = identify(p.pid)
		}
		known[p.pid] = p
		young = append(young, p)
	}
	w.known = known
	for _, f := range w.families {
		f.update(young)
		// A quick shell is a zombie at the first look, which can miss the program that
		// it has just started. So the shell alone keeps the group.
		if !groups[f.group] {
			f.group = 0
		}
	}
	return nil
}

// profileOf returns the mark of the command whose sandbox profile pid has. Almost
// all programs are not ours, and one question about the run is enough for them.
func (w *procWatch) profileOf(pid int) string {
	if !w.run.CarriedBy(pid) {
		return ""
	}
	for _, f := range w.families {
		if f.task.CarriedBy(pid) {
			return f.mark
		}
	}
	return ""
}

// update finds the members of f in the current process table.
func (f *family) update(table []proc) {
	before := map[int]int64{}
	ids := map[uint64]bool{}
	for _, p := range f.members {
		before[p.pid] = p.start
		ids[p.id] = p.id != 0
	}
	pids := map[int]bool{}
	f.members = nil
	for grew := true; grew; {
		grew = false
		for _, p := range table {
			if pids[p.pid] || p.start < f.since && p.profile != f.mark {
				continue
			}
			start, same := before[p.pid]
			if p.profile == f.mark || (same && start == p.start) || (f.group != 0 && p.pgid == f.group) ||
				pids[p.ppid] || ids[p.parent] || p.mark == f.mark {
				pids[p.pid] = true
				ids[p.id] = p.id != 0
				f.members = append(f.members, p)
				grew = true
			}
		}
	}
	if f.calm++; len(f.members) > 0 {
		f.calm = 0
	}
}

// targets lists what kill needs to stop everything: groups as negative numbers.
func (w *procWatch) targets() string {
	var out []string
	for _, f := range w.families {
		if f.group != 0 {
			out = append(out, strconv.Itoa(-f.group))
		}
		for _, p := range f.members {
			if p.pgid != f.group {
				out = append(out, strconv.Itoa(p.pid))
			}
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// kill stops all processes of the families, or of every family when none is
// given, and says whether they are gone. If not, it returns those that it saw
// last. It looks again after each round, because a program can start another one
// between the look and the signal.
func (w *procWatch) kill(families ...*family) (alive []proc, gone bool) {
	for end := time.Now().Add(killTime); ; time.Sleep(10 * time.Millisecond) {
		w.mu.Lock()
		err := w.look()
		if families == nil {
			families = slices.Clone(w.families)
		}
		alive, gone = nil, err == nil
		for _, f := range families {
			gone = gone && f.gone()
			if f.group != 0 {
				killPid(-f.group)
			}
			for _, p := range f.members {
				killPid(p.pid)
			}
			alive = append(alive, f.members...)
		}
		w.mu.Unlock()
		if gone || time.Now().After(end) {
			return alive, gone || err != nil && len(alive) == 0 // Without a list, the signal to the group has to do.
		}
		for _, f := range families {
			if f.task != (census.Name{}) {
				_ = f.task.End(time.Until(end)) // The next look tells whether it worked.
			}
		}
	}
}

// leftBehind returns what still runs after a command ended. Programs that are
// only finishing get a moment to do so.
func (w *procWatch) leftBehind(f *family) (alive []proc, gone bool, err error) {
	for try := 1; ; try++ {
		w.mu.Lock()
		err = w.look()
		alive, gone = f.members, f.gone()
		w.mu.Unlock()
		if err == nil && gone || try == 4 {
			return alive, gone, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// close is for the end of the server. The guardian stops what is still alive.
func (w *procWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.guard.close()
}

// release waits until no process of f is alive and forgets f.
func (w *procWatch) release(f *family) {
	w.mu.Lock()
	for len(f.members) > 0 || f.unsure() {
		w.looked.Wait()
	}
	w.mu.Unlock()
	w.remove(f)
}
