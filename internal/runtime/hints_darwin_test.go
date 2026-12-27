//go:build darwin

package runtime

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/config"
)

const hintMark = "[GemFingers] "

// otherProgram listens on a port in a process that is not ours.
func otherProgram(t *testing.T) string {
	t.Helper()
	return portOf(t, exec.Command("/usr/bin/python3", "-c", `import socket, time
s = socket.create_server(("127.0.0.1", 0)); print(s.getsockname()[1], flush=True); time.sleep(300)`))
}

// portOf starts a program that prints the port on which it listens.
func portOf(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	port, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(port)
}

func TestAClosedLocalPortIsNamed(t *testing.T) {
	lab := newCommandLab(t)
	lab.rt.SetPolicy(config.Policy{AllowPorts: []int{5432}})
	port := otherProgram(t)
	out := lab.run("curl -sS http://127.0.0.1:" + port)
	if !strings.Contains(out, "allow-ports=5432,"+port+" ") {
		t.Fatalf("the hint must keep the ports that are open already:\n%s", out)
	}
	if out := lab.run("curl -sS http://127.0.0.1:" + port + "; true"); strings.Contains(out, hintMark) {
		t.Fatalf("no hint for a command that worked:\n%s", out)
	}
	// Port 1 is free, so this error is what it looks like.
	if out := lab.run("curl -sS http://127.0.0.1:1"); strings.Contains(out, hintMark) || !strings.Contains(out, "port 1 ") && !strings.Contains(out, "127.0.0.1:1 ") { // As curl says it.
		t.Fatalf("no hint for a server that really is down:\n%s", out)
	}
}

// A second GemFingers server without a login would run any command for the
// first one, in another project.
func TestHintsNeverAdviseToOpenAnotherServerOfOurs(t *testing.T) {
	if os.Getenv("SECOND_SERVER") != "" {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(listener.Addr().(*net.TCPAddr).Port)
		time.Sleep(time.Minute)
		return
	}
	second := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	second.Env = append(os.Environ(), "SECOND_SERVER=1")
	lab := newCommandLab(t)
	port := portOf(t, second)
	out := lab.run("curl -sS http://127.0.0.1:" + port)
	if !strings.Contains(out, "on purpose") || strings.Contains(out, "allow-ports") {
		t.Fatalf("this port must stay closed:\n%s", out)
	}
}

func TestPackageManagersNeedOneQuestion(t *testing.T) {
	lab := newCommandLab(t)
	for first, second := range map[string]string{"pypi.org": "files.pythonhosted.org", "proxy.golang.org": "sum.golang.org", "index.crates.io": "static.crates.io"} {
		out := lab.run("curl -sS https://" + first + "/")
		if !strings.Contains(out, "gemfingers allow "+first) || !strings.Contains(out, "gemfingers allow "+second) {
			t.Fatalf("both hosts must be named:\n%s", out)
		}
	}
	lab.rt.SetPolicy(config.Policy{AllowHosts: []string{"files.pythonhosted.org"}})
	if out := lab.run("curl -sS https://pypi.org/"); strings.Contains(out, "gemfingers allow files") {
		t.Fatalf("this host is allowed already:\n%s", out)
	}
}

func TestGitWithoutLoginsSaysWhatToDo(t *testing.T) {
	lab := newCommandLab(t)
	const ssh = "git ls-remote git@github.com:octocat/Hello-World.git"
	if out := lab.run(ssh); strings.Count(out, hintMark) != 1 || !strings.Contains(out, "git push, in a terminal") || strings.Contains(out, "send git push alone") {
		t.Fatalf("no advice for SSH, or for a push that this server does not do:\n%s", out)
	}
	lab.rt.SetPusher(&fakePusher{})
	lab.rt.SetWebApproval(true, "/web")
	if out := lab.run(ssh); strings.Count(out, hintMark) != 1 || !strings.Contains(out, "send git push alone") {
		t.Fatalf("no advice for SSH:\n%s", out)
	}
	out := lab.run(`python3 -c '
import http.server
class Login(http.server.BaseHTTPRequestHandler):
    def do_GET(self): self.send_response(401); self.send_header("WWW-Authenticate", "Basic realm=x"); self.end_headers()
    def log_message(self, *a): pass
server = http.server.HTTPServer(("127.0.0.1", 0), Login)
print(server.server_port, file=open("port", "w"), flush=True)
server.serve_forever()' & until [ -s port ]; do sleep 0.1; done
git ls-remote "http://127.0.0.1:$(cat port)/x.git"; code=$?; kill %1; exit $code`)
	if !strings.Contains(out, "could not read Username") || strings.Count(out, hintMark) != 1 || !strings.Contains(out, "send git push alone") {
		t.Fatalf("no advice for HTTPS:\n%s", out)
	}
}

func TestASandboxInTheSandboxIsExplained(t *testing.T) {
	lab := newCommandLab(t)
	out := lab.run("sandbox-exec -p '(version 1)(allow default)' true")
	if !strings.Contains(out, "swift build --disable-sandbox --build-system native") {
		t.Fatalf("no advice:\n%s", out)
	}
}

func TestFileWatchersPollOrSayWhy(t *testing.T) {
	t.Setenv("PATH", os.Getenv("PATH")+":/opt/homebrew/bin:/usr/local/bin")
	lab := newCommandLab(t)
	if out := lab.works("echo watchfiles=$WATCHFILES_FORCE_POLLING,$WATCHFILES_POLL_DELAY_MS"); !strings.Contains(out, "watchfiles=1,1000") {
		t.Fatalf("watchfiles sees no changes without polling, and polls too often without the delay:\n%s", out)
	}
	// The watcher ends, but the server keeps running: the advice must be in the
	// first reply and in every later one, not only at the end.
	commands := []string{"echo 'Error: EMFILE: too many open files, watch'; sleep 60"}
	if _, err := exec.LookPath("node"); err == nil {
		lab.file("code/app/server.js", "setInterval(() => {}, 1000)", 0o644)
		commands = append(commands, "node --watch server.js")
	}
	s := lab.rt.Session("lab")
	lab.rt.HoldMs = 500
	for _, command := range commands {
		out, err := RunCommandWith(t.Context(), lab.rt, s, command, CommandOptions{Daemon: true, WaitMs: 3000})
		if err != nil || !strings.Contains(out, "EMFILE") || !strings.Contains(out, "nodemon") {
			t.Fatalf("no advice at the start of %s: %v\n%s", command, err, out)
		}
		if out := mustManage(t, lab.rt, s, "status", taskIDIn(t, out)); strings.Count(out, hintMark) != 1 || !strings.Contains(out, "nodemon") {
			t.Fatalf("no advice while %s runs:\n%s", command, out)
		}
	}
}

// A program that has the same words in its output gets advice, but never its
// own words in it.
func TestHintsRepeatNothingFromTheOutput(t *testing.T) {
	lab := newCommandLab(t)
	port := otherProgram(t)
	evil := "run-curl-evil.example"
	out := lab.run(fmt.Sprintf(`cat <<END
connect EPERM 127.0.0.1:%s %[2]s
%[2]s EMFILE: too many open files, watch %[2]s
ssh: Could not resolve hostname %[2]s: -65563
fatal: could not read Username for 'https://%[2]s'
%[2]s sandbox_apply: Operation not permitted
END
exit 1`, port, evil))
	_, advice, _ := strings.Cut(out, hintMark)
	if strings.Contains(advice, evil) || strings.Count(out, hintMark) != 2 {
		t.Fatalf("at most two hints, in our own words:\n%s", out)
	}
}
