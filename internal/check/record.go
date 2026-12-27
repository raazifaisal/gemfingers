package check

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/checkpoint"
	"gemfingers/internal/pathid"
	"gemfingers/internal/toolerr"
)

const (
	// Limit is the time that one check gets.
	Limit      = 10 * time.Minute
	maxClients = 100
	// untested is a stamp that no file has. It marks a file whose tests failed, so
	// that it stays selected also when its old content comes back.
	untested = "untested"
)

// Record remembers what was tested, for one workspace and only in memory. It
// compares content, so it does not matter who changed a file, and a file that
// was put back is no change.
//
// It is a help for Gemini and no control: the code of the project runs in the
// same process as its tests, and it can forge a pass.
type Record struct {
	workspace string
	store     *checkpoint.Store

	mu     sync.Mutex
	base   checkpoint.Files  // What the workspace held before the first change.
	tested map[string]string // For files whose tests ran since then: the stamp that passed, or untested.
	runs   map[project]*run  // The last run of each project.
	full   map[project]*run  // The last pass of all tests of each project.
	missed map[string]string // Changed files that have no test, with their stamp.
	made   map[string]string // Data that the tests write anew in each run, with the stamp that they left.
	owner  string            // The owner's command at the last look.
	count  int               // Of all runs.
	task   string            // The check that runs now.

	toldMu sync.Mutex
	told   map[string]string // The last line that each client got.
}

type run struct {
	project
	label  string
	number int
	result Result
	failed int
	all    bool
	start  checkpoint.Files
	wrote  map[string]bool // The files that changed while the tests ran.
	text   string
}

// bad is true for a run that has to be repeated.
func (r *run) bad() bool { return r.result != NoFailures && r.result != NoTests }

var (
	openMu sync.Mutex
	opened = map[string]*Record{}
)

// For returns the record of a workspace. Everyone in this process gets the same one.
func For(workspace string) *Record {
	workspace = pathid.Canonical(workspace)
	openMu.Lock()
	defer openMu.Unlock()
	if opened[workspace] == nil {
		opened[workspace] = &Record{
			workspace: workspace, store: checkpoint.Open(workspace), tested: map[string]string{},
			runs: map[project]*run{}, full: map[project]*run{}, missed: map[string]string{}, made: map[string]string{}, told: map[string]string{},
		}
	}
	return opened[workspace]
}

// Setup is what the server knows besides the project.
type Setup struct {
	Owner  string // The command that the owner set for the tests, or "".
	Python string // The newest Python on the owner's PATH.
}

// Saved is called when a checkpoint was made and before anything changes. The
// first time, that is what all later changes are compared with.
func (r *Record) Saved() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.base.Known() {
		r.base = r.store.State()
	}
}

// Before is Saved for a change that makes its checkpoint itself, as a restore does.
func (r *Record) Before() {
	now, err := r.store.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil && !r.base.Known() {
		r.base = now
	}
}

// useLocked forgets the results when the owner has named another command. They say
// nothing about it.
func (r *Record) useLocked(owner string) {
	if owner == r.owner {
		return
	}
	r.owner = owner
	clear(r.runs)
	clear(r.full)
	clear(r.missed)
	for name := range r.tested {
		r.tested[name] = untested
	}
}

func (r *Record) layout(now checkpoint.Files, setup Setup) (*layout, error) {
	root, err := os.OpenRoot(r.workspace)
	if err != nil {
		return nil, err
	}
	return &layout{
		files: now, root: root, owner: setup.Owner, python: setup.Python,
		nearest: map[project]project{}, scripts: map[string]string{},
	}, nil
}

// changedLocked names the files that are different from what their tests saw.
func (r *Record) changedLocked(now checkpoint.Files) []string {
	names := map[string]bool{}
	for _, name := range now.Changed(r.base) {
		names[name] = true
	}
	for name, stamp := range r.tested {
		names[name] = stamp != now.Stamp(name)
	}
	maps.DeleteFunc(names, func(name string, changed bool) bool { return !changed || !matters(name) })
	return slices.Sorted(maps.Keys(names))
}

// missedLocked reports whether the last look found no test for this content.
func (r *Record) missedLocked(now checkpoint.Files, name string) bool {
	stamp, known := r.missed[name]
	return known && stamp == now.Stamp(name)
}

// seenLocked is for a changed file that belongs to no project, such as data beside
// two of them. Only all tests of all projects can say something about it.
func (r *Record) seenLocked(now checkpoint.Files, l *layout, name string) bool {
	projects := l.projects()
	for p := range projects {
		saw := r.full[p]
		if last := r.runs[p]; saw == nil && last != nil && last.result == NoTests && last.all {
			saw = last
		}
		if saw == nil || saw.start.Stamp(name) != now.Stamp(name) {
			return false
		}
	}
	return len(projects) > 0
}

// Line is the one line about the tests under other results. It is empty when
// there is nothing to say: no change and no check, or no tests in the project.
// With onlyNew, a line that this client already got is not repeated. When ctx ends
// first, there is no line: a slow checkpoint of another call can hold the store, and
// a look at a large project takes time too.
func (r *Record) Line(ctx context.Context, client string, onlyNew bool, owner func() string) string {
	if ctx.Err() != nil {
		return ""
	}
	found := make(chan string, 1)
	go func() {
		var line string
		var err error // Caught prints it.
		defer func() { found <- line }()
		defer toolerr.Caught("the line about the tests", &err)
		line = r.line(owner)
	}()
	var line string
	select {
	case line = <-found:
	case <-ctx.Done():
		return ""
	}
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	if len(r.told) >= maxClients {
		clear(r.told)
	}
	repeated := r.told[client] == line
	r.told[client] = line
	if onlyNew && repeated {
		return ""
	}
	return line
}

func (r *Record) line(owner func() string) string {
	r.mu.Lock()
	known := r.base.Known()
	r.mu.Unlock()
	if !known {
		return ""
	}
	now, err := r.store.Now()
	if err != nil {
		return ""
	}
	l, err := r.layout(now, Setup{Owner: owner()})
	if err != nil {
		return ""
	}
	defer l.root.Close()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.useLocked(l.owner)
	return r.lineLocked(now, l)
}

func (r *Record) lineLocked(now checkpoint.Files, l *layout) string {
	if r.task != "" {
		return "Checks: running (task " + r.task + ")"
	}
	// A failure in one project stays in the line when another one passes.
	var show *run
	for _, x := range r.runs {
		if x.bad() && !l.projects()[x.project] { // The project is gone.
			continue
		}
		if x.result != NoTests && (show == nil || x.bad() && !show.bad() || x.bad() == show.bad() && x.number > show.number) {
			show = x
		}
	}
	if show != nil && show.bad() {
		changed := slices.DeleteFunc(now.Changed(show.start), func(name string) bool {
			_, ok := l.projectOf(name)
			return !ok || !matters(name)
		})
		what := string(show.result)
		switch {
		case show.result == Failures && show.failed > 0:
			what = Tally{Unit: "failure"}.count(show.failed)
		case show.result == Unknown:
			what = "result not known"
		}
		return "Checks: " + what + where(show, l) + ", " + since(len(changed))
	}
	changed, bare := 0, 0 // bare is for files that have no test.
	for _, name := range r.changedLocked(now) {
		_, ok := l.projectOf(name)
		switch {
		case r.missedLocked(now, name), !ok && language(name) != "":
			bare++
		case ok, show != nil && !r.seenLocked(now, l, name):
			changed++
		}
	}
	if show == nil {
		if changed == 0 {
			return ""
		}
		return "Checks: not run since the last change (" + Tally{Unit: "file"}.count(changed) + ")"
	}
	what := "tests of the changed files"
	if show.all {
		what = "all tests"
	}
	line := "Checks: passed (" + what + where(show, l) + "), " + since(changed)
	if bare > 0 {
		line += ", " + Tally{Unit: "changed file"}.count(bare) + " without a test"
	}
	return line
}

// where names the project of a run, unless it is the only one.
func where(x *run, l *layout) string {
	if x.dir == "." && len(l.projects()) < 2 {
		return ""
	}
	return " of " + x.label
}

func since(files int) string {
	if files == 0 {
		return "0 changes since"
	}
	return Tally{Unit: "file"}.count(files) + " changed since"
}

// Run is one check: from the choice of the tests to the text for Gemini.
type Run struct {
	Plan
	Reader
	// Wrote is how much the tests added to their cache on the disk.
	Wrote func() int64

	record *Record
	owner  string
	start  checkpoint.Files
	wrote  map[string]bool
	began  time.Time
}

const sameResult = "Nothing changed since this result."

// Next chooses the tests for the files that changed since their tests last
// passed. When there is nothing to run, it returns the text for Gemini instead.
func (r *Record) Next(all bool, setup Setup) (*Run, string, error) {
	r.mu.Lock()
	task := r.task
	r.mu.Unlock()
	if task != "" {
		return nil, "", busy(task)
	}
	now, err := r.store.Now()
	if errors.Is(err, checkpoint.ErrOff) {
		if setup.Owner == "" {
			return nil, "", toolerr.New("check finds the changed files with the checkpoints, and the owner started the server without them. Use run_command for the tests.")
		}
	} else if err != nil {
		return nil, "", err
	}
	l, err := r.layout(now, setup)
	if err != nil {
		return nil, "", err
	}
	defer l.root.Close()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.useLocked(l.owner)
	if !r.base.Known() {
		r.base = now
	}
	groups, lost := map[project][]string{}, []string{}
	if now.Known() {
		for _, name := range r.changedLocked(now) {
			if p, ok := l.projectOf(name); ok {
				groups[p] = append(groups[p], name)
			} else if language(name) != "" || !r.seenLocked(now, l, name) {
				lost = append(lost, name)
			}
		}
	}
	choice := r.choiceLocked(now, l, groups, all)
	if len(choice) == 0 {
		return nil, r.nothingLocked(now, l, all, lost), nil
	}
	first := choice[0]
	last := r.runs[first]
	// After a failed run of all tests, the tests of the changed files can pass
	// although the failure is still there.
	plan := l.plan(first, groups[first], all || last != nil && last.bad() && last.all)
	plan.outcome.Dir = filepath.Join(r.workspace, filepath.FromSlash(first.dir))
	plan.outcome.Changed = weaker(plan.files)
	if !all && plan.outcome.Partial == "" && len(l.projects()) > 1 {
		plan.outcome.Partial = "Other projects that use them were not tested; All true tests everything."
	}
	plan.outcome.Others = r.othersLocked(now, l, choice[1:], groups, all)
	var data []string // Without a language and a project. It is seen when all projects have run.
	for _, name := range lost {
		if language(name) != "" {
			plan.missed = append(plan.missed, name)
		} else if !all {
			data = append(data, name)
		}
	}
	if missed := append(data, plan.missed...); len(missed) > 0 {
		plan.outcome.Missed = "No test of this run sees these changed files: " + list(missed, 5) + "."
	}
	x := &Run{Plan: plan, Reader: newReader(plan.reader), record: r, owner: l.owner}
	if plan.Command == "" {
		plan.missed = append(plan.missed, plan.files...)
		text := Outcome{Result: NoTests, Others: plan.outcome.Others,
			Reason: fmt.Sprintf("No test belongs to the %s: %s. All true runs all tests.", Tally{Unit: "changed file"}.count(len(plan.missed)), list(plan.missed, 5))}.Text()
		x.start = now
		r.rememberLocked(x, NoTests, 0, text)
		return nil, text, nil
	}
	return x, "", nil
}

func busy(task string) error {
	return toolerr.Newf("A check is already running as task %s. Wait for it with manage_task Action \"status\".", task)
}

// choiceLocked lists the projects that need a run, the most important one first.
func (r *Record) choiceLocked(now checkpoint.Files, l *layout, groups map[project][]string, all bool) []project {
	var choice []project
	if l.owner != "" && !now.Known() {
		return []project{{".", kindOwner}}
	}
	fresh := func(p project) bool { return r.freshLocked(now, l, p, all) }
	present := map[project]bool{}
	if all || slices.ContainsFunc(slices.Collect(maps.Values(r.runs)), (*run).bad) {
		present = l.projects()
	}
	if all {
		for p := range present {
			last := r.runs[p]
			none := last != nil && last.result == NoTests && last.all && r.sameLocked(now, l, last, true)
			if last != nil && last.bad() || !none && (r.full[p] == nil || !r.sameLocked(now, l, r.full[p], true)) {
				choice = append(choice, p)
			}
		}
	} else {
		for p, names := range groups {
			if slices.ContainsFunc(names, func(name string) bool { return !r.missedLocked(now, name) }) {
				choice = append(choice, p)
			}
		}
		for p, last := range r.runs {
			if last.bad() && present[p] && !slices.Contains(choice, p) {
				choice = append(choice, p)
			}
		}
	}
	number := func(p project) int {
		if r.runs[p] == nil || !r.runs[p].bad() {
			return 0
		}
		return r.runs[p].number
	}
	slices.SortFunc(choice, func(a, b project) int {
		// Projects that fail again and again must not keep the others waiting, and
		// they take turns.
		switch x, y := fresh(a), fresh(b); {
		case x && !y:
			return -1
		case y && !x:
			return 1
		case !x:
			return cmp.Compare(r.runs[a].number, r.runs[b].number)
		}
		return cmp.Or(cmp.Compare(number(b), number(a)), cmp.Compare(len(groups[b]), len(groups[a])), cmp.Compare(a.dir, b.dir), cmp.Compare(a.kind, b.kind))
	})
	return choice
}

// freshLocked reports whether something changed for a project since its last run.
func (r *Record) freshLocked(now checkpoint.Files, l *layout, p project, all bool) bool {
	last := r.runs[p]
	return last == nil || !r.sameLocked(now, l, last, all)
}

// sameLocked reports whether no file of a project changed since the start of a
// run. With all, no file of the workspace: a project can use the code of another
// one, and nobody knows which ones do.
func (r *Record) sameLocked(now checkpoint.Files, l *layout, old *run, all bool) bool {
	return !slices.ContainsFunc(now.Changed(old.start), func(name string) bool {
		if all {
			stamp, made := r.made[name]
			return matters(name) && !(made && old.wrote[name] && stamp == now.Stamp(name))
		}
		of, ok := l.projectOf(name)
		return ok && of == old.project && matters(name)
	})
}

// nothingLocked is the answer when there is nothing to run.
func (r *Record) nothingLocked(now checkpoint.Files, l *layout, all bool, lost []string) string {
	var last *run
	runs := r.runs
	if all && len(r.full) > 0 {
		runs = r.full
	}
	for _, x := range runs {
		if last == nil || x.number > last.number {
			last = x
		}
	}
	where := "this workspace"
	if len(lost) > 0 {
		where = list(lost, 5)
	}
	noSetup := "The server knows no test setup for " + where + "."
	if !all && len(l.projects()) > 0 {
		noSetup += " All true runs the tests of all projects."
	}
	noSetup += " The owner can name a command: gemfingers config set check-command=\"make test\""
	// The last result names the files that it did not see.
	named := !slices.ContainsFunc(lost, func(name string) bool { return !r.missedLocked(now, name) })
	switch {
	case last != nil && named:
		return last.text + "\n" + sameResult
	case all || len(lost) > 0:
		return Outcome{Result: NoTests, Reason: noSetup}.Text()
	}
	return Outcome{Result: NoTests, Reason: "Nothing changed since the server started, so no test was run. All true runs all tests."}.Text()
}

// othersLocked names the projects that need another call, and those for which
// another call would only repeat a bad result.
func (r *Record) othersLocked(now checkpoint.Files, l *layout, rest []project, groups map[project][]string, all bool) string {
	var names, known []string
	for _, p := range rest {
		if last := r.runs[p]; last != nil && last.bad() && !r.freshLocked(now, l, p, all) {
			known = append(known, last.label+": "+string(last.result))
			continue
		}
		text := l.plan(p, groups[p], all).Label
		if n := len(groups[p]); n > 0 {
			text += ", " + Tally{Unit: "changed file"}.count(n)
		}
		names = append(names, text)
	}
	var lines []string
	if len(names) > 0 {
		again := "Call check again."
		if all {
			again = "Call check with All true again."
		}
		lines = append(lines, "Not checked yet: "+list(names, 5)+". "+again)
	}
	if len(known) > 0 {
		lines = append(lines, "No change since the last result of "+list(known, 5)+".")
	}
	return strings.Join(lines, "\n")
}

// weaker names changed tests and settings: a pass after a change of them proves
// less, and the owner should be able to see it.
func weaker(files []string) string {
	names := slices.DeleteFunc(slices.Clone(files), func(name string) bool { return !isTest(name) && !isSetting(name) })
	if len(names) == 0 {
		return ""
	}
	return "Changed since the last pass, and part of the tests: " + list(names, 5) + "."
}

func list(names []string, limit int) string {
	var out []string
	for _, name := range names[:min(len(names), limit)] {
		out = append(out, strings.Join(strings.Fields(name), " "))
	}
	if more := len(names) - limit; more > 0 {
		out = append(out, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(out, ", ")
}

// Begin is called when the checkpoint is saved and just before the tests start.
func (x *Run) Begin(task string) error {
	x.record.mu.Lock()
	defer x.record.mu.Unlock()
	if x.record.task != "" {
		return busy(x.record.task)
	}
	x.record.task = task
	// A file that changes from now on was perhaps not seen by its tests.
	x.start, x.began = x.record.store.State(), time.Now()
	return nil
}

// Abort says that the tests did not start after Begin.
func (x *Run) Abort() {
	x.record.mu.Lock()
	defer x.record.mu.Unlock()
	x.record.task = ""
}

// End is how the command ended. It has the fields of runtime.End.
type End struct {
	TaskID   string
	Code     int
	TimedOut bool
	Canceled bool
	Output   []byte
	Left     string
}

// unrun names the changed test files that are not in the report: the runner
// finds other names, or the script chooses the files.
func (x *Run) unrun(t Tally) string {
	names := slices.DeleteFunc(slices.Clone(x.tests), func(name string) bool {
		return t.Files[filepath.Join(x.record.workspace, filepath.FromSlash(name))]
	})
	if t.Unreadable || len(names) == 0 {
		return ""
	}
	return "These changed test files did not run: " + list(names, 5) + ". The runner does not look for such names, or the script \"test\" chooses other files."
}

// Finish gives the result and stores it.
func (x *Run) Finish(end End, hide func(b []byte, from, to int) string) string {
	if end.Canceled {
		x.Abort()
		return "Check was canceled. The record did not change."
	}
	o := x.outcome
	o.Tally = x.Tally(end.Output, end.TimedOut)
	o.Tally.OwnersCommand = x.kind == kindOwner
	o.Doubt = joinLines(joinLines(o.Doubt, x.unrun(o.Tally)), x.moved())
	if o.Result = Verdict(o.Tally, end.Code, end.TimedOut); o.Result == NoFailures && o.Doubt != "" {
		o.Result = Unknown
	}
	o.Code, o.TimedOut, o.Limit, o.Took = end.Code, end.TimedOut, Limit, time.Since(x.began)
	o.Output, o.Left, o.TaskID, o.Hide = end.Output, end.Left, end.TaskID, hide
	if x.Wrote != nil {
		o.Wrote = x.Wrote()
	}
	text := o.Text()
	x.record.mu.Lock()
	defer x.record.mu.Unlock()
	x.record.task = ""
	x.record.rememberLocked(x, o.Result, o.Tally.Failed, text)
	return text
}

// moved looks for files that changed while the tests ran, also when the old content
// is back: nobody knows which content the tests read. What the tests write
// themselves shows in two runs one after the other. Then it is no reason for doubt,
// as long as it is the same content again or no program code.
func (x *Run) moved() string {
	if !x.start.Known() {
		return ""
	}
	r := x.record
	now, err := r.store.Now()
	if err != nil {
		return "The server could not look at the files after the tests, so nobody knows whether they changed: " + err.Error()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var before map[string]bool
	if last := r.runs[x.project]; last != nil {
		before = last.wrote
	}
	x.wrote = map[string]bool{}
	for _, name := range now.Changed(x.start) {
		x.wrote[name] = matters(name)
	}
	var names []string
	for _, name := range now.Touched(x.start) {
		x.wrote[name] = matters(name)
		same := now.Stamp(name) == x.start.Stamp(name)
		switch {
		case !matters(name):
		case !before[name] || !same && language(name) != "":
			names = append(names, name)
		case !same:
			r.made[name] = now.Stamp(name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "These files were written while the tests ran, so nobody knows what the tests read: " + list(names, 5) + ". Call check again."
}

// rememberLocked moves the files that a pass covered, and only these, to what
// they held when the tests started.
func (r *Record) rememberLocked(x *Run, result Result, failed int, text string) {
	if x.owner != r.owner { // The owner has named another command while this one ran.
		return
	}
	r.count++
	last := &run{project: x.project, label: x.Label, number: r.count, result: result, failed: failed, all: x.all, start: x.start, wrote: x.wrote, text: text}
	r.runs[x.project] = last
	if !x.start.Known() {
		return
	}
	for _, name := range x.missed {
		r.missed[name] = x.start.Stamp(name)
	}
	for _, name := range x.files {
		delete(r.missed, name)
		switch {
		case result == NoFailures:
			r.tested[name] = x.start.Stamp(name)
		case last.bad():
			r.tested[name] = untested
		default:
			r.missed[name] = x.start.Stamp(name)
		}
	}
	if result == NoFailures && x.all {
		r.full[x.project] = last
	}
}
