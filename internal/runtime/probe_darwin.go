package runtime

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"slices"
	"time"
)

const (
	// MaxProbeInput is the largest text that a probe takes.
	MaxProbeInput  = 1 << 20
	maxProbeOutput = 64 << 10
)

var (
	probeLimit = 2 * time.Second
	probes     = make(chan struct{}, 2) // Two at a time are enough for a script that edits many files.
)

// Probe runs a program of the owner, such as python3, on a text that Gemini
// wrote. It is for a look at the text, so the program can do nothing else: it has
// no network, writes nothing, starts no other program, and cannot read the
// workspace, where a file could change what it does. ok is false when there is
// no answer: no sandbox, no such program, or no time left.
func (rt *Runtime) Probe(argv []string, input []byte) (output string, code int, ok bool) {
	if len(input) > MaxProbeInput || !rt.SandboxActive() {
		return "", 0, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", 0, false
	}
	leave, err := rt.enter() // Until the program has ended, so that the stop of the server waits for it.
	if err != nil {
		return "", 0, false
	}
	defer leave()
	ctx, cancel := context.WithTimeout(context.Background(), probeLimit)
	defer cancel()
	select {
	case probes <- struct{}{}:
	case <-ctx.Done():
		return "", 0, false
	}
	defer func() { <-probes }()

	_, readable := toolchainDirs(home, mergeEnvPath(os.Getenv("PATH")))
	profile := probeProfile(Canonical(home), Canonical(rt.Workspace), readable)
	cmd := exec.CommandContext(ctx, sandboxExecPath, append([]string{"-p", profile}, argv...)...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/var/empty", "LANG=en_US.UTF-8"}
	cmd.Stdin = bytes.NewReader(input)
	out := &firstBytes{limit: maxProbeOutput}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 200 * time.Millisecond
	err = cmd.Run()
	if ctx.Err() != nil || err != nil && cmd.ProcessState == nil {
		return string(out.text), 0, false
	}
	code = exitCode(err)
	return string(out.text), code, code != sandboxRefused
}

// sandboxRefused is the exit code of sandbox-exec when the program did not start.
const sandboxRefused = 71

func probeProfile(home, workspace string, readable []string) string {
	p := &profile{}
	p.WriteString(seatbeltBase)
	p.WriteString("(deny process-fork pseudo-tty)\n")
	hidden := append(slices.Clone(hiddenRoots), home, "/Users", "/Volumes")
	p.rule("deny file-read*", filters("subpath", hidden...)...)
	p.rule("allow file-read-metadata", filters("subpath", hidden...)...)
	p.rule("allow file-read*", filters("subpath", readable...)...)
	p.rule("deny file-read*", filters("subpath", append(sandbox{home: home}.credentialPaths(), workspace)...)...)
	return p.String()
}

// firstBytes keeps the start of an output. The buffer is not embedded, because
// its ReadFrom would take everything.
type firstBytes struct {
	text  []byte
	limit int
}

func (f *firstBytes) Write(p []byte) (int, error) {
	f.text = append(f.text, p[:min(len(p), f.limit-len(f.text))]...)
	return len(p), nil
}
