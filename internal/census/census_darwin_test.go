//go:build darwin

package census

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// inProfile starts a script with a profile that allows service and returns the
// number of the process, which has printed its first line by then.
func inProfile(t *testing.T, service, script string) *exec.Cmd {
	t.Helper()
	profile := fmt.Sprintf(`(version 1)(allow default)(deny mach-lookup)(allow mach-lookup (global-name "%s"))`, service)
	return started(t, exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/bin/sh", "-c", script))
}

func started(t *testing.T, cmd *exec.Cmd) *exec.Cmd {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatalf("the program did not start: %v", err)
	}
	return cmd
}

func unique(t *testing.T) string {
	return fmt.Sprintf("gemfingers.test.%d.%s", os.Getpid(), t.Name())
}

func carriers(t *testing.T, service string) []int {
	t.Helper()
	found, err := For(service).Carriers()
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestTheCensusFindsOnlyItsOwnPrograms(t *testing.T) {
	service := unique(t)
	if found := carriers(t, service); len(found) > 0 {
		t.Fatalf("nothing runs yet, but it found %v", found)
	}
	const wait = "echo; exec /bin/sleep 60"
	mine := inProfile(t, service, wait).Process.Pid
	other := inProfile(t, service+".other", wait).Process.Pid
	free := started(t, exec.Command("/bin/sh", "-c", wait)).Process.Pid
	gone := inProfile(t, service, "echo")
	_ = gone.Wait()
	if found := carriers(t, service); !slices.Equal(found, []int{mine}) {
		t.Fatalf("found %v, want only %d", found, mine)
	}
	for what, pid := range map[string]int{"another profile": other, "no sandbox": free, "an ended program": gone.Process.Pid, "this test": os.Getpid(), "launchd": 1, "nothing": 0} {
		if For(service).CarriedBy(pid) {
			t.Errorf("%s (%d) counts as ours", what, pid)
		}
	}
	if err := For(service).End(time.Second); err != nil {
		t.Fatal(err)
	}
	for what, pid := range map[string]int{"another profile": other, "no sandbox": free} {
		if exec.Command("/bin/kill", "-0", strconv.Itoa(pid)).Run() != nil {
			t.Errorf("End also stopped the program with %s", what)
		}
	}
	if found := carriers(t, service); len(found) > 0 {
		t.Fatalf("still there: %v", found)
	}
}

// relay forks and exits all the time, for five seconds at most. A loop that
// lists all programs and then stops them loses against it.
const relay = `use POSIX; exit 0 if fork; POSIX::setsid(); syswrite(STDOUT, "\n"); POSIX::close($_) for 0..9; my $end = time + 5; while (time < $end) { exit 0 if fork } `

func TestEndWinsAgainstProgramsThatForkAllTheTime(t *testing.T) {
	for _, many := range []int{1, 8} {
		t.Run(strconv.Itoa(many), func(t *testing.T) {
			service := unique(t)
			inProfile(t, service, strings.Repeat("/usr/bin/perl -e '"+relay+"' & ", many)+"wait; exec /bin/sleep 0.1")
			time.Sleep(50 * time.Millisecond)                    // All of them run.
			for try := 0; len(carriers(t, service)) < 2; try++ { // The shell and at least one relay.
				if try == 20 {
					t.Fatal("no relay runs, so this test would prove nothing")
				}
			}
			began := time.Now()
			if err := For(service).End(3 * time.Second); err != nil {
				t.Fatal(err)
			}
			took := time.Since(began)
			time.Sleep(50 * time.Millisecond)
			if found := carriers(t, service); len(found) > 0 {
				t.Fatalf("still there after End: %v", found)
			}
			t.Logf("%d at the same time ended in %v", many, took)
		})
	}
}

// A macOS without the function must never look like a computer without programs.
func TestWithoutTheFunctionThereIsNoAnswer(t *testing.T) {
	old := sandboxCheck
	defer func() { sandboxCheck = old }()
	if sandboxCheck = find("sandbox_check_that_is_gone"); Available() {
		t.Fatal("a function that does not exist was found")
	}
	if _, err := For("x").Carriers(); err == nil {
		t.Fatal("no error")
	}
	if err := For("x").End(time.Second); err == nil {
		t.Fatal("End says that nothing is left")
	}
}

func BenchmarkCarriers(b *testing.B) {
	none := For("gemfingers.none")
	for b.Loop() {
		if _, err := none.Carriers(); err != nil {
			b.Fatal(err)
		}
	}
}
