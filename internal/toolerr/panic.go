package toolerr

import (
	"fmt"
	"os"
	"runtime/debug"
)

// Caught turns the panic of a tool into an error. Without it, one bug in one tool
// ends the server and every command that runs in it. Call it with defer. The
// owner gets the details in the terminal; the model needs only the next step.
func Caught(tool string, err *error) {
	cause := recover()
	if cause == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "gemfingers: %s stopped because of a bug: %v\n%s", tool, cause, debug.Stack())
	*err = Newf("%s stopped because of a bug in GemFingers. Its work can be incomplete, so check the files before you try again. Tell the owner: the details are in the terminal of gemfingers.", tool)
}
