package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
)

type executeIn struct {
	Code    string `json:"code"`
	YieldMs *int   `json:"yield_time_ms,omitempty"`
}

// MountCode registers execute.
func MountCode(server *mcp.Server, rt *runtime.Runtime, mgr *codemode.Manager) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "execute",
		Description: "Run a script that awaits this server's tools.*. For three or more steps of reading and searching, send ONE script with await gather([...]): a step costs seconds, a call milliseconds.",
		Annotations: writeHints("Execute Code Mode Script", false, true),
		InputSchema: schema([]string{"code"},
			prop{"code", "string", "Async Python-subset body. await tools.* returns {'text': str, 'isError': bool}; read_file with Path adds 'plain', the text without header and line numbers. mem.set/get/keys/delete/clear keep data on the server."},
			prop{"yield_time_ms", "integer", "How long to wait for the result. After that, the answer is an execution_id for manage_task."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in executeIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		owner := claimOwner(rt, req)
		same := runtime.Call{Tool: "execute", Text: in.Code, Join: true}
		text, err := rt.Once(ctx, sid, same, func(ctx context.Context) (string, error) {
			inside := runtime.InScript(ctx)
			return mgr.StartContext(ctx, rt, sid, in.Code, yieldOf(rt, in.YieldMs), func(session, name string, args map[string]any) (codemode.Reply, error) {
				rt.Session(session, owner)
				return DispatchReply(inside, rt, session, name, args)
			})
		})
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "execute", text), nil, nil
	})
}

func yieldOf(rt *runtime.Runtime, value *int) int {
	if value == nil {
		return rt.HoldMs
	}
	n := *value
	if n < 200 {
		n = 200
	}
	if n > rt.HoldMs {
		return rt.HoldMs
	}
	return n
}

// JSON is a helper so callers can parse execute snapshots.
func JSON(text string) map[string]any {
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out
}
