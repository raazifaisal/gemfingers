package gitcmd

import (
	"context"
	"os"
	"os/exec"
)

// noPrograms turns off what the settings of a repository can start: a pager, a
// hook, the file watch, a tool for differences, a filter for binary files, and
// the check of signatures. "--no-ext-diff" and "--no-textconv" belong to the
// commands that know them.
var noPrograms = []string{
	"--no-pager", "--no-optional-locks",
	"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.pager=cat",
	"-c", "log.showSignature=false", "-c", "submodule.recurse=false", "-c", "color.ui=false",
	"-c", "diff.orderFile=" + os.DevNull,
}

// Reading prepares a call that only reads the history of repo, a folder with a
// .git folder in it. Git reads the settings there, which a command can write, so
// the caller runs the result in a sandbox that starts no other program.
func (p *Program) Reading(ctx context.Context, repo, gitDir string, args ...string) *exec.Cmd {
	cmd := p.Command(ctx, append(noPrograms[:len(noPrograms):len(noPrograms)], args...)...)
	cmd.Dir = repo
	cmd.Env = append(cmd.Env, "GIT_DIR="+gitDir, "GIT_WORK_TREE="+repo, "HOME=/var/empty", "XDG_CONFIG_HOME=/var/empty",
		"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_LITERAL_PATHSPECS=0") // The caller marks each path as literal.
	return cmd
}
