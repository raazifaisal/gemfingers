package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/check"
	"gemfingers/internal/checkpoint"
	"gemfingers/internal/config"
	"gemfingers/internal/guard"
	"gemfingers/internal/pathid"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
	"gemfingers/internal/watchlist"
)

// Protect makes a checkpoint before each change and looks after the files that
// start programs. The server calls it once, before the first tool call.
func Protect(rt *runtime.Runtime) {
	store := checkpoint.Open(rt.Root())
	watch := watchlist.For(rt.Root())
	running := func() bool { return len(rt.RunningTasks()) > 0 }
	if err := runtime.EndStaleRuns(); err != nil {
		fmt.Fprintln(os.Stderr, "WARNING: "+err.Error())
	}
	if text := rt.CensusProblem(); text != "" {
		fmt.Fprintln(os.Stderr, "Warning: "+text)
	}
	if text := watch.Start(running, rt.StopCommands, rt.CensusProblem() == ""); text != "" {
		fmt.Fprintln(os.Stderr, "Warning: "+text)
	}
	rt.OnClose(watch.Stop)
	reload := hostReloader(rt)
	values := learnSecrets(rt, store, watch)
	rt.SetHide(values.HideBytes)
	rt.SetChangeHooks(runtime.ChangeHooks{
		Before: func(_, reason string) error {
			reload()
			values.Refresh() // The coming command can move or delete a secret file.
			if err := store.Save(reason); err != nil {
				return err
			}
			watch.Before(running())
			check.For(rt.Root()).Saved()
			return nil
		},
		Coming: func(command string) (end func()) {
			return store.WholeFor(guard.Overwrites(command, rt.Root()))
		},
		After: func(_, command string) string {
			note := values.Note(watch.After(beside(rt, command)))
			values.Refresh() // It can have made one, and its output is shown next.
			return note
		},
		Uncovered: store.Uncovered,
	})
}

// beside reports whether other commands run than the one that has just ended,
// which is still in the task list.
func beside(rt *runtime.Runtime, ended string) bool {
	tasks := rt.RunningTasks()
	return len(tasks) > 1 || len(tasks) == 1 && tasks[0].Command != rt.ForLog(ended)
}

// beforeFile runs the hook before a file tool writes. While the workspace is too
// large for checkpoints, everything is refused except the step that solves it: a
// line in the .gitignore at the top. next gives the new content for the old one.
// The note belongs in the result of the tool.
func beforeFile(rt *runtime.Runtime, sessionID, reason, path string, next func(old string) string) (note string, err error) {
	defer checkpoint.Open(rt.Root()).Whole(path)()
	err = rt.BeforeChange(sessionID, reason)
	var limit *checkpoint.TooLarge
	if !errors.As(err, &limit) || len(limit.Lines) == 0 || path != filepath.Join(rt.Root(), ".gitignore") {
		return "", err
	}
	return checkpoint.Open(rt.Root()).SaveRules(reason, limit, next)
}

// hostReloader takes over the allowed hosts when the owner has changed
// config.json, for example with "gemfingers allow". The other settings still
// need a new start. A file that does not load leaves the hosts as they are.
func hostReloader(rt *runtime.Runtime) func() {
	modified := func() (when time.Time) {
		if info, err := os.Stat(config.Path()); err == nil {
			when = info.ModTime()
		}
		return when
	}
	var mu sync.Mutex // Two sessions can change files at the same time.
	// Empty, so that the first change reads the file. The server read it before it
	// opened the tunnel, and the owner can have allowed or removed a host since.
	var seen time.Time
	return func() {
		mu.Lock()
		defer mu.Unlock()
		now := modified()
		if now.Equal(seen) {
			return
		}
		cfg, err := config.Load()
		if err != nil {
			return
		}
		seen = now
		policy := rt.Policy()
		policy.AllowHosts = slices.Clone(cfg.Policy.AllowHosts)
		rt.SetPolicy(policy)
	}
}

// changeable is allowed for a file tool that writes. Git's own files are closed
// to it: a single line in .git/config can start a program.
func changeable(rt *runtime.Runtime, raw string) (string, error) {
	path, err := allowed(rt, raw)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rt.Root(), path)
	if err != nil {
		return "", errors.New("the path is outside the workspace")
	}
	if slices.Contains(strings.Split(pathid.Key(rel), string(filepath.Separator)), ".git") || watchlist.For(rt.Root()).InGit(path) {
		return "", toolerr.Newf("%s belongs to Git, and file tools cannot change it. Use git commands with run_command. Settings and hooks that start programs can only be set by the owner.", path)
	}
	return path, nil
}
