package runtime

import (
	"net"
	goruntime "runtime"
	"strings"
	"testing"

	"gemfingers/internal/config"
)

// portHint returns the advice for a failed command that may not use closed.
func portHint(output string, closed ...int) string {
	task := &Task{box: &sandbox{closed: ports{tcp: closed}, policy: config.Policy{Network: config.NetworkOff}}, rt: &Runtime{}}
	task.output.write([]byte(output))
	return task.hints(outcome{failed: true})
}

// Lines that real programs print when the sandbox refuses a connection.
func TestRefusedConnectionsOfRealPrograms(t *testing.T) {
	for _, line := range []string{
		"curl: (7) Failed to connect to 127.0.0.1 port 5432 after 0 ms: Could not connect to server",
		"curl: (7) Failed to connect to localhost port 5432 after 0 ms: Could not connect to server",
		"Error: connect EPERM 127.0.0.1:5432 - Local (0.0.0.0:0)",
		"Error: connect EPERM ::1:5432",
		"nc: connectx to 127.0.0.1 port 5432 (tcp) failed: Operation not permitted",
		`psql: error: connection to server at "localhost" (127.0.0.1), port 5432 failed: Operation not permitted`,
		"Could not connect to Redis at 127.0.0.1:5432: Operation not permitted",
		"redis.exceptions.ConnectionError: Error 1 connecting to localhost:5432. Operation not permitted.",
		"dial tcp [::1]:5432: connect: operation not permitted",
		"Connecting to localhost (localhost)|127.0.0.1|:5432... failed: Operation not permitted.",
		"HTTPConnectionPool(host='localhost', port=5432): Max retries exceeded: [Errno 1] Operation not permitted",
		"[Errno 1] Connect call failed ('127.0.0.1', 5432)",
		"Connection to localhost:5432 refused.",
		"Error: P1001: Can't reach database server at `localhost:5432`", // Prisma
	} {
		if got := portHint("first\n"+line+"\nlast\n", 80, 127, 5432); !strings.Contains(got, "allow-ports=5432 ") {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
	for _, line := range []string{
		"Error: connect ECONNREFUSED 127.0.0.1:3000", // Not in the closed list.
		"listening on http://127.0.0.1:5432",         // No error.
		"connect EPERM 192.0.2.7:5432",               // Another computer.
		"connect EPERM 2001:db8::1:5432",             // Another one, not ::1.
		"open data/5432: operation not permitted",    // A file.
		"connect to localhost refused after 5432 ms", // Not a port.
	} {
		if got := portHint(line, 5432); got != "" {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
}

func TestAServerOnATakenPortGetsAdvice(t *testing.T) {
	for _, line := range []string{
		"Error: listen EPERM: operation not permitted 127.0.0.1:3000",
		"Error: listen EPERM: operation not permitted :::3000",
		"listen tcp :3000: bind: operation not permitted",
		"[Errno 1] error while attempting to bind on address ('127.0.0.1', 3000): operation not permitted",
		`Operation not permitted - bind(2) for "127.0.0.1" port 3000 (Errno::EPERM)`,
	} {
		if got := portHint(line, 127, 3000); !strings.Contains(got, "Port 3000 is not free") || strings.Contains(got, "allow-ports") {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
	for _, line := range []string{"Error: listen EPERM: operation not permitted 127.0.0.1:3001", "Server listening on port 3000"} {
		if got := portHint(line, 3000); got != "" {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
}

// The output of a command can be a trap that wants the owner to open a port.
func TestHintsNeverAdviseToOpenAPrivatePort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	own := listener.Addr().(*net.TCPAddr).Port
	if !sandboxSharesLocalhost {
		t.Skip("ports need no rules here")
	}
	for _, port := range []int{own, 9222} {
		got := portHint("connect EPERM 127.0.0.1:"+joinPorts([]int{port}), port)
		if !strings.Contains(got, "on purpose") || strings.Contains(got, "allow-ports") {
			t.Errorf("port %d: %q", port, got)
		}
	}
	got := portHint("connect EPERM 127.0.0.1:9222\nconnect EPERM 127.0.0.1:5432\n", 5432, 9222)
	if !strings.Contains(got, "allow-ports=5432 ") || strings.Contains(got, "9222") {
		t.Errorf("only the harmless port: %q", got)
	}
}

// Error lines as node, a file watcher, and "swift build" print them.
func TestRealErrorLinesGiveOneHint(t *testing.T) {
	lines := map[string]string{"sandbox-exec: sandbox_apply: Operation not permitted": "--disable-sandbox"}
	if goruntime.GOOS == "darwin" {
		lines["Error: EMFILE: too many open files, watch"] = "nodemon"
		lines["[0] [Error: EMFILE: too many open files, watch '.'] {"] = "nodemon"
		lines["Error: Error starting FSEvents stream"] = "nodemon"
	}
	for line, want := range lines {
		if got := portHint("first\n" + line + "\nlast\n"); strings.Count(got, "[GemFingers] ") != 1 || !strings.Contains(got, want) {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
}

// Docs, source code, and search results name these errors too, also our own.
func TestTextAboutAnErrorGivesNoHint(t *testing.T) {
	for _, line := range []string{
		"`fs.watch` on a folder stops with `EMFILE: too many open files, watch`, so use nodemon.",
		`if strings.Contains(out, "sandbox_apply: Operation not permitted") {`,
		"hints.go:33: sandbox-exec: sandbox_apply: Operation not permitted",
		"see 'ssh: Could not resolve hostname github.com'",
		"see 'fatal: could not read Username for https://github.com'",
	} {
		if got := portHint(line); got != "" {
			t.Errorf("%s\n-> %q", line, got)
		}
	}
}

func TestNoHintsWithoutASandbox(t *testing.T) {
	task := &Task{rt: &Runtime{}}
	task.output.write([]byte("sandbox_apply: Operation not permitted\nconnect EPERM 127.0.0.1:5432"))
	if got := task.hints(outcome{ended: true, failed: true}); got != "" {
		t.Fatalf("the error is the real one here: %q", got)
	}
}
