//go:build darwin

package runtime

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"gemfingers/internal/config"
)

// commandLab runs real commands for a made-up owner with a made-up home.
type commandLab struct {
	t        *testing.T
	rt       *Runtime
	home, ws string
}

func newCommandLab(t *testing.T) *commandLab {
	t.Helper()
	if !sandboxAvailable() {
		t.Skip("sandbox-exec unavailable (possibly nested sandbox)")
	}
	home := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("GEMFINGERS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")
	lab := &commandLab{t: t, home: home, ws: filepath.Join(home, "code", "app")}
	if err := os.MkdirAll(lab.ws, 0o755); err != nil {
		t.Fatal(err)
	}
	lab.start()
	return lab
}

func (l *commandLab) start() {
	l.rt = New(30_000, l.ws)
	rt := l.rt
	l.t.Cleanup(func() { rt.KillAll() })
}

// file writes a file in the home folder and returns its path.
func (l *commandLab) file(rel, content string, mode os.FileMode) string {
	l.t.Helper()
	path := filepath.Join(l.home, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		l.t.Fatal(err)
	}
	return path
}

func (l *commandLab) run(command string) string {
	l.t.Helper()
	out, err := RunCommand(l.rt, l.rt.Session("lab"), command, false, 30_000, false)
	if err != nil {
		l.t.Fatal(err)
	}
	return out
}

// works fails the test unless command ends with code 0.
func (l *commandLab) works(command string) string {
	l.t.Helper()
	out := l.run(command)
	if !strings.HasPrefix(out, "Command exited with code 0.") {
		l.t.Fatalf("%s\n%s", command, out)
	}
	return out
}

func (l *commandLab) refused(command string) {
	l.t.Helper()
	if out := l.run(command); strings.HasPrefix(out, "Command exited with code 0.") {
		l.t.Fatalf("this must fail: %s\n%s", command, out)
	}
}

// python runs a script inside the sandbox.
func (l *commandLab) python(script string, args ...string) string {
	l.t.Helper()
	if exec.Command("/usr/bin/python3", "-c", "pass").Run() != nil {
		l.t.Skip("python3 unavailable")
	}
	if err := os.WriteFile(filepath.Join(l.ws, "probe.py"), []byte(script), 0o600); err != nil {
		l.t.Fatal(err)
	}
	return l.works("/usr/bin/python3 probe.py " + strings.Join(args, " "))
}

func TestCommandsCannotReadTheHomeFolder(t *testing.T) {
	lab := newCommandLab(t)
	secret := lab.file("Library/Application Support/tool/auth.json", "TOP_SECRET\n", 0o600)
	lab.file(".cargo/credentials.toml", "TOP_SECRET\n", 0o600)
	lab.file(".cargo/bin/rusttool", "#!/bin/sh\necho rusttool runs\n", 0o755)
	lab.file(".nvm/versions/node/v1/bin/nodetool", "#!/bin/sh\ncat \"${0%/bin/nodetool}/lib/data\"\n", 0o755)
	lab.file(".nvm/versions/node/v1/lib/data", "nodetool runs\n", 0o644)
	t.Setenv("PATH", strings.Join([]string{lab.home + "/.nvm/versions/node/v1/bin", lab.home + "/.cargo/bin", "/usr/bin", "/bin"}, ":"))
	// Another program's file in the shared temporary folder.
	other := filepath.Join(Canonical(t.TempDir()), "other")
	if err := os.WriteFile(other, []byte("TOP_SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := lab.run(strings.Join([]string{
		"cat " + shellQuoteForTest(secret),
		"cat " + shellQuoteForTest(strings.Replace(secret, "auth", "AUTH", 1)),
		"ln -s " + shellQuoteForTest(lab.home) + " link; cat link/Library/*/tool/auth.json link/.cargo/credentials.toml",
		"ln " + shellQuoteForTest(secret) + " hard; cat hard",
		"cp -c " + shellQuoteForTest(secret) + " clone; cat clone",
		"cat " + shellQuoteForTest(other),
		"ls " + shellQuoteForTest(lab.home),
		"/usr/bin/tar cf - " + shellQuoteForTest(lab.home) + " | strings | grep SECRET",
	}, "; ") + " 2>&1")
	if strings.Contains(out, "SECRET") || strings.Contains(out, "Library\n") {
		t.Fatalf("a command read the home folder:\n%s", out)
	}
	if out := lab.works("nodetool && rusttool && echo data > file && cat file"); !strings.Contains(out, "nodetool runs\nrusttool runs\ndata") {
		t.Fatalf("toolchains in the home folder must work:\n%s", out)
	}

	lab.file(".zsh_history", "TOP_SECRET\n", 0o600)
	lab.file(".aws/credentials", "TOP_SECRET\n", 0o600)
	lab.file("notes.txt", "a note\n", 0o600)
	lab.rt.SetPolicy(config.Policy{ShowHome: true})
	lab.works("cat ~+/../../notes.txt")
	if out := lab.run("cat ../../.zsh_history ../../.aws/credentials"); strings.Contains(out, "SECRET") {
		t.Fatalf("credentials stay closed when the home folder is shown:\n%s", out)
	}
}

func TestCommandsGetOnlyAllowedVariables(t *testing.T) {
	lab := newCommandLab(t)
	t.Setenv("DATABASE_URL", "TOP_SECRET")
	t.Setenv("SUPABASE_KEY", "TOP_SECRET")
	t.Setenv("BUILD_LABEL", "blue")
	t.Setenv("LC_TIME", "C")
	out := lab.works("env")
	if strings.Contains(out, "TOP_SECRET") || strings.Contains(out, "BUILD_LABEL") {
		t.Fatalf("a command got a variable that is not on the list:\n%s", out)
	}
	if !strings.Contains(out, "LC_TIME=C") || !strings.Contains(out, "PATH=") {
		t.Fatalf("ordinary variables are missing:\n%s", out)
	}
	lab.rt.SetPolicy(config.Policy{PassEnv: []string{"BUILD_LABEL"}})
	if out := lab.works("env"); !strings.Contains(out, "BUILD_LABEL=blue") {
		t.Fatalf("passEnv did not pass the variable:\n%s", out)
	}

	// The system can show the environment of a running program. This test is the server here.
	server := exec.Command(os.Args[0], "-test.run", "^TestHelperSleep$")
	server.Env = append(os.Environ(), "GEMFINGERS_TEST_SLEEP=1")
	stdin, err := server.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = server.Wait() }()
	out = lab.python(`
import ctypes, sys
libc = ctypes.CDLL(None, use_errno=True)
mib = (ctypes.c_int * 3)(1, 49, int(sys.argv[1]))
buf = ctypes.create_string_buffer(1 << 20)
size = ctypes.c_size_t(len(buf))
print("result", libc.sysctl(mib, 3, buf, ctypes.byref(size), None, 0), b"TOP_SECRET" in buf.raw)
`, fmt.Sprint(server.Process.Pid))
	if !strings.Contains(out, "result -1 False") {
		t.Fatalf("a command read the environment of another program:\n%s", out)
	}
}

func TestHelperSleep(t *testing.T) {
	if os.Getenv("GEMFINGERS_TEST_SLEEP") == "1" {
		_, _ = os.Stdin.Read(make([]byte, 1))
	}
}

const portProbe = `
import errno, socket, sys
def attempt(family, kind, address, port):
    with socket.socket(family, kind) as s:
        s.settimeout(2)
        try:
            if kind == socket.SOCK_STREAM: s.connect((address, port))
            else: s.sendto(b"x", (address, port))
            return "OPEN"
        except OSError as e:
            return errno.errorcode.get(e.errno, str(e))
v4 = ["127.0.0.1", "127.1", "0.0.0.0", "localhost"] + sys.argv[3:]
v6 = ["::1", "::", "::ffff:127.0.0.1", "::ffff:0.0.0.0"] + ["::ffff:" + a for a in sys.argv[3:]]
for kind, port in ((socket.SOCK_STREAM, int(sys.argv[1])), (socket.SOCK_DGRAM, int(sys.argv[2]))):
    for family, addresses in ((socket.AF_INET, v4), (socket.AF_INET6, v6)):
        for address in addresses:
            print(kind.name, address, attempt(family, kind, address, port))
for kind, port in ((socket.SOCK_STREAM, int(sys.argv[1])), (socket.SOCK_DGRAM, int(sys.argv[2]))):
    for family, address in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET, ""), (socket.AF_INET6, "::1"), (socket.AF_INET6, "::")):
        with socket.socket(family, kind) as s:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
            try: s.bind((address, port)); print("BOUND", kind.name, address)
            except OSError as e: print("bind", kind.name, address, errno.errorcode[e.errno])
`

func TestCommandsCannotUsePortsOfOtherPrograms(t *testing.T) {
	lab := newCommandLab(t)
	var visits atomic.Int32
	tcpPort, udpPort := listenOnLoopback(t, &visits)
	args := []string{fmt.Sprint(tcpPort), fmt.Sprint(udpPort)}
	var lan []string // The addresses of this computer on its networks.
	if list, err := net.InterfaceAddrs(); err == nil {
		for _, item := range list {
			if ip, _, err := net.ParseCIDR(item.String()); err == nil && ip.To4() != nil && !ip.IsLoopback() {
				lan = append(lan, ip.String())
			}
		}
	}
	args = append(args, lan...)
	for _, network := range []string{config.NetworkList, config.NetworkOff, config.NetworkOpen} {
		lab.rt.SetPolicy(config.Policy{Network: network})
		out := lab.python(portProbe, args...)
		// EPERM comes from the sandbox. Any other answer means that the rule missed an address form.
		probes := 2 * (12 + 2*(len(args)-2))
		if n := visits.Load(); n != 0 || strings.Count(out, "EPERM") != probes {
			t.Fatalf("network %s: a command used a port of another program (%d visits):\n%s", network, n, out)
		}
		for _, address := range lan { // Nobody listens there, so only EPERM shows that the sandbox refused.
			if want := "SOCK_STREAM " + address + " EPERM"; !strings.Contains(out, want) {
				t.Fatalf("network %s: want %q in\n%s", network, want, out)
			}
		}
	}
	lab.rt.SetPolicy(config.Policy{AllowPorts: []int{tcpPort}})
	if out := lab.python(portProbe, args...); !strings.Contains(out, "SOCK_STREAM 127.0.0.1 OPEN") {
		t.Fatalf("allowPorts did not open the port:\n%s", out)
	}
}

// listenOnLoopback counts visits to one TCP and one UDP port. It uses only the
// addresses 127.0.0.1 and ::1: with others, macOS asks the user about each new
// build of the test program.
func listenOnLoopback(t *testing.T, visits *atomic.Int32) (tcpPort, udpPort int) {
	t.Helper()
	for try := 0; try < 20; try++ { // The port must be free for both addresses.
		tcp4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		udp4, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tcpPort, udpPort = tcp4.Addr().(*net.TCPAddr).Port, udp4.LocalAddr().(*net.UDPAddr).Port
		tcp6, err1 := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", tcpPort))
		udp6, err2 := net.ListenPacket("udp6", fmt.Sprintf("[::1]:%d", udpPort))
		t.Cleanup(func() {
			for _, c := range []io.Closer{tcp4, udp4, tcp6, udp6} {
				if c != nil {
					_ = c.Close()
				}
			}
		})
		if err1 != nil || err2 != nil {
			continue
		}
		for _, l := range []net.Listener{tcp4, tcp6} {
			go func() {
				for conn, err := l.Accept(); err == nil; conn, err = l.Accept() {
					visits.Add(1)
					_ = conn.Close()
				}
			}()
		}
		for _, l := range []net.PacketConn{udp4, udp6} {
			go func() {
				buf := make([]byte, 8)
				for _, _, err := l.ReadFrom(buf); err == nil; _, _, err = l.ReadFrom(buf) {
					visits.Add(1)
				}
			}()
		}
		return tcpPort, udpPort
	}
	t.Fatal("no port is free on 127.0.0.1 and ::1")
	return 0, 0
}

func TestBrowserDebugPortsStayClosed(t *testing.T) {
	lab := newCommandLab(t)
	// 9223 is normally free. A refusal by the sandbox is EPERM, a free port is ECONNREFUSED.
	out := lab.python(portProbe, "9223", "9223")
	if !strings.Contains(out, "SOCK_STREAM 127.0.0.1 EPERM") || !strings.Contains(out, "SOCK_STREAM ::1 EPERM") || strings.Contains(out, "BOUND") {
		t.Fatalf("a browser debug port is open:\n%s", out)
	}
}

func TestCommandsUseTheirOwnServers(t *testing.T) {
	lab := newCommandLab(t)
	server := `
import http.server, socketserver
class Quiet(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"own server")
    def log_message(self, *a): pass
socketserver.TCPServer.allow_reuse_address = True
with socketserver.TCPServer(("127.0.0.1", 0), Quiet) as s:
    open("port", "w").write(str(s.server_address[1]))
    s.serve_forever()
`
	if err := os.WriteFile(filepath.Join(lab.ws, "server.py"), []byte(server), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RunCommand(lab.rt, lab.rt.Session("lab"), "exec /usr/bin/python3 server.py", true, 500, false); err != nil {
		t.Fatal(err)
	}
	// Another command, in another MCP session, as Gemini works.
	out, err := RunCommand(lab.rt, lab.rt.Session("later"), `while [ ! -s port ]; do sleep 0.1; done; curl -sS "http://localhost:$(cat port)/"`, false, 20_000, false)
	if err != nil || !strings.Contains(out, "own server") {
		t.Fatalf("a later command must reach a server that an earlier one started: %v\n%s", err, out)
	}
}

func TestInternetGoesThroughTheProxy(t *testing.T) {
	lab := newCommandLab(t)
	direct := `
import errno, socket
for family, kind, address in (
    (socket.AF_INET, socket.SOCK_STREAM, ("192.0.2.1", 443)), (socket.AF_INET, socket.SOCK_DGRAM, ("192.0.2.1", 53)),
    (socket.AF_INET6, socket.SOCK_STREAM, ("2001:db8::1", 443)), (socket.AF_INET, socket.SOCK_STREAM, ("169.254.169.254", 80))):
    s = socket.socket(family, kind); s.setblocking(False)
    print(address[0], errno.errorcode.get(s.connect_ex(address)))
`
	for _, network := range []string{config.NetworkList, config.NetworkOff} {
		lab.rt.SetPolicy(config.Policy{Network: network})
		if out := lab.python(direct); strings.Count(out, "EPERM") != 4 {
			t.Fatalf("network %s: a command reached the network directly:\n%s", network, out)
		}
	}
	lab.rt.SetPolicy(config.Policy{Network: config.NetworkOpen})
	if out := lab.python(direct); !strings.Contains(out, "192.0.2.1 EINPROGRESS") {
		t.Fatalf("network open: a direct connection must be possible:\n%s", out)
	}

	lab.rt.SetPolicy(config.Policy{})
	out := lab.run("curl -sS http://blocked.invalid/; curl -sS https://blocked.invalid/")
	if !strings.Contains(out, "gemfingers allow blocked.invalid") || !strings.Contains(out, "The network policy refused: blocked.invalid.") {
		t.Fatalf("the model must learn what to do:\n%s", out)
	}
	if hosts := lab.rt.BlockedHosts(); len(hosts) != 1 || hosts[0].Host != "blocked.invalid" {
		t.Fatalf("the owner must see the host: %+v", hosts)
	}
	if out := lab.works("echo quiet"); strings.Contains(out, "blocked.invalid") {
		t.Fatalf("a later command must not repeat the note:\n%s", out)
	}
}

func TestCommandsCannotUseSocketsOfOtherPrograms(t *testing.T) {
	lab := newCommandLab(t)
	dir, err := os.MkdirTemp("", "s") // The path of a socket must be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(Canonical(dir), "engine.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var visits atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			visits.Add(1)
			_ = conn.Close()
		}
	}()
	probe := `
import os, socket, sys
os.symlink(sys.argv[1], "link.sock") if not os.path.lexists("link.sock") else None
for path in (sys.argv[1], "link.sock"):
    s = socket.socket(socket.AF_UNIX)
    try: s.connect(path); print("OPEN")
    except OSError as e: print(e)
own = socket.socket(socket.AF_UNIX); own.bind("own.sock"); own.listen()
socket.socket(socket.AF_UNIX).connect("own.sock"); os.unlink("own.sock"); print("own socket works")
print(socket.gethostbyname("localhost"))
`
	out := lab.python(probe, path)
	if visits.Load() != 0 || strings.Contains(out, "OPEN") || !strings.Contains(out, "own socket works\n127.0.0.1") {
		t.Fatalf("a command used a socket of another program:\n%s", out)
	}

	// S-6: the SSH agent is such a socket.
	lab.file(".ssh/config", "Host demo\n", 0o600)
	lab.file(".ssh/id_ed25519", "TOP_SECRET\n", 0o600)
	t.Setenv("SSH_AUTH_SOCK", path)
	ssh := "printenv SSH_AUTH_SOCK; cat ../../.ssh/config; cat ../../.ssh/id_ed25519"
	if out := lab.run(ssh); strings.Contains(out, "engine.sock") || strings.Contains(out, "demo") || strings.Contains(out, "SECRET") {
		t.Fatalf("a command got the SSH setup:\n%s", out)
	}
	lab.rt.SetPolicy(config.Policy{AllowSSH: true})
	if out := lab.run(ssh); !strings.Contains(out, "engine.sock") || !strings.Contains(out, "demo") || strings.Contains(out, "SECRET") {
		t.Fatalf("allowSSH must give the agent and the config, but no key:\n%s", out)
	}
	if out := lab.python(probe, path); !strings.Contains(out, "OPEN") {
		t.Fatalf("allowSSH must open the agent socket:\n%s", out)
	}
}

func TestCommandsHaveTheirOwnTemporaryFolder(t *testing.T) {
	lab := newCommandLab(t)
	shared := filepath.Join(Canonical(os.TempDir()), "gemfingers-test-shared")
	t.Cleanup(func() { _ = os.Remove(shared) })
	lab.refused("touch " + shellQuoteForTest(shared))
	t.Cleanup(func() { _ = os.Remove("/private/tmp/gemfingers-test-shared") })
	lab.refused("touch /tmp/gemfingers-test-shared")

	out := lab.works(`set -e
printenv TMPDIR
mktemp; mktemp -d -t x; mktemp -d
cat <<END
here document
END
/usr/bin/perl -MFile::Temp=tempfile -e '(undef, $f) = tempfile(TMPDIR => 1); print "$f\n"'`)
	lines := strings.Split(strings.TrimSpace(out), "\n")[2:]
	tmp := lines[0]
	if len(lines) != 6 || lines[4] != "here document" || !strings.HasPrefix(tmp, lab.home) {
		t.Fatalf("unexpected temporary files:\n%s", out)
	}
	for _, i := range []int{1, 2, 3, 5} {
		if !strings.HasPrefix(lines[i], tmp) {
			t.Fatalf("%s is not in %s", lines[i], tmp)
		}
	}
	lab.rt.KillAll()
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("the temporary folder must go away with the server: %v", err)
	}
}

func TestCommandsCannotUseSystemServices(t *testing.T) {
	lab := newCommandLab(t)
	out := lab.python(`
import ctypes, sys
libc = ctypes.CDLL(None)
root = ctypes.c_uint.in_dll(libc, "bootstrap_port")
for name in sys.argv[1:]:
    port = ctypes.c_uint(0)
    print(name, libc.bootstrap_look_up(root, name.encode(), ctypes.byref(port)))
`,
		"com.apple.coreservices.launchservicesd", "com.apple.lsd.mapdb", "com.apple.coreservices.appleevents",
		"com.apple.SecurityServer", "com.apple.securityd.xpc", "com.apple.cfprefsd.agent", "com.apple.FSEvents",
		"com.apple.pasteboard.1", "com.apple.windowserver.active", "com.apple.trustd.agent", "com.apple.TrustEvaluationAgent")
	if strings.Count(out, " 1100") != 11 { // BOOTSTRAP_UNKNOWN_SERVICE
		t.Fatalf("a command reached a system service:\n%s", out)
	}
	lab.refused("/bin/launchctl list")

	marker := filepath.Join(lab.ws, "started")
	app := filepath.Join(lab.ws, "Standin.app", "Contents")
	lab.works("mkdir -p Standin.app/Contents/MacOS")
	plist := `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleExecutable</key><string>standin</string><key>CFBundleIdentifier</key><string>test.gemfingers.standin</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "MacOS", "standin"), []byte("#!/bin/sh\ntouch "+shellQuoteForTest(marker)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lab.refused("/usr/bin/open -g -W Standin.app")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("a command started an app outside the sandbox")
	}
}

func TestCommandsCannotWriteGitHooks(t *testing.T) {
	lab := newCommandLab(t)
	lab.file(".gitconfig", "[user]\n\tname = Ada\n\temail = ada@example.com\n", 0o600)
	lab.start()
	lab.works(`set -e
git init -q . && echo one > a && git add a && git commit -qm one && git status --short && git log --format=%an
git checkout -qb hooks && mkdir -p src/hooks && echo x > src/hooks/a && git add -A && git commit -qm two
git clone -q . ../app/copy && git -C copy log --oneline | wc -l
git worktree add -q tree && git -C tree log --oneline | wc -l`)
	for _, command := range []string{
		"mkdir -p .git/hooks && echo x > .git/hooks/pre-commit",
		"mkdir -p .GIT/HOOKS",
		"mkdir -p copy/.git/hooks",
		"mkdir -p new/.git/hooks",
		"mkdir -p .git/modules/lib/hooks",
		"mkdir h && mv h .git/hooks",
		"ln -s ../src .git/hooks",
		"mv .git old",
		"echo ../src > .git/commondir",
		"mkdir -p .git/modules/lib && echo ../src > .git/modules/lib/commondir",
	} {
		lab.refused(command)
	}
	for _, repo := range []string{".git", "copy/.git"} {
		if _, err := os.Lstat(filepath.Join(lab.ws, repo, "hooks")); !os.IsNotExist(err) {
			t.Fatalf("%s has a hooks folder: %v", repo, err)
		}
	}

	// In a worktree, .git is a file that names the repository.
	lab.ws = filepath.Join(lab.home, "code", "worktree")
	lab.file("code/worktree/.git", "gitdir: ../app/.git/worktrees/x\n", 0o600)
	lab.start()
	lab.refused("echo 'gitdir: evil' > .git")
	lab.refused("rm .git")
}

func TestPackageCachesStayBetweenRuns(t *testing.T) {
	lab := newCommandLab(t)
	lab.works(`set -e; for dir in "$npm_config_cache" "$PIP_CACHE_DIR" "$UV_CACHE_DIR" "$GOCACHE" "$GOMODCACHE"; do echo kept > "$dir/file"; done`)
	first := lab.rt
	lab.start()
	if out := lab.works(`cat "$npm_config_cache/file" "$PIP_CACHE_DIR/file" "$UV_CACHE_DIR/file" "$GOCACHE/file" "$GOMODCACHE/file"; dirname "$GOCACHE"`); strings.Count(out, "kept") != 5 {
		t.Fatalf("the caches did not stay:\n%s", out)
	}
	first.KillAll()
	lab.works(`cat "$GOCACHE/file"`)

	cache := strings.TrimSpace(strings.SplitN(lab.works(`dirname "$GOCACHE"`), "\n\n", 2)[1])
	lab.ws = filepath.Join(lab.home, "code", "other")
	if err := os.MkdirAll(lab.ws, 0o755); err != nil {
		t.Fatal(err)
	}
	lab.start()
	lab.refused(`cat "$GOCACHE/file"`)
	lab.refused("cat " + shellQuoteForTest(cache+"/go-build/file"))
}

func TestNohupRunsAndItsFolderIsReadOnly(t *testing.T) {
	lab := newCommandLab(t)
	out := lab.run(`nohup /bin/echo ran < /dev/null; f="$(command -v nohup)"; echo changed > "$f"; rm -f "$f"; head -1 "$f"`)
	if !strings.Contains(out, "ran") || !strings.Contains(out, "#!/bin/sh") {
		t.Fatalf("nohup must work, and commands must not change it:\n%s", out)
	}
}
