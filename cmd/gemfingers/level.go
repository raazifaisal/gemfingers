package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/runtime"
)

const levelUsage = `Usage: gemfingers level [look|build|wide] [--for 1h|3h|8h]

Shows or changes how much Gemini may do in the running server. Only you can
change it: Gemini has no tool for it.

  look   Gemini reads and searches. Commands run, but they cannot change the
         project and have no internet. This stops the commands that may do more.
  build  Gemini changes files and runs commands. The default. With --for, the
         level is look when the time is over.
  wide   As build, and commands reach every public internet host for 30 minutes.
         Then the level from before comes back.

The level at the start of a server: gemfingers config set level=look

Flags:
`

func runLevel(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("level", flag.ContinueOnError)
	fs.SetOutput(errOut)
	limit := fs.String("for", "", "Time limit for build: 1h, 3h, or 8h")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), levelUsage)
		fs.PrintDefaults()
	}
	words, err := parseMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(words) > 1 || len(words) == 0 && *limit != "" {
		fs.Usage()
		return 2
	}
	query := url.Values{"for": {*limit}}
	if len(words) == 1 {
		query.Set("set", words[0])
	}
	text, err := instance.ControlFor(levelTime, "level", query)
	if errors.Is(err, instance.ErrNoControl) {
		fmt.Fprintln(errOut, i18n.T("level.not_running", nil))
		return 1
	}
	return tell(out, errOut, text, err)
}

// startLevel sets the level at the start of a server. After it, nobody reads the
// level from the file again: only the owner's click or command changes it.
// With until, it is a level for a limited time that a switch of the project has cut.
func startLevel(rt *runtime.Runtime, name string, until time.Time) {
	if name == "" { // Settings that were made just now and not read from the file.
		return
	}
	level, err := runtime.ParseLevel(name)
	left := time.Duration(0)
	if !until.IsZero() && level == runtime.Build {
		if left = time.Until(until); left <= 0 {
			level, left = runtime.Look, 0
		}
	}
	if err == nil {
		err = rt.SetLevel(level, left)
	}
	if err != nil { // The settings are checked, so this is a bug. Less is safer.
		fmt.Fprintln(os.Stderr, "Warning:", err)
		_ = rt.SetLevel(runtime.Look, 0)
	}
}
