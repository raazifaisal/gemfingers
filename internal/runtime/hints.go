package runtime

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/netproxy"
)

// A program does not know that it runs in a sandbox, so its error message often
// leads to a wrong conclusion, such as "the database is down". A hint names the
// real cause and the next step.
//
// Anybody who can write a file in the project can write the output of a command.
// So a hint never repeats a word of it. Ports and hosts come from the lists of
// this server, and the output can only select them.
type hint struct {
	output *regexp.Regexp // What the output must show. nil: anything.
	when   func(o outcome) bool
	text   func(o outcome) string // Empty: no hint.
}

const maxHints = 2

// hints are in order of importance, because a result shows only maxHints. The
// patterns match the error line of the program and not only its words, because
// commands also print docs and source code that name these errors. The exit code
// is no help: "swift build | tail" ends with 0.
var hints = []hint{
	{nil, hasEnded, refusedHosts},
	{refusedConnection, hasFailed, closedPort},
	{listening, always, takenPort},
	{notPermitted, inPlaces, rolePlaces},
	{regexp.MustCompile(`Error: (EMFILE: too many open files, watch|Error starting FSEvents stream)`), onMac, say("The file watch service of macOS is closed for commands, so this program does not see changes. Use a watcher that polls, such as nodemon, or start the program again after each change.")},
	{regexp.MustCompile(`(?m)^ssh: Could not resolve hostname `), hasNoDNS, gitLogin},
	{regexp.MustCompile(`(?m)^fatal: could not read (Username|Password) for `), always, gitLogin},
	{regexp.MustCompile(`(?m)^sandbox-exec: sandbox_apply: Operation not permitted`), always, say("This program starts its own sandbox, and macOS does not allow that inside the sandbox for commands. For Swift, use: swift build --disable-sandbox --build-system native")},
}

// gitLogin names the Git command, so that nobody runs a whole script of the project
// outside the sandbox.
func gitLogin(o outcome) string {
	const no = "This command cannot use SSH or the Git logins of the owner. "
	if o.task.rt.pushes() {
		return no + "For a push, send git push alone as a command of its own: GemFingers does it with his login. For anything else, ask him to run only the Git command in a terminal."
	}
	return no + "Ask the owner to run only the Git command, for example git push, in a terminal."
}

// outcome is what a hint can look at.
type outcome struct {
	task   *Task
	box    *sandbox
	output []byte
	ended  bool
	failed bool
}

func say(text string) func(outcome) string { return func(outcome) string { return text } }

func always(outcome) bool      { return true }
func hasEnded(o outcome) bool  { return o.ended }
func hasFailed(o outcome) bool { return o.failed }
func onMac(outcome) bool       { return goruntime.GOOS == "darwin" }

// hasNoDNS is true unless the owner opened the whole network. Then a name that
// cannot be found is a real error.
func hasNoDNS(o outcome) bool { return o.box.policy.Network != config.NetworkOpen }

// hints returns the advice that fits the output so far.
func (t *Task) hints(o outcome) string {
	t.mu.Lock()
	o.task, o.box, o.output = t, t.box, t.output.stored()
	t.mu.Unlock()
	if o.box == nil {
		return "" // Without a sandbox the error of the program is the real one.
	}
	if o.box.look {
		if text := lookHint(o); text != "" {
			return "[GemFingers] " + text
		}
		return ""
	}
	var lines []string
	for _, h := range hints {
		if len(lines) == maxHints {
			break
		}
		if !h.when(o) || (h.output != nil && !h.output.Match(o.output)) {
			continue
		}
		if text := h.text(o); text != "" && !slices.Contains(lines, "[GemFingers] "+text) {
			lines = append(lines, "[GemFingers] "+text)
		}
	}
	return strings.Join(lines, "\n")
}

// partnerHosts name the second host of a package manager. It asks for that one
// only after it has reached the first, so without this the owner is asked twice.
var partnerHosts = map[string]string{
	"pypi.org":         "files.pythonhosted.org",
	"proxy.golang.org": "sum.golang.org",
	"index.crates.io":  "static.crates.io",
}

// refusedHosts names the hosts that were refused since the command started,
// because most programs only print that a proxy said no.
func refusedHosts(o outcome) string {
	var hosts []string
	for _, blocked := range o.task.rt.BlockedHosts() {
		if blocked.Last.After(o.task.started) {
			hosts = append(hosts, blocked.Host)
		}
	}
	if len(hosts) == 0 {
		return ""
	}
	refused := "The network policy refused: " + strings.Join(hosts, ", ") + ". "
	allowed := o.task.rt.Policy().AllowHosts
	for _, host := range hosts {
		if next := partnerHosts[host]; next != "" && !slices.Contains(hosts, next) && !netproxy.Match(allowed, next) {
			return refused + fmt.Sprintf("The same program needs %s next. Ask the owner to run: gemfingers allow %s && gemfingers allow %s", next, host, next)
		}
	}
	return refused + "Ask the owner to allow a host in the web console or with: gemfingers allow " + hosts[0]
}

var (
	refusedConnection = regexp.MustCompile(`(?i)\bEPERM\b|not permitted|refused|connect call failed|(could not|can't|failed to|unable to) (connect|reach)`)
	// A server that cannot open its own port gets the same error for another reason.
	listening    = regexp.MustCompile(`(?i)\b(listen|bind)\b`)
	notPermitted = regexp.MustCompile(`(?i)\bEPERM\b|not permitted`)
	serverPort   = regexp.MustCompile(`(?i)(?::|port |, )([0-9]{1,5})\b`)
	// The start keeps 2001:db8::1 from being ::1, and the last part keeps
	// "localhost (127.0.0.1)" from being port 127.
	localPort = regexp.MustCompile(`(?i)(?:\blocalhost|\b127\.0\.0\.1|(?:^|[^0-9a-z:.])::1)[^0-9a-z]{1,6}(?:port[^0-9a-z]{1,3})?([0-9]{1,5})(?:\.?$|[^0-9.]|\.[^0-9])`)
)

// closedPort names the ports that the sandbox closed and that the output shows
// as refused. For the program it looks as if nothing runs there.
func closedPort(o outcome) string {
	hit := closedPortsIn(o, localPort, func(line []byte) bool { return refusedConnection.Match(line) && !listening.Match(line) })
	if len(hit) == 0 {
		return ""
	}
	// The output can be a trap. This server never advises to open a port that
	// controls the browser of the owner, this server, or a second one for another
	// project, which would run any command there.
	own, err := portsOfOthers(func(pid int) bool { return !runsThisProgram(pid) })
	if err != nil {
		return ""
	}
	private := slices.Concat(own.tcp, browserDebugPorts, ownerPorts)
	free := slices.DeleteFunc(slices.Clone(hit), func(port int) bool { return slices.Contains(private, port) })
	if len(free) == 0 {
		return fmt.Sprintf("Port %s is closed for commands on purpose. It can control the browser of the owner or GemFingers.", joinPorts(hit))
	}
	free = free[:min(len(free), 3)]
	return fmt.Sprintf("Port %s belongs to another program and is closed for commands. Ask the owner to run: gemfingers config set allow-ports=%s and then to start this server again.",
		joinPorts(free), joinPorts(append(slices.Clone(o.box.policy.AllowPorts), free...))) // The setting replaces the old list.
}

// takenPort explains a server that cannot start. macOS would say "address already
// in use", but the sandbox refuses first.
func takenPort(o outcome) string {
	hit := closedPortsIn(o, serverPort, func(line []byte) bool { return listening.Match(line) && notPermitted.Match(line) })
	if len(hit) == 0 {
		return ""
	}
	return fmt.Sprintf("Port %s is not free for commands: another program uses it, or it can control a browser or GemFingers. Use a different port.", joinPorts(hit[:min(len(hit), 3)]))
}

// closedPortsIn returns the ports closed for this command that the output names
// in lines that fit.
func closedPortsIn(o outcome, name *regexp.Regexp, fits func(line []byte) bool) []int {
	var hit []int
	for line := range bytes.Lines(o.output) {
		if !fits(line) {
			continue
		}
		for _, match := range name.FindAllSubmatch(bytes.TrimSpace(line), -1) {
			port, _ := strconv.Atoi(string(match[1]))
			if slices.Contains(o.box.closed.tcp, port) && !slices.Contains(hit, port) {
				hit = append(hit, port)
			}
		}
	}
	return hit
}

func runsThisProgram(pid int) bool {
	if pid == os.Getpid() {
		return true
	}
	self, err := os.Executable()
	return err == nil && filepath.Base(programPath(pid)) == filepath.Base(self)
}

func joinPorts(list []int) string {
	out := make([]string, len(list))
	for i, port := range list {
		out[i] = strconv.Itoa(port)
	}
	return strings.Join(out, ",")
}
