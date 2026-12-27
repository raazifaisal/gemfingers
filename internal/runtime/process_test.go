//go:build darwin || linux

package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gemfingers/internal/census"
)

// TestHelperServer is not a test. It is the server that
// TestHardKillStopsCommands kills.
func TestHelperServer(t *testing.T) {
	dir := os.Getenv("GEMFINGERS_TEST_SERVER")
	if dir == "" {
		t.Skip("helper for TestHardKillStopsCommands")
	}
	rt := New(1000, dir)
	s := rt.Session("s1")
	mustRun(t, rt, s, "echo $$ > plain; sleep 60; :")
	mustRun(t, rt, s, "sleep 60 > /dev/null 2>&1 & echo $! > left")
	mustRun(t, rt, s, `/usr/bin/python3 -c 'import subprocess; p = subprocess.Popen(["/bin/sleep", "60"], start_new_session=True); open("own", "w").write(str(p.pid)); p.wait()'`)
	time.Sleep(time.Minute)
}

func TestHardKillStopsCommands(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	server := exec.Command(os.Args[0], "-test.run=^TestHelperServer$")
	server.Env = append(os.Environ(), "GEMFINGERS_TEST_SERVER="+rt.Workspace, "TMPDIR="+t.TempDir())
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	pids := map[string]int{"plain": 0, "left": 0, "own": 0}
	for name := range pids {
		pids[name] = pidIn(t, rt, name)
	}
	time.Sleep(700 * time.Millisecond) // the server looks at its processes
	_ = server.Process.Kill()
	_ = server.Wait()
	for name, pid := range pids {
		eventually(t, name+" ends after the server was killed", func() bool { return !alive(pid) })
	}
}

func TestGuardianThatWasStoppedIsReplaced(t *testing.T) {
	var g guardian
	g.set("999999991")
	first := g.in
	_ = exec.Command("pkill", "-KILL", "-P", fmt.Sprint(os.Getpid()), "-f", "while read -r line").Run()
	time.Sleep(100 * time.Millisecond)
	g.set("999999992")
	if g.in == nil || g.in == first {
		t.Fatal("no new guardian")
	}
	g.set("")
	g.close()
}

func TestNoCommandStartsWhileTheServerStops(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	rt.KillAll()
	if _, err := RunCommand(rt, rt.Session("s1"), "touch ran", false, 500, false); err == nil {
		t.Fatal("a command started after KillAll")
	}
}

// A command that is just starting when the server stops must not survive.
func TestStopFindsCommandsThatAreStarting(t *testing.T) {
	const command = "sleep 7531.5"
	running := func() (pids []int) {
		table, err := listProcs()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range table {
			if !p.zombie && strings.HasSuffix(commandLine(p.pid), command) {
				pids = append(pids, p.pid)
			}
		}
		return pids
	}
	for round := range 30 {
		rt := newTestRuntime(t, 1000)
		s := rt.Session("s1")
		var calls sync.WaitGroup
		for range 4 {
			calls.Go(func() { _, _ = RunCommand(rt, s, command, true, 500, false) })
		}
		time.Sleep(time.Duration(round) * time.Millisecond / 2)
		rt.KillAll()
		calls.Wait()
		if left := running(); len(left) > 0 {
			for _, pid := range left {
				killPid(pid)
			}
			t.Fatalf("round %d: %d commands still run", round, len(left))
		}
	}
}

func TestHooksRunBeforeTheServerStops(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	ended := make(chan string, 1)
	rt.SetChangeHooks(ChangeHooks{After: func(_, command string) string {
		time.Sleep(100 * time.Millisecond)
		ended <- command
		return ""
	}})
	mustRun(t, rt, rt.Session("s1"), "sleep 60; :")
	rt.KillAll()
	select {
	case <-ended:
	default:
		t.Fatal("KillAll returned before the hook had run")
	}
}

func TestCommandsWorkWithoutAProcessList(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	rt.procs.list = func() ([]proc, error) { return nil, errors.New("denied") }
	s := rt.Session("s1")
	if text := mustRun(t, rt, s, "echo hi"); !strings.Contains(text, "hi") || !strings.Contains(text, "Could not check") {
		t.Fatalf("result: %s", text)
	}
	id := taskIDIn(t, mustRun(t, rt, s, "echo $$ > pid; sleep 60; :"))
	mustManage(t, rt, s, "kill", id)
	eventually(t, "the command ends", func() bool { return !alive(pidIn(t, rt, "pid")) })
	eventually(t, "nothing is followed any more", func() bool {
		rt.procs.mu.Lock()
		defer rt.procs.mu.Unlock()
		return len(rt.procs.families) == 0
	})
}

func TestClaimsEndWithTheConnection(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	path := filepath.Join(rt.Workspace, "shared.txt")
	first, second := rt.Session("s1"), rt.Session("s2")
	if err := rt.EnsureClaim(first, path); err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	for range 2 {
		rt.ReleaseOnClose("s1", func() error { <-closed; return nil })
	}
	if err := rt.EnsureClaim(second, path); err == nil {
		t.Fatal("the claim ended too early")
	}
	close(closed)
	eventually(t, "claim ends", func() bool { return rt.EnsureClaim(second, path) == nil })
	// A script of the closed session can still write, but it leaves no lock.
	other := filepath.Join(rt.Workspace, "other.txt")
	if err := rt.EnsureClaim(first, other); err != nil {
		t.Fatal(err)
	}
	if err := rt.EnsureClaim(second, other); err != nil {
		t.Fatal(err)
	}
}

func TestLocalStateEndsWithItsSession(t *testing.T) {
	rt := newTestRuntime(t, 1000)
	if _, err := rt.MemorySet("s1", "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	s := rt.Session("s1")
	running := taskIDIn(t, mustRun(t, rt, s, "sleep 60"))
	rt.mu.Lock()
	s.lastSeen = time.Now().Add(-3 * time.Hour)
	rt.mu.Unlock()
	rt.Session("s2")
	if !KillByID(rt, running) {
		t.Fatal("the web console lost a running command of a dropped session")
	}
	eventually(t, "state is dropped", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		return rt.clients["session:s1"] == nil
	})
}

func TestOutputLogMatchesPlainBuffer(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		task := &Task{rt: New(0, ""), full: new(outStore).open()}
		log := &task.output
		var plain []byte
		for range rng.IntN(60) {
			part := bytes.Repeat([]byte{byte('a' + rng.IntN(26))}, rng.IntN(3)*rng.IntN(20_000)+rng.IntN(50))
			for range rng.IntN(1 + len(part)/20) {
				part[rng.IntN(len(part))] = '\n'
			}
			_, _ = task.Write(part)
			plain = append(plain, part...)
		}
		n := rng.IntN(ringBytes + 100)
		want := plain[max(0, len(plain)-min(n, ringBytes)):]
		if got := log.last(n); !bytes.Equal(got, want) {
			t.Fatalf("last(%d) of %d bytes differs", n, len(plain))
		}
		got, cut := task.outputText()
		if want, wantCut := task.formatOutput(plain); got != want || cut != wantCut {
			t.Fatalf("text of %d bytes differs", len(plain))
		}
	}
}

func TestLongOutputIsCutAtLineEnds(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	text := mustRunFor(t, rt, "seq 100001 150000", CommandOptions{WaitMs: 5000})
	_, text, _ = strings.Cut(text, "\n\n")
	shown, missing, bytesMissing, next := 0, 0, 0, 100001
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "<") {
			if _, err := fmt.Sscanf(line, "<%d lines (%d bytes) cut here.", &missing, &bytesMissing); err != nil || !strings.Contains(line, `manage_task Action "output", TaskId "s1/task-1"`) {
				t.Fatalf("the cut must say what is missing and how to get it: %q", line)
			}
			next += missing
			continue
		}
		if line != fmt.Sprintf("%d\n", next) {
			t.Fatalf("expected line %d, got %q", next, line)
		}
		shown, next = shown+1, next+1
	}
	if next != 150001 || bytesMissing != missing*7 || shown*7 < 7000 {
		t.Fatalf("%d lines shown, %d lines and %d bytes missing, last line %d", shown, missing, bytesMissing, next-1)
	}
}

// One long line, such as minified JSON, keeps its start and its end.
func TestALongLineIsCutInside(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	text := mustRunFor(t, rt, "echo first; printf '{'; head -c 100000 /dev/zero | tr '\\0' x; echo '}'", CommandOptions{WaitMs: 5000})
	for _, want := range []string{"first\n{xxx", "xxx...\n<9", " bytes of one line cut here.", ">\n...xxx", "xxx}\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("no %q in %.80q ... %.200q", want, text, text[len(text)/2-100:])
		}
	}
	if len(text) < 2*edgeBytes || len(text) > 2*edgeBytes+300 {
		t.Fatalf("%d bytes", len(text))
	}
}

func TestARunningCommandShowsWholeLines(t *testing.T) {
	task := &Task{rt: New(0, ""), full: new(outStore).open()}
	for i := range 1000 {
		_, _ = task.Write(fmt.Appendf(nil, "line %d\n", i))
	}
	mark, rest, _ := strings.Cut(task.tail(1000, 0), "\n")
	if mark != "<earlier output is not shown>" || !strings.HasPrefix(rest, "line ") || !strings.HasSuffix(rest, "line 999\n") {
		t.Fatalf("%q then %.40q", mark, rest)
	}
	if got := task.tail(1000, task.output.total-9); got != "line 999\n" {
		t.Fatalf("only the new output: %q", got)
	}
}

func TestFinishedTasksKeepLittleMemory(t *testing.T) {
	rt := newTestRuntime(t, 10_000)
	s := rt.Session("s1", owner)
	heap := func() uint64 {
		var m stdruntime.MemStats
		stdruntime.GC()
		stdruntime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	const tasks = 5
	before := heap()
	for range tasks {
		id := taskIDIn(t, mustRun(t, rt, s, "sleep 0.6; head -c 1500000 /dev/zero | tr '\\0' x; echo end"))
		if text := mustManage(t, rt, s, "status", id); !strings.Contains(text, "bytes of one line cut here") || !strings.HasSuffix(text, "end\n") {
			t.Fatalf("status: %.200s", text)
		}
	}
	if grown := int64(heap()) - int64(before); grown > tasks*1_500_000+1<<20 {
		t.Fatalf("%d finished tasks with 1.5 MB output each keep %d KB", tasks, grown/1024)
	}
	rt.EndClient(owner)
	if grown := int64(heap()) - int64(before); grown > 1<<20 {
		t.Fatalf("%d tasks of a client that has gone keep %d KB", tasks, grown/1024)
	}
	stdruntime.KeepAlive(rt)
}

func TestAuditLogHasNoSecrets(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := newTestRuntime(t, 1000)
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	rt.SetAuditLog(log)
	pem := "-----BEGIN RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEsecretsecret\n", 200) + "-----END RSA PRIVATE KEY-----"
	content := "DB_PASSWORD=hunter2\nDATABASE_URL=postgres://u:hunter2@h/db\n" + pem + "\nafter=ok"
	args, _ := json.Marshal(map[string]string{"Path": "/w/.env", "Content": content})
	rt.Record("s1", "write_file", string(args), content, false)
	rt.Record("s1", "write_file", fmt.Sprint(map[string]any{"Content": content, "Path": "/w/.env"}), "ok", false)
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	shown := fmt.Sprint(rt.Activity())
	for _, secret := range []string{"hunter2", "MIIEsecret"} {
		if strings.Contains(string(raw), secret) || strings.Contains(shown, secret) {
			t.Fatalf("%s is in the log or on the page:\n%s", secret, raw)
		}
	}
	if !strings.Contains(string(raw), "/w/.env") || !strings.Contains(string(raw), "after=ok") || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("the rest must stay, one line for each call:\n%s", raw)
	}
	if _, err := rt.PlanSet("use API_KEY=hunter2", nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprint(rt.ActivePlans()); strings.Contains(text, "hunter2") {
		t.Fatalf("plan on the page: %s", text)
	}
	mustRun(t, rt, rt.Session("s1"), "API_KEY=hunter2 sleep 60")
	if text := fmt.Sprint(rt.RunningTasks()); strings.Contains(text, "hunter2") || !strings.Contains(text, "sleep 60") {
		t.Fatalf("task on the page: %s", text)
	}
}

func BenchmarkTaskWrite(b *testing.B) {
	task := &Task{}
	_, _ = task.Write(make([]byte, 2_000_000))
	line := []byte("log line 123\n")
	b.ReportAllocs()
	for b.Loop() {
		_, _ = task.Write(line)
	}
}

func BenchmarkProcessLook(b *testing.B) {
	w := newProcWatch()
	w.families = []*family{{mark: "none", group: os.Getpid(), task: census.For("none")}}
	w.run = census.For("none")
	b.ReportAllocs()
	for b.Loop() {
		if err := w.look(); err != nil {
			b.Fatal(err)
		}
	}
}
