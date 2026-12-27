package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gemfingers/internal/census"
	"gemfingers/internal/config"
)

// endTime is how long the stop of the server, and the next start, try to end what
// is left of a run.
const endTime = 2 * time.Second

// runService and taskService are names that only the profile of one server run,
// and only the profile of one command, allows. No program offers these services.
// The census finds a command's programs by them.
func runService(root string) string  { return "gemfingers.run." + filepath.Base(root) }
func taskService(mark string) string { return "gemfingers.task." + mark }

// CensusProblem says what the owner has to know when the server cannot find every
// program that a command started. It is empty when it can.
func (rt *Runtime) CensusProblem() string {
	if rt.SandboxActive() && censusWorks() {
		return ""
	}
	return "This server cannot find programs that detach themselves from a command. Such a program can live on after the command and after a stop of the server, and it can change files at any time. Dangerous Git settings are still removed at the next tool call."
}

// endRun stops every program that this run started in the sandbox and that still
// lives, whatever it did to hide.
func (rt *Runtime) endRun() error {
	rt.sandboxMu.Lock()
	dirs := rt.dirs
	rt.sandboxMu.Unlock()
	if dirs == nil || !censusWorks() {
		return nil // Nothing ran in the sandbox, or CensusProblem has said it.
	}
	return census.For(runService(dirs.root)).End(endTime)
}

// EndStaleRuns stops the programs of servers that did not stop cleanly, and
// removes their folders. Call it before the first look at the project: such a
// program could change it at any moment.
func EndStaleRuns() error {
	runs := filepath.Join(config.Dir(), "run")
	if _, err := os.Stat(runs); err != nil {
		return nil // No command has ever run.
	}
	turn, err := lockFile(filepath.Join(runs, "lock"), true)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil // Without a sandbox there are no such folders.
	}
	if err != nil {
		return err
	}
	defer turn.Close()
	return endStaleRuns(runs)
}

// endStaleRuns keeps the folder of a run whose programs do not end: its name is
// needed to find them again. The caller holds the lock on runs.
func endStaleRuns(runs string) error {
	var problems []error
	entries, _ := os.ReadDir(runs)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join(runs, entry.Name())
		lock, err := lockFile(filepath.Join(root, "lock"), false)
		if err != nil {
			continue // Another server still runs.
		}
		if censusWorks() {
			err = census.For(runService(root)).End(endTime)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("an earlier run of the server left programs of Gemini behind, and %w", err))
		} else {
			removeTree(root)
		}
		_ = lock.Close()
	}
	return errors.Join(problems...)
}
