package tui

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"
)

// ErrNothingChosen means that the owner closed the folder window. Every other error of
// ChooseFolder means that there was no window.
var ErrNothingChosen = errors.New("no folder was chosen")

// folderTime is how long the folder window stays.
const folderTime = 5 * time.Minute

// ChooseFolder opens the folder window of macOS and waits for the owner.
func ChooseFolder() (string, error) {
	if goruntime.GOOS != "darwin" {
		return "", errors.New("only macOS has this window")
	}
	return chooseFolder("osascript", folderTime)
}

func chooseFolder(program string, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "-e", "on run texts",
		"-e", "try", "-e", "tell me to activate", "-e", "end try", // Otherwise it can open behind the terminal.
		"-e", "POSIX path of (choose folder with prompt (item 1 of texts))", "-e", "end run", tr("folder_prompt"))
	cmd.WaitDelay = time.Second
	var problem strings.Builder
	cmd.Stderr = &problem
	out, err := cmd.Output()
	folder := strings.TrimSuffix(string(out), "\n")
	switch {
	case ctx.Err() != nil || strings.Contains(problem.String(), "-128"): // userCanceledErr
		return "", ErrNothingChosen
	case err != nil:
		return "", err
	case !filepath.IsAbs(folder):
		return "", errors.New("the folder window gave no path")
	}
	return filepath.Clean(folder), nil
}
