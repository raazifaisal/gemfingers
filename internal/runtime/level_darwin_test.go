package runtime

import (
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gemfingers/internal/census"
	"gemfingers/internal/config"
)

// tree is every name in the project with its mode and content.
func (l *commandLab) tree() string {
	l.t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(l.ws, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprint(&out, strings.TrimPrefix(path, l.ws), " ", info.Mode(), " ")
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&out, "%q", data)
		}
		out.WriteByte('\n')
		return nil
	})
	if err != nil {
		l.t.Fatal(err)
	}
	return out.String()
}

func (l *commandLab) level(level Level, d time.Duration) {
	l.t.Helper()
	if err := l.rt.SetLevel(level, d); err != nil {
		l.t.Fatal(err)
	}
}

// start runs a command that stays, and returns its task id.
func (l *commandLab) stays(command string, opt CommandOptions) string {
	l.t.Helper()
	opt.WaitMs = 500
	text, err := RunCommandWith(l.t.Context(), l.rt, l.rt.Session("lab"), command, opt)
	if err != nil {
		l.t.Fatal(err)
	}
	return taskIDIn(l.t, text)
}

func TestACommandInLookCannotChangeTheProject(t *testing.T) {
	lab := newCommandLab(t)
	lab.file("code/app/keep.txt", "keep\n", 0o644)
	lab.file("code/app/sub/deep.txt", "deep\n", 0o644)
	// A hard link from the time of Build is another name for the same file, and the
	// sandbox knows only names.
	lab.works(`ln keep.txt "$TMPDIR/link" && ln sub/deep.txt "$HOME/link" && ln keep.txt "$GOCACHE/link" && printf '%s\n' "$TMPDIR/link" "$HOME/link" "$GOCACHE/link" > links`)
	before := lab.tree()
	lab.level(Look, 0)
	out := lab.works(`cat keep.txt links
echo x > new; echo x >> keep.txt; echo x >| sub/deep.txt; : > keep.txt
rm -f keep.txt; rm -rf sub; mv keep.txt moved; mv sub "$TMPDIR/sub"; mkdir folder; mkfifo pipe
touch keep.txt; chmod 777 keep.txt; xattr -w a b keep.txt; ln keep.txt second; ln -s keep.txt third
ln keep.txt "$TMPDIR/hard" && echo x >> "$TMPDIR/hard"
ln -s "$PWD/keep.txt" "$TMPDIR/soft" && echo x >> "$TMPDIR/soft"
while read -r link; do echo x >> "$link"; done < links
git init -q .
/usr/bin/python3 -c "import os; os.truncate('keep.txt', 0)"
echo private > "$TMPDIR/a" && cat "$TMPDIR/a" && echo h > "$HOME/a" && echo c > "$GOCACHE/a" && echo "end"`)
	if after := lab.tree(); after != before {
		t.Fatalf("a command in look changed the project\nbefore:\n%s\nafter:\n%s\n%s", before, after, out)
	}
	for _, want := range []string{"keep\n", "private\nend"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing, so reading or the private folders do not work: %s", want, out)
		}
	}
	lab.level(Build, 0)
	lab.works("echo x > new && cat \"$TMPDIR/link\"")
}

func TestACommandInLookReachesNoNetwork(t *testing.T) {
	lab := newCommandLab(t)
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	socketPath := filepath.Join(lab.ws, "s")
	t.Chdir(lab.ws) // The name of a socket has at most 104 bytes.
	socket, err := net.Listen("unix", "s")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	port := server.Addr().(*net.TCPAddr).Port
	lab.rt.SetPolicy(config.Policy{Network: config.NetworkOpen, AllowPorts: []int{port}, AllowHosts: []string{"example.com"}, AllowSSH: true})
	try := fmt.Sprintf(`/usr/bin/python3 - <<'END'
import socket
def go(name, family, address):
    s = socket.socket(family)
    s.settimeout(3)
    try:
        s.connect(address)
        print(name, "open")
    except OSError as e:
        print(name, "closed")
go("port", socket.AF_INET, ("127.0.0.1", %d))
go("socket", socket.AF_UNIX, "s")
END
echo "proxy=$HTTPS_PROXY$https_proxy"`, port)
	if out := lab.works(try); !strings.Contains(out, "port open\nsocket open") {
		t.Fatalf("the test itself does not work, %s: %s", socketPath, out)
	}
	lab.level(Look, 0)
	if out := lab.works(try); !strings.Contains(out, "port closed\nsocket closed\nproxy=\n") {
		t.Errorf("look has a network: %s", out)
	}
	_, box, err := lab.rt.sandboxCommand(shellCommand("true"), lab.ws, "m", rights{level: Look})
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{`(remote tcp "*:*")`, "com.apple.trustd.agent", "mDNSResponder"} {
		if strings.Contains(seatbeltProfile(*box), rule) {
			t.Errorf("the profile of look has %s", rule)
		}
	}
}

func TestAStepDownStopsTheCommandsWithMoreRights(t *testing.T) {
	lab := newCommandLab(t)
	beat := `while :; do echo x >> %s; sleep 0.02; done`
	loop := lab.stays(fmt.Sprintf(beat, "beat1"), CommandOptions{Daemon: true})
	left := lab.stays("nohup /bin/sh -c '"+fmt.Sprintf(beat, "beat2")+"' >/dev/null 2>&1 &", CommandOptions{})
	shell := lab.stays("/bin/sh", CommandOptions{NeedsInput: true})
	if stops := lab.rt.StoppedBy(Look); len(stops) != 3 {
		t.Fatalf("the console says that %v would stop", stops)
	}
	if stops := lab.rt.StoppedBy(Build); len(stops) != 0 {
		t.Errorf("build stops %v", stops)
	}
	lab.level(Look, 0)
	before := lab.tree()
	if !strings.Contains(before, "beat1") || !strings.Contains(before, "beat2") {
		t.Fatalf("the commands did not write: %s", before)
	}
	input := "echo x > typed\n"
	if text, err := ManageTask(lab.rt, lab.rt.Session("lab"), "send_input", shell, &input); err == nil {
		t.Errorf("a command from build took input: %s", text)
	}
	time.Sleep(200 * time.Millisecond)
	if after := lab.tree(); after != before {
		t.Fatalf("%s, %s, or %s wrote after the step down", loop, left, shell)
	}

	// A command of Look has nothing that a step down could take away.
	stays := lab.stays("sleep 30", CommandOptions{Daemon: true})
	lab.level(Build, 0)
	lab.level(Look, 0)
	if running := lab.rt.RunningTasks(); len(running) != 1 || running[0].ID != stays {
		t.Errorf("%v runs, want only %s", running, stays)
	}
}

// The kill can fail, and then a program from Build still reads its input.
func TestInputNeedsTheRightsOfItsCommand(t *testing.T) {
	lab := newCommandLab(t)
	shell := lab.stays("/bin/sh", CommandOptions{NeedsInput: true})
	lab.rt.mu.Lock()
	lab.rt.levels.owner = Look // Only the level, without the stop.
	lab.rt.mu.Unlock()
	input := "echo x > typed\n"
	if _, err := ManageTask(lab.rt, lab.rt.Session("lab"), "send_input", shell, &input); err == nil || !strings.Contains(err.Error(), "level") {
		t.Errorf("got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if strings.Contains(lab.tree(), "typed") {
		t.Error("the input was used")
	}
}

// The step down stops the commands in the list. One that gets into the list in
// this moment must not be missed.
func TestAStepDownStopsACommandThatIsJustStarting(t *testing.T) {
	lab := newCommandLab(t)
	lab.stays("sleep 30", CommandOptions{Daemon: true}) // To stop it takes a moment.
	may, begun, err := lab.rt.beginChange("run_command")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "30")
	setSysProcAttr(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	defer func() { _ = cmd.Process.Kill() }()
	var down atomic.Bool
	lab.rt.OnLevel(func() { down.Store(true) })
	procs := lab.rt.procs
	procs.mu.Lock()
	list := procs.list
	procs.list = func() ([]proc, error) {
		if down.Swap(false) {
			go func() {
				procs.add(&family{mark: "starting", group: cmd.Process.Pid, rights: may}, census.Name{})
				begun()
			}()
		}
		return list()
	}
	procs.mu.Unlock()
	lab.level(Look, 0)
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Error("a command with the rights of build runs on in look")
	}
}

// The step down waits only for some time, for a slow file change or for a start on a
// busy Mac. A command that comes into the list after that must not go on.
func TestACommandThatStartsAfterTheWaitOfTheStepDownEnds(t *testing.T) {
	lab := newCommandLab(t)
	changeWait = 100 * time.Millisecond
	defer func() { changeWait = 20 * time.Second }()
	starting, goOn, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	slow := &Check{
		Label: "slow", Report: io.Discard, Limit: 30 * time.Second, Abort: func() {}, Result: func(End) string { return "ended" },
		Begin: func(string) error { close(starting); <-goOn; return nil },
	}
	go func() {
		defer close(answered)
		_, _ = RunCommandWith(t.Context(), lab.rt, lab.rt.Session("lab"), "while :; do echo x >> beat; sleep 0.02; done", CommandOptions{Check: slow})
	}()
	<-starting
	if err := lab.rt.SetLevel(Look, 0); err == nil {
		t.Error("the step down did not say that something is not finished")
	}
	close(goOn)
	<-answered
	if running := lab.rt.RunningTasks(); len(running) > 0 {
		t.Errorf("in look, %v still runs with the rights of build", running)
	}
	before := lab.tree()
	time.Sleep(200 * time.Millisecond)
	if after := lab.tree(); after != before {
		t.Errorf("in look, a command changes the project\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNothingIsWrittenAfterTheMomentOfTheStepDown(t *testing.T) {
	lab := newCommandLab(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				name := fmt.Sprintf("f%d-%d", i, n)
				_, _ = RunCommand(lab.rt, lab.rt.Session("lab"), fmt.Sprintf("echo x > %s; (sleep 0.2; echo x > %s-late) & sleep 0.1", name, name), false, 1000, false)
			}
		})
	}
	for _, wait := range []time.Duration{120, 35, 210} {
		time.Sleep(wait * time.Millisecond)
		lab.level(Look, 0)
		before := lab.tree()
		time.Sleep(350 * time.Millisecond)
		if after := lab.tree(); after != before {
			t.Errorf("files changed after SetLevel returned\nbefore:\n%s\nafter:\n%s", before, after)
		}
		lab.level(Build, 0)
	}
	close(stop)
	wg.Wait()
}

// A command keeps the lower level of the two moments: when somebody could have
// asked the owner about it, and when it starts.
func TestALevelThatChangesWhileACommandStartsGivesNoMoreRights(t *testing.T) {
	for _, step := range [][2]Level{{Look, Build}, {Build, Look}} {
		lab := newCommandLab(t)
		lab.file("code/app/sub/a.txt", "a", 0o644)
		lab.rt.SetWebApproval(true, "/web")
		lab.level(step[0], 0)
		lab.rt.SetChangeHooks(ChangeHooks{Before: func(_, _ string) error { return lab.rt.SetLevel(step[1], 0) }})
		text, err := RunCommand(lab.rt, lab.rt.Session("lab"), "cp -R sub ../../x; cp -R sub copy; rm -r sub", false, 5000, false)
		if tree := lab.tree(); step[0] == Look && !strings.Contains(tree, "sub/a.txt") || strings.Contains(tree, "copy") {
			t.Errorf("from %s to %s: %s %v\n%s", step[0], step[1], text, err, tree)
		}
	}
}

func TestTheEndOfTheTimeStopsCommands(t *testing.T) {
	lab := newCommandLab(t)
	lab.stays(`while :; do echo x >> beat; sleep 0.02; done`, CommandOptions{Daemon: true})
	lab.level(Build, 300*time.Millisecond)
	eventually(t, "the command has ended", func() bool { return len(lab.rt.RunningTasks()) == 0 })
	lab.rt.levels.settling.Lock() // It leaves the list a moment before it is killed.
	lab.rt.levels.settling.Unlock()
	if lab.rt.Effective() != Look {
		t.Error("the level is not look")
	}
	before := lab.tree()
	time.Sleep(100 * time.Millisecond)
	if lab.tree() != before {
		t.Error("the command still writes")
	}
}
