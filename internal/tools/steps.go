package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// showLive lets the owner see each call from its beginning, and not only its end in the
// log. It costs no time: nothing is written.
func showLive(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			text, why, command := stepText(rt, call.Params)
			end := rt.BeginStep(call.Params.Name, text, why, command)
			failed := true
			defer func() { end(failed) }() // Also after a bug in the tool.
			result, err = next(ctx, method, req)
			if answer, ok := result.(*mcp.CallToolResult); ok && err == nil && answer != nil {
				failed = answer.IsError
			}
			return result, err
		}
	}
}

// stepText says in a few words what a call does. why is what Gemini says about it, and
// command is the whole command.
func stepText(rt *runtime.Runtime, call *mcp.CallToolParamsRaw) (about, why, command string) {
	var args map[string]any
	if json.Unmarshal(call.Arguments, &args) != nil {
		return "", "", ""
	}
	text := func(key string) string {
		value, _ := args[key].(string)
		return strings.TrimSpace(value)
	}
	path := func(name string) string {
		if short, err := filepath.Rel(rt.Root(), name); err == nil && filepath.IsAbs(name) && filepath.IsLocal(short) {
			return short
		}
		return name
	}
	if mayHoldAnswer(call.Name) { // Nothing else: it can be a password.
		if call.Name != "manage_task" {
			return "", "", ""
		}
		return strings.TrimSpace(text("Action") + " " + text("TaskId")), "", ""
	}
	var parts []string
	for _, key := range []string{"toolSummary", "Action", "CommandLine", "Query", "Pattern", "Name", "Project"} {
		if value := text(key); value != "" {
			parts = append(parts, value)
		}
	}
	if one := text("Path"); one != "" {
		parts = append(parts, path(one))
	}
	if list, ok := args["Paths"].([]any); ok && len(list) > 0 {
		first, _ := list[0].(string)
		if parts = append(parts, path(first)); len(list) > 1 {
			parts = append(parts, "+"+strconv.Itoa(len(list)-1))
		}
	}
	command, _ = args["CommandLine"].(string)
	return strings.Join(parts, " · "), text("toolSummary"), command
}
