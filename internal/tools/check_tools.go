package tools

import (
	"context"
	"fmt"
	goruntime "runtime"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/check"
	"gemfingers/internal/config"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// maxTestCache is how large the build cache of a workspace may be when a check
// starts. Tests lower it.
var maxTestCache int64 = 1 << 30

// CheckIn is the input for check.
type CheckIn struct {
	All bool `json:"All,omitempty"`
}

func mountCheckTool(server *mcp.Server, rt *runtime.Runtime) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "check",
		Description: "Run the project's own tests for the files that changed since the tests last passed. The first line is \"Check result:\" and one of: no failures, failures, tests did not start, no tests found, not known. Prefer this over run_command for tests: it finds the test command, shows only the failures, and keeps the \"Checks:\" line in other results up to date.",
		Annotations: writeHints("Run Tests", false, true),
		InputSchema: schema(nil,
			prop{"All", "boolean", "Run all tests, not only those for the changed files. Slower: use it when shared code changed or the owner asks."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CheckIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		same := runtime.Call{Tool: "check", Text: argText(in), Join: true}
		text, err := rt.Once(ctx, sid, same, func(ctx context.Context) (string, error) { return CheckContext(ctx, rt, sid, in) })
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "check", text), nil, nil
	})
}

// Check runs the tests for the changed files.
func Check(rt *runtime.Runtime, sessionID string, in CheckIn) (string, error) {
	return CheckContext(context.Background(), rt, sessionID, in)
}

// CheckContext is Check with a context. The tests run as a command does: with an
// approval, a checkpoint, the sandbox, the watch, and as a task when they are slow.
func CheckContext(ctx context.Context, rt *runtime.Runtime, sessionID string, in CheckIn) (string, error) {
	if goruntime.GOOS == "windows" { // A child process there gets no file 3 for the report.
		return "", toolerr.New("check needs macOS or Linux. Use run_command for the tests.")
	}
	x, text, err := check.For(rt.Root()).Next(in.All, check.Setup{Owner: checkCommand(), Python: rt.NewestPython()})
	if err != nil || x == nil {
		return text, err
	}
	cache := rt.BuildCache()
	before := check.CacheSize(cache)
	if before > maxTestCache {
		return fmt.Sprintf("Check result: tests did not start\nThe build cache of this workspace has %d MB, and a check starts only below %d MB, so that tests do not fill the disk. Empty it with run_command: go clean -cache. The folder is %s", before>>20, maxTestCache>>20, cache), nil
	}
	x.Wrote = func() int64 { return check.CacheSize(cache) - before }
	return runtime.RunCommandWith(ctx, rt, rt.Session(sessionID), x.Command, runtime.CommandOptions{
		WaitMs: 501, // Over 500, the server waits as long as for other commands.
		Check: &runtime.Check{
			Label: x.Label, Report: x, Limit: check.Limit, Begin: x.Begin, Abort: x.Abort,
			Result: func(end runtime.End) string { return x.Finish(check.End(end), rt.HidePart) },
		},
	})
}

// checkCommand is the command that the owner set for the tests. It is read each
// time, so a change needs no new start of the server.
func checkCommand() string {
	cfg, err := config.Load()
	if err != nil {
		return ""
	}
	return cfg.CheckCommand
}

// checksLine is the line about the tests for the result of a tool. Reading tools
// never get it. After a file change it comes only when it is new. A call of Gemini
// on the web does without it when its time is over.
func checksLine(ctx context.Context, rt *runtime.Runtime, sessionID, name string) string {
	onlyNew := true
	switch name {
	case "run_command", "execute":
		onlyNew = false
	case "edit_file", "write_file", "manage_task", "checkpoints":
	default:
		return ""
	}
	if call, ok := ctx.Value(clientCallKey{}).(*clientCall); ok {
		if web, _ := rt.WebApproval(); web {
			var stop context.CancelFunc
			ctx, stop = context.WithDeadline(ctx, call.began.Add(time.Duration(rt.HoldMs+runtime.AfterHoldMs)*time.Millisecond))
			defer stop()
		}
	}
	line := check.For(rt.Root()).Line(ctx, sessionID, onlyNew, checkCommand)
	if line == "" {
		return ""
	}
	return "\n\n" + line
}
