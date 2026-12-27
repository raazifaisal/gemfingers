package runtime

import (
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
)

// levelLab is a runtime whose clock the test moves.
type levelLab struct {
	*Runtime
	t   *testing.T
	now time.Time
}

func newLevelLab(t *testing.T) *levelLab {
	lab := &levelLab{Runtime: newTestRuntime(t, 1000), t: t, now: time.Now()}
	lab.levels.clock = func() time.Time { return lab.now }
	return lab
}

// passes moves the clock. asleep is a computer that slept: only the wall clock moves.
func (l *levelLab) passes(d time.Duration, asleep bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if asleep {
		l.now = l.now.Round(0)
	}
	l.now = l.now.Add(d)
}

func (l *levelLab) set(level Level, d time.Duration) {
	l.t.Helper()
	if err := l.SetLevel(level, d); err != nil {
		l.t.Fatal(err)
	}
}

func (l *levelLab) is(want Level, left time.Duration) {
	l.t.Helper()
	level, until := l.Level()
	if level != want || until.IsZero() != (left == 0) || left != 0 && until.Sub(l.now.Round(0)) != left {
		l.t.Fatalf("level %s until %s, want %s for %s", level, until, want, left)
	}
}

func TestBuildIsTheLevelAtTheStart(t *testing.T) {
	lab := newLevelLab(t)
	lab.is(Build, 0)
	if lab.Effective() != Build || (&RoleLimits{}).Level != Look {
		t.Error("the levels must be in the order look, build, wide")
	}
	for _, l := range []Level{Look, Build, Wide} {
		if got, err := ParseLevel(l.String()); err != nil || got != l {
			t.Errorf("%s: %v %v", l, got, err)
		}
	}
	if _, err := ParseLevel("all"); err == nil {
		t.Error("all is not a level")
	}
}

func TestBuildWithATimeLimitEndsInLook(t *testing.T) {
	for _, asleep := range []bool{false, true} {
		lab := newLevelLab(t)
		lab.set(Build, time.Hour)
		lab.is(Build, time.Hour)
		lab.passes(59*time.Minute, asleep)
		lab.is(Build, time.Minute)
		lab.passes(time.Minute, asleep)
		if lab.Effective() != Look { // Nobody asked for the level in between.
			t.Fatalf("asleep %v: still %s", asleep, lab.Effective())
		}
		lab.is(Look, 0)
	}
}

// A clock that somebody sets back does not make the time longer.
func TestAClockSetBackDoesNotMakeALevelLonger(t *testing.T) {
	lab := newLevelLab(t)
	lab.set(Build, time.Hour)
	end := lab.levels.until
	if !end.passed(end.awake) || !end.passed(end.wall) || end.passed(end.wall.Add(-time.Second)) {
		t.Error("each of the two clocks must be enough")
	}
}

func TestTheTimerEndsALevelWithoutAnyQuestion(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	if err := rt.SetLevel(Build, 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the timer has ended the level", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.levels.owner == Look && rt.levels.timer == nil
	})
}

func TestLevelsThatDoNotExistAreRefused(t *testing.T) {
	lab := newLevelLab(t)
	for _, bad := range []struct {
		level Level
		d     time.Duration
	}{{-1, 0}, {3, 0}, {Build, -time.Hour}, {Build, 9 * time.Hour}, {Look, time.Hour}, {Wide, time.Hour}} {
		if err := lab.SetLevel(bad.level, bad.d); err == nil {
			t.Errorf("%s for %s was accepted", bad.level, bad.d)
		}
	}
	lab.is(Build, 0)
}

func TestARoleOnlyLowersTheLevel(t *testing.T) {
	lab := newLevelLab(t)
	lab.SetRoleLimits(&RoleLimits{Name: "reviewer", Level: Look})
	if lab.Effective() != Look {
		t.Error("the role must lower the level")
	}
	lab.is(Build, 0) // The level of the owner stays.
	lab.SetRoleLimits(&RoleLimits{Name: "all", Level: Wide})
	if lab.Effective() != Build {
		t.Error("a role must not raise the level")
	}
	lab.SetRoleLimits(nil)
	if lab.Effective() != Build {
		t.Error("without a role the level of the owner counts")
	}
}

func TestLookAllowsOnlyToolsThatRead(t *testing.T) {
	lab := newLevelLab(t)
	lab.sandboxEnabled = true
	all := "read_file list_dir find_by_name grep_search code_outline git_history edit_file write_file checkpoints " +
		"checkpoints.restore run_command manage_task execute check workspace_context manage_plan role a_new_tool"
	for _, tool := range strings.Fields(all) {
		if err := lab.MayUse(tool); err != nil {
			t.Errorf("build refuses %s: %v", tool, err)
		}
	}
	lab.set(Look, 0)
	lab.SetAddresses("http://127.0.0.1:1/web", "")
	closed := map[string]bool{"edit_file": true, "write_file": true, "checkpoints.restore": true, "check": true, "a_new_tool": true}
	for _, tool := range strings.Fields(all) {
		err := lab.MayUse(tool)
		if (err != nil) != closed[tool] {
			t.Errorf("look, %s: %v", tool, err)
		}
		if err != nil && !strings.Contains(err.Error(), "gemfingers level build") {
			t.Errorf("the text does not say what the owner can do: %v", err)
		}
	}
	lab.sandboxEnabled = false
	if lab.MayUse("run_command") == nil {
		t.Error("without the sandbox, a command in look could change files")
	}
}

func TestARoleLimitsToolsAndPlaces(t *testing.T) {
	lab := newLevelLab(t)
	lab.SetRoleLimits(&RoleLimits{Name: "docs", Level: Build,
		Tools: []string{"read_file", "edit_file", "checkpoints", "execute"}, Folders: []string{"docs", "README.md"}, Keep: []string{"docs/old"}})
	for _, ok := range [][]string{
		{"read_file"}, {"edit_file"}, {"role"}, {"workspace_context"}, {"manage_task"}, {"checkpoints"},
		{"edit_file", "docs/a.md"}, {"edit_file", "README.md"}, {"checkpoints.restore", "docs/new"},
	} {
		if err := lab.MayUse(ok[0], ok[1:]...); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, bad := range [][]string{
		{"write_file"}, {"run_command"}, {"edit_file", "main.go"}, {"edit_file", "docs2/a"}, {"edit_file", "docs/../main.go"},
		{"edit_file", "docs/old/a.md"}, {"edit_file", "DOCS/OLD/a.md"}, {"edit_file", "/etc/hosts"},
		{"checkpoints.restore", "."}, {"checkpoints.restore", "docs"}, {"checkpoints.restore", "docs/new", "main.go"},
	} {
		if err := lab.MayUse(bad[0], bad[1:]...); err == nil {
			t.Errorf("%v was allowed", bad)
		}
	}
	if _, err := lab.Change("checkpoints.restore"); err == nil {
		t.Error("a restore without paths is one of the whole workspace")
	}
}

// The step down is not finished while a change that began before still writes.
func TestAStepDownWaitsForAChangeThatHasBegun(t *testing.T) {
	lab := newLevelLab(t)
	end, err := lab.Change("write_file", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	down := make(chan error, 1)
	go func() { down <- lab.SetLevel(Look, 0) }()
	eventually(t, "the level is look", func() bool { return lab.Effective() == Look })
	if _, err := lab.Change("write_file", "b.txt"); err == nil {
		t.Error("a new change began in look")
	}
	select {
	case <-down:
		t.Fatal("SetLevel returned while a file change was under way")
	case <-time.After(50 * time.Millisecond):
	}
	end()
	end()
	if err := <-down; err != nil {
		t.Fatal(err)
	}
}

func TestAnApprovalIsGoodOnlyForItsKind(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	host := rt.RequestKind("s", KindHost, "rm -rf /", "a host")
	if host.Text != "rm -rf /" || host.Command != "" || !rt.DecideApproval(host.ID, true) {
		t.Fatalf("%+v", host)
	}
	if _, ok := rt.ConsumeApproval("s", "rm -rf /"); ok {
		t.Error("the approval of a host was used for a command")
	}
	if _, ok := rt.ConsumeKind("s", KindHost, "rm -rf /"); !ok {
		t.Error("the approval was lost")
	}
	if command := rt.RequestApproval("s", "make", "x"); command.Kind != KindCommand || command.Text != "make" || command.Command != "make" {
		t.Errorf("%+v", command)
	}
}

// Linux has no test machine here, so this looks only at the arguments.
func TestBwrapMakesTheProjectReadOnlyInLook(t *testing.T) {
	pinWSL(t, false)
	ws := t.TempDir()
	box := testBox(ws, "/none")
	box.look, box.policy = true, Look.policy(config.Policy{Network: config.NetworkOpen})
	args := strings.Join(buildBwrapArgs(box, nil, "/bin/sh", nil), " ")
	if ws = Canonical(ws); !strings.Contains(args, "--ro-bind "+ws+" "+ws) || strings.Contains(args, " --bind "+ws) || !strings.Contains(args, "--unshare-net") {
		t.Error(args)
	}
}

func TestWideGivesBackTheLevelFromBefore(t *testing.T) {
	for _, step := range []struct {
		level Level
		limit time.Duration
		after Level
	}{{Look, 0, Look}, {Build, 0, Build}, {Build, time.Hour, Build}, {Build, 20 * time.Minute, Look}} {
		lab := newLevelLab(t)
		if !lab.SandboxActive() || !sandboxSharesLocalhost {
			t.Skip("wide needs the sandbox of macOS")
		}
		for _, err := range []error{lab.SetLevel(step.level, step.limit), lab.SetLevel(Wide, 0), lab.SetLevel(Wide, 0)} { // The second click must not make wide the level from before.
			if err != nil {
				t.Fatal(err)
			}
		}
		if next := lab.AfterLevel(); next != step.after {
			t.Errorf("%+v: the owner sees that %s follows", step, next)
		}
		lab.passes(WideTime-time.Second, true)
		if lab.Effective() != Wide {
			t.Errorf("%+v: wide ended too early", step)
		}
		lab.passes(time.Second, true)
		if now := lab.Effective(); now != step.after {
			t.Errorf("%+v: the level is %s", step, now)
		}
	}
}
