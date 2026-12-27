package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// Dispatch runs one tool from a raw argument map.
func Dispatch(rt *runtime.Runtime, sessionID, name string, args map[string]any) (string, error) {
	reply, err := DispatchReply(context.Background(), rt, sessionID, name, args)
	return reply.Text, err
}

// DispatchReply is Dispatch with all that a script gets. Code Mode uses this path,
// with a ctx from runtime.InScript.
func DispatchReply(ctx context.Context, rt *runtime.Runtime, sessionID, name string, args map[string]any) (reply codemode.Reply, err error) {
	logged := argsForLog(rt, sessionID, name, args)
	defer func() {
		out := reply.Text
		if err != nil {
			out = err.Error()
		}
		rt.Record(sessionID, name, fmt.Sprint(logged), out, err != nil)
	}()
	// A script can turn a text around, and then no later filter knows a value in it.
	values := secretValues(rt)
	values.Refresh()
	defer func() {
		reply.Text = values.Net(reply.Text)
		if reply.Plain != nil {
			plain := values.Net(*reply.Plain)
			reply.Plain = &plain
		}
		if err != nil {
			err = toolerr.New(values.Net(err.Error()))
		}
	}()
	raw, err := scriptArgs(name, args)
	if err != nil {
		return reply, err
	}
	if err := checkArgs(name, raw); err != nil {
		return reply, err
	}
	if err := rt.MayUse(name); err != nil { // At each call: the level can change while a script runs.
		return reply, err
	}
	reply.Text, err = runTool(ctx, rt, sessionID, name, raw, &reply.Plain)
	return reply, err
}

// runTool sets plain when the tool reads a text file.
func runTool(ctx context.Context, rt *runtime.Runtime, sessionID, name string, raw json.RawMessage, plain **string) (string, error) {
	switch name {
	case "read_file":
		return call(raw, func(in ReadFileIn) (string, error) {
			result, err := ReadFile(rt, sessionID, in)
			*plain = result.Plain
			return result.Text, err
		})
	case "write_file":
		return call(raw, func(in WriteFileIn) (string, error) { return writeFile(ctx, rt, sessionID, in) })
	case "edit_file":
		return call(raw, func(in EditFileIn) (string, error) { return editFile(ctx, rt, sessionID, in) })
	case "list_dir":
		return call(raw, func(in PathIn) (string, error) { return ListDir(rt, in.Path) })
	case "grep_search":
		return call(raw, func(in GrepIn) (string, error) { return Grep(rt, in) })
	case "find_by_name":
		return call(raw, func(in FindIn) (string, error) { return Find(rt, in) })
	case "code_outline":
		return call(raw, func(in OutlineIn) (string, error) { return CodeOutline(rt, in) })
	case "git_history":
		return call(raw, func(in HistoryIn) (string, error) { return GitHistory(context.Background(), rt, in) })
	case "manage_plan":
		return call(raw, func(in PlanIn) (string, error) { return ManagePlan(rt, in) })
	case "role":
		return call(raw, func(in RoleIn) (string, error) { return UseRoles(rt, sessionID, in) })
	case "run_command":
		return call(raw, func(in RunIn) (string, error) { return RunContext(ctx, rt, sessionID, in) })
	case "check":
		return call(raw, func(in CheckIn) (string, error) { return CheckContext(ctx, rt, sessionID, in) })
	case "manage_task":
		return call(raw, func(in ManageIn) (string, error) { return ManageContext(ctx, rt, sessionID, in) })
	default:
		return "", toolerr.Newf("unknown tool %s", name)
	}
}

// mayHoldAnswer is true for manage_task and for a name that is no tool of this
// server: a client can take send_input for one.
func mayHoldAnswer(name string) bool { return name == "manage_task" || !IsTool(name) }

// argsForLog returns the arguments as the logs may keep them: without the answer
// to a question for a password. The answer can also stand under a wrong name.
func argsForLog(rt *runtime.Runtime, sessionID, name string, args map[string]any) map[string]any {
	if !mayHoldAnswer(name) {
		return args
	}
	id, _ := args["TaskId"].(string)
	logged := maps.Clone(args)
	for key, value := range args {
		if key != "Action" && key != "TaskId" && value != nil {
			logged[key] = rt.InputForLog(rt.Session(sessionID), id, fmt.Sprint(value))
		}
	}
	return logged
}

// scriptArgs encodes the arguments of a script call. It relaxes the published
// schema where a script loses nothing: run_command's hints get defaults.
func scriptArgs(name string, args map[string]any) (json.RawMessage, error) {
	full := map[string]any{}
	if name == "run_command" {
		full["toolSummary"], full["WaitMsBeforeAsync"] = "", 5000
	}
	maps.Copy(full, args)
	return json.Marshal(full)
}

func call[In any](raw json.RawMessage, tool func(In) (string, error)) (string, error) {
	var in In
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", toolerr.New(err.Error())
	}
	return tool(in)
}
