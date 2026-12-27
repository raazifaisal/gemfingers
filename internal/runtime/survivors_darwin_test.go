//go:build darwin

package runtime

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/census"
	"gemfingers/internal/config"
)

// detach runs a perl script after a double fork, in a session of its own, with
// no open files and no environment.
func detach(script string) string {
	return `/usr/bin/perl -e 'use POSIX; exit 0 if fork; POSIX::setsid(); exit 0 if fork; POSIX::close($_) for 0..63; %ENV = (); exec {"/usr/bin/perl"} "x", "-e", $ARGV[0]' ` + shellQuoteForTest(script)
}

const (
	sleeper = `open(F, ">", "pid"); print F $$; close F; sleep 20`
	// forever forks and exits all the time, for five seconds at most.
	forever = `my $end = time + 5; while (time < $end) { exit 0 if fork }`
)

func runName(rt *Runtime) census.Name {
	return census.For(runService(filepath.Dir(rt.SandboxHome())))
}

func left(t *testing.T, name census.Name) []int {
	t.Helper()
	pids, err := name.Carriers()
	if err != nil {
		t.Fatal(err)
	}
	return pids
}

func needCensus(t *testing.T) {
	t.Helper()
	if !censusWorks() {
		t.Fatal("the census does not work on this Mac")
	}
}

func TestADetachedProgramIsATask(t *testing.T) {
	needCensus(t)
	rt := newTestRuntime(t, 5000)
	s := rt.Session("s1")
	text, err := RunCommand(rt, s, detach(sleeper), false, 5000, false)
	if err != nil || !strings.Contains(text, "left a program running as a background task with task id: s1/task-2") {
		t.Fatalf("%q %v", text, err)
	}
	pid := pidIn(t, rt, "pid")
	if list := mustManage(t, rt, s, "list", ""); !strings.Contains(list, "s1/task-2 RUNNING") || !strings.Contains(list, strconv.Itoa(pid)) {
		t.Fatalf("list %q", list)
	}
	mustManage(t, rt, s, "kill", "s1/task-2")
	if alive(pid) {
		t.Fatal("it still runs after kill")
	}
}

// Each generation of such a program is gone before the next look at the list.
func TestProgramsThatForkAllTheTimeAreStopped(t *testing.T) {
	needCensus(t)
	for _, many := range []int{1, 8} {
		t.Run(strconv.Itoa(many), func(t *testing.T) {
			rt := newTestRuntime(t, 5000)
			s := rt.Session("s1")
			command := strings.Repeat(detach(forever)+"\n", many)
			text, err := RunCommand(rt, s, command, false, 5000, false)
			if err != nil || !strings.Contains(text, "s1/task-2") {
				t.Fatalf("not in the list: %q %v", text, err)
			}
			began := time.Now()
			mustManage(t, rt, s, "kill", "s1/task-2")
			if took := time.Since(began); took > time.Second {
				t.Errorf("manage_task took %v", took)
			}
			if pids := left(t, runName(rt)); len(pids) > 0 {
				t.Fatalf("still running after kill: %v", pids)
			}
			if _, err := RunCommand(rt, s, command, false, 5000, false); err != nil {
				t.Fatal(err)
			}
			name := runName(rt)
			began = time.Now()
			rt.KillAll()
			if took := time.Since(began); took > time.Second {
				t.Errorf("KillAll took %v", took)
			}
			if pids := left(t, name); len(pids) > 0 {
				t.Fatalf("still running after KillAll: %v", pids)
			}
		})
	}
}

func TestAStopLeavesOtherServersAlone(t *testing.T) {
	needCensus(t)
	one, other := newTestRuntime(t, 5000), newTestRuntime(t, 5000)
	for _, rt := range []*Runtime{one, other} {
		if _, err := RunCommand(rt, rt.Session("s1"), detach(sleeper), false, 5000, false); err != nil {
			t.Fatal(err)
		}
	}
	mine, theirs := pidIn(t, one, "pid"), pidIn(t, other, "pid")
	one.KillAll()
	if err := EndStaleRuns(); err != nil {
		t.Fatal(err)
	}
	if alive(mine) || !alive(theirs) {
		t.Fatalf("own program alive: %v, program of the other server alive: %v", alive(mine), alive(theirs))
	}
}

// After kill -9 of the server and of its guardian, nobody stops the programs but
// the next start.
func TestAStartEndsTheProgramsOfADeadServer(t *testing.T) {
	needCensus(t)
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := newTestRuntime(t, 5000)
	if _, err := RunCommand(rt, rt.Session("s1"), detach(sleeper), false, 5000, false); err != nil {
		t.Fatal(err)
	}
	pid, root := pidIn(t, rt, "pid"), filepath.Dir(rt.SandboxHome())
	if err := EndStaleRuns(); err != nil || !alive(pid) || !isFile(filepath.Join(root, "lock")) {
		t.Fatalf("a run with a held lock was touched: %v", err)
	}
	_ = rt.dirs.lock.Close() // The system does this when a server dies.
	if err := EndStaleRuns(); err != nil {
		t.Fatal(err)
	}
	if alive(pid) {
		t.Error("the program still runs")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
}

func TestAStartWithoutOlderRunsMakesNoFolders(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", filepath.Join(t.TempDir(), "new"))
	if err := EndStaleRuns(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(config.Dir()); !os.IsNotExist(err) {
		t.Fatalf("it made the data folder: %v", err)
	}
}

// The stop has to wait for whoever is in the gate, and nobody enters after it.
func TestTheGateHoldsTheStop(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	leave, err := rt.enter()
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { rt.KillAll(); close(stopped) }()
	eventually(t, "the gate closes", func() bool {
		late, err := rt.enter()
		if err == nil {
			late()
		}
		return err != nil
	})
	select {
	case <-stopped:
		t.Fatal("the stop did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	leave()
	leave() // Harmless.
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the stop still waits")
	}
}

// A macOS where every program looks as if it were not ours must not look safe.
func TestABlindCensusIsNoticed(t *testing.T) {
	needCensus(t)
	service := taskService(secret(9))
	if usable, found := trySeatbelt(service); !usable || !found {
		t.Fatalf("usable %v, found %v", usable, found)
	}
	old := seatbeltBase
	defer func() { seatbeltBase = old }()
	seatbeltBase += "(allow mach-lookup)\n" // The census then sees no difference.
	if usable, found := trySeatbelt(service); !usable || found {
		t.Fatalf("with an open rule: usable %v, found %v", usable, found)
	}
	seatbeltBase = old

	rt := newTestRuntime(t, 5000)
	if text := rt.CensusProblem(); text != "" {
		t.Fatalf("it works, but the server says %q", text)
	}
	seatbeltProbeMu.Lock()
	censusUsable = false
	seatbeltProbeMu.Unlock()
	defer func() {
		seatbeltProbeMu.Lock()
		censusUsable = true
		seatbeltProbeMu.Unlock()
	}()
	if text := rt.CensusProblem(); !strings.Contains(text, "cannot find programs that detach") {
		t.Fatalf("no warning: %q", text)
	}
	if text, err := RunCommand(rt, rt.Session("s1"), "echo hi", false, 5000, false); err != nil || !strings.Contains(text, "hi") {
		t.Fatalf("commands must still work: %q %v", text, err)
	}
}
