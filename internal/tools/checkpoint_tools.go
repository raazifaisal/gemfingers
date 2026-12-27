package tools

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/check"
	"gemfingers/internal/checkpoint"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
	"gemfingers/internal/watchlist"
)

const maxListed = 30

// CheckpointsIn is the input for checkpoints.
type CheckpointsIn struct {
	Action    string   `json:"Action"`
	ID        int      `json:"Id,omitempty"`
	Paths     []string `json:"Paths,omitempty"`
	DeleteNew bool     `json:"DeleteNew,omitempty"`
}

func mountCheckpointTool(server *mcp.Server, rt *runtime.Runtime) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "checkpoints",
		Description: "Undo changes in the workspace. The server saves the files before every file change and every command. list shows the checkpoints and what they cannot hold (most ignored files, files over 5 MB, dependency folders). diff compares a checkpoint with the files as they are now. restore puts files back: it replaces their present content, and first makes a new checkpoint so that the restore can be undone.",
		Annotations: writeHints("Undo With Checkpoints", true, false),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "Operation to perform.", []string{"list", "diff", "restore"}},
			prop{"Id", "integer", "Checkpoint number from list. Required for diff and restore."},
			rawProp{name: "Paths", def: map[string]any{
				"type":        "array",
				"description": "Files or folders to compare or restore. Leave out for the whole workspace. Name \".git\" to bring back the Git history.",
				"items":       map[string]any{"type": "string"},
			}},
			prop{"DeleteNew", "boolean", "With restore: also delete files that did not exist at the checkpoint. Without it they stay and are listed."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in CheckpointsIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := Checkpoints(rt, in, false)
		if in.Action == "restore" { // Also after an error: a part can be back.
			rt.Changed(ctx, sid)
		}
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "checkpoints", text), nil, nil
	})
}

// Checkpoints lists, compares, or restores saved states of the workspace. With
// owner, the call comes from the command line, in a process of its own. Dangerous
// Git settings that a restore brings back are removed in both cases, unless the
// owner has accepted them.
func Checkpoints(rt *runtime.Runtime, in CheckpointsIn, owner bool) (string, error) {
	store := checkpoint.Open(rt.Root())
	if (in.Action == "diff" || in.Action == "restore") && in.ID == 0 {
		return "", toolerr.Newf("Id is required for Action %s. Call checkpoints with Action \"list\" to see the numbers.", in.Action)
	}
	switch in.Action {
	case "list":
		list, skipped, err := store.List()
		if err != nil {
			return "", err
		}
		return checkpoint.Overview(rt.Root(), list, skipped, maxListed), nil
	case "diff":
		if !owner {
			return store.DiffHidden(in.ID, in.Paths, secretValues(rt))
		}
		return store.Diff(in.ID, in.Paths)
	case "restore":
		if !owner {
			end, err := rt.Change("checkpoints.restore", in.Paths...)
			if err != nil {
				return "", err
			}
			defer end()
		}
		running := len(rt.RunningTasks())
		watch := watchlist.For(rt.Root())
		if !owner {
			check.For(rt.Root()).Before()
		}
		watch.Before(running > 0)
		result, err := store.Restore(checkpoint.Options{ID: in.ID, Paths: in.Paths, DeleteNew: in.DeleteNew})
		after := watch.AfterRestore
		if owner {
			after = watch.AfterOwner
		}
		note := secretValues(rt).Note(after())
		if err != nil {
			return "", err
		}
		text := result.String()
		if running > 0 {
			text += fmt.Sprintf("%d background command(s) are still running and can change files again. Look at them with manage_task.\n", running)
		}
		return withNote(text, note), nil
	default:
		return "", toolerr.Newf("unknown Action %q; use list, diff, or restore", in.Action)
	}
}

func withNote(text, note string) string {
	if note == "" {
		return text
	}
	return text + "\n" + note
}
