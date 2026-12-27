package runtime

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/toolerr"
)

var (
	readLimit = 20 * time.Second
	readers   = make(chan struct{}, 2) // A script can ask eight times at once.
)

// ReadOnly runs a program of the owner that reads the workspace, such as git, and
// returns at most limit bytes of its output. The files that it reads can name
// other programs, so it can start none. It also has no network, writes nothing,
// and reads nothing else of the owner. cut says that there was more output, and
// late that the time was over: what came until then is still good.
func (rt *Runtime) ReadOnly(ctx context.Context, cmd *exec.Cmd, limit int) (out []byte, cut, late bool, err error) {
	first := &firstBytes{limit: limit + 1}
	problems, late, err := rt.confined(ctx, cmd, full{first}, readLimit, "")
	if out = first.text; len(out) > limit {
		return out[:limit], true, false, nil
	}
	if late || err == nil {
		return out, false, late, nil
	}
	var ended *exec.ExitError
	if !errors.As(err, &ended) {
		return nil, false, false, err
	}
	if text := fatalLine(problems); text != "" || exitCode(err) != 1 {
		return nil, false, false, toolerr.New(cmp.Or(text, "git ended with an error"))
	}
	return out, false, false, nil // Like grep, it found nothing.
}

// full ends the program when the text is full.
type full struct{ *firstBytes }

func (f full) Write(p []byte) (int, error) {
	_, _ = f.firstBytes.Write(p)
	if len(f.text) == f.limit {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

// confined runs cmd under the rules of ReadOnly for at most limit, with its Stdin,
// and copies its output to out. An error of out ends it. problems is the start of
// what it wrote to stderr. writable is one folder that it can change, or empty.
func (rt *Runtime) confined(ctx context.Context, cmd *exec.Cmd, out io.Writer, limit time.Duration, writable string) (problems []byte, late bool, err error) {
	if !rt.SandboxActive() {
		return nil, false, errNoReader
	}
	if err := rt.workspaceProblem(); err != nil {
		return nil, false, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false, err
	}
	leave, err := rt.enter() // Until the program has ended, so that the stop of the server waits for it.
	if err != nil {
		return nil, false, err
	}
	defer leave()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	select {
	case readers <- struct{}{}:
	case <-ctx.Done():
		return nil, true, nil
	}
	defer func() { <-readers }()

	_, readable := toolchainDirs(home, mergeEnvPath(os.Getenv("PATH")))
	rules := readerProfile(Canonical(home), rt.Root(), readable, rt.auditDeniedPaths())
	if writable != "" {
		p := &profile{}
		p.rule("allow file-write*", filters("subpath", writable)...)
		p.rule("deny file-write*", `(regex #"/\.git/(modules/.+/)?(hooks|commondir)(/|$)")`) // As for commands.
		rules += p.String()
	}
	run := exec.CommandContext(ctx, sandboxExecPath, append([]string{"-p", rules, cmd.Path}, cmd.Args[1:]...)...)
	run.Dir, run.Env, run.Stdin, run.WaitDelay = cmd.Dir, cmd.Env, cmd.Stdin, 200*time.Millisecond
	stderr := &firstBytes{limit: 4096}
	run.Stderr = stderr
	pipe, err := run.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := run.Start(); err != nil {
		return nil, false, err
	}
	_, failed := io.Copy(out, pipe)
	if failed != nil {
		cancel()
	}
	err = run.Wait()
	if failed == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return stderr.text, true, nil
	}
	if failed != nil {
		err = failed
	}
	return stderr.text, false, err
}

var errNoReader = toolerr.New("this tool needs the sandbox of macOS, and it is not active here. Use Git with run_command")

// fatalLine is what git says about its end. The lines before can come from
// Apple's launcher for git, which cannot keep its cache in this sandbox.
func fatalLine(stderr []byte) string {
	for line := range bytes.Lines(stderr) {
		if text, ok := strings.CutPrefix(string(line), "fatal: "); ok {
			return "git: " + strings.TrimSpace(text)
		}
	}
	return ""
}

func readerProfile(home, workspace string, readable, closed []string) string {
	p := &profile{}
	p.WriteString(seatbeltBase)
	p.WriteString("(deny process-fork pseudo-tty)\n")
	hidden := append(slices.Clone(hiddenRoots), home, "/Users", "/Volumes")
	p.rule("deny file-read*", filters("subpath", hidden...)...)
	p.rule("allow file-read-metadata", filters("subpath", hidden...)...)
	p.rule("allow file-read*", filters("subpath", readable...)...)
	p.rule("deny file-read* file-read-metadata", filters("subpath", sandbox{home: home}.credentialPaths()...)...)
	p.rule("allow file-read* file-read-metadata", filters("subpath", workspace)...)
	p.rule("allow file-read-metadata", filters("path-ancestors", workspace)...)
	p.rule("deny file-read* file-read-metadata", filters("literal", closed...)...)
	return p.String()
}
