package runtime

import (
	"gemfingers/internal/redact"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

// values are the values of the secret files in the workspace. To refresh them
// takes the lock of the watch, so do not do it while you hold the lock of a task.
func (rt *Runtime) values() *secretfile.Values { return secretfile.For(rt.Workspace) }

// ForLog is a text as the logs, the task list, and the names of checkpoints keep
// it. Call it before the text is cut: nothing recognizes the first half of a key.
func (rt *Runtime) ForLog(text string) string { return redact.Text(rt.values().Net(text)) }

// brief is a command on one line, for a reply that names it.
func (rt *Runtime) brief(command string) string {
	return clip(rt.values().Net(oneLine(command)), 200)
}

// A program that gets a placeholder writes it where the real value belongs, and
// the value is gone. So it gets to no program.
func checkCommand(command string) error {
	if m := secretfile.Placeholder(command); m != "" {
		return toolerr.Newf("The command did not run: %s is a placeholder, not the value. Programs can read the real file, for example: set -a; . ./.env; set +a. To copy a line to another file: grep '^API_KEY=' .env >> .env.local", m)
	}
	return nil
}

func checkInput(text string) error {
	if m := secretfile.Placeholder(text); m != "" {
		return toolerr.Newf("Nothing was sent: %s is a placeholder, not the value. Start a command that reads the value from the real file, or ask the owner to run this program.", m)
	}
	return nil
}
