package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// argSchema is the part of a published input schema that calls are checked against.
type argSchema struct {
	Type       string               `json:"type"`
	Properties map[string]argSchema `json:"properties"`
	Required   []string             `json:"required"`
	Items      *argSchema           `json:"items"`
}

// publishedArgs reads the input schemas back from the tool list that clients
// see, so there is no second list to keep in step. The scratch server only
// answers the list request; no tool runs on it.
var publishedArgs func() map[string]argSchema

func init() { publishedArgs = sync.OnceValue(readPublishedArgs) } // Set here because Mount refers back to it.

func readPublishedArgs() map[string]argSchema {
	server := mcp.NewServer(&mcp.Implementation{Name: "schemas"}, nil)
	Mount(server, nil, nil)
	MountCode(server, nil, nil)
	ctx := context.Background()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	must(server.Connect(ctx, serverSide, nil))
	session := must(mcp.NewClient(&mcp.Implementation{Name: "schemas"}, nil).Connect(ctx, clientSide, nil))
	defer session.Close()
	out := map[string]argSchema{}
	for _, tool := range must(session.ListTools(ctx, nil)).Tools {
		var s argSchema
		if err := json.Unmarshal(must(json.Marshal(tool.InputSchema)), &s); err != nil {
			panic(err)
		}
		out[tool.Name] = s
	}
	return out
}

// IsTool reports whether this server has a tool with this name.
func IsTool(name string) bool {
	_, ok := publishedArgs()[name]
	return ok
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// checkArgs refuses a call with unknown, missing, or wrongly typed arguments.
// A silent default is dangerous here: an empty Content erases a file.
func checkArgs(tool string, raw json.RawMessage) error {
	schema, ok := publishedArgs()[tool]
	if !ok {
		if text := removed[tool]; text != "" {
			return toolerr.New(text)
		}
		return nil // The caller reports an unknown tool.
	}
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	problems := schema.check("", raw)
	if len(problems) == 0 {
		return nil
	}
	return toolerr.Newf("%s did not run: %s. Its arguments are: %s. Fix the names and call it again.",
		tool, strings.Join(problems, "; "), schema.describe())
}

// check compares one JSON value with the schema. at names the value in messages.
func (s argSchema) check(at string, raw json.RawMessage) []string {
	name := at
	if name == "" {
		name = "The arguments"
	}
	if got := jsonType(raw); s.Type != "" && got != s.Type && (s.Type != "number" || got != "integer") {
		return []string{fmt.Sprintf("%s must be %s, not %s", name, article(s.Type), article(got))}
	}
	var problems []string
	switch s.Type {
	case "array":
		var items []json.RawMessage
		if s.Items != nil && json.Unmarshal(raw, &items) == nil {
			for i, item := range items {
				problems = append(problems, s.Items.check(at+"["+strconv.Itoa(i)+"]", item)...)
			}
		}
	case "object":
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return []string{err.Error()}
		}
		where := ""
		if at != "" {
			where = " in " + at
			at += "."
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			prop, known := s.Properties[key]
			switch {
			case !known:
				problem := fmt.Sprintf("unknown argument %q%s", key, where)
				if near := closest(key, slices.Sorted(maps.Keys(s.Properties))); near != "" {
					problem += fmt.Sprintf(" (did you mean %q?)", near)
				}
				problems = append(problems, problem)
			case string(fields[key]) == "null":
				delete(fields, key)
			default:
				problems = append(problems, prop.check(at+key, fields[key])...)
			}
		}
		for _, key := range s.Required {
			if _, ok := fields[key]; !ok {
				problems = append(problems, fmt.Sprintf("missing required argument %q%s", key, where))
			}
		}
	}
	return problems
}

func (s argSchema) describe() string {
	var names []string
	for _, name := range s.Required {
		names = append(names, name+" (required)")
	}
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		if !slices.Contains(s.Required, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

func jsonType(raw json.RawMessage) string {
	switch text := strings.TrimSpace(string(raw)); {
	case strings.HasPrefix(text, `"`):
		return "string"
	case strings.HasPrefix(text, "{"):
		return "object"
	case strings.HasPrefix(text, "["):
		return "array"
	case text == "true" || text == "false":
		return "boolean"
	case text == "null":
		return "null"
	case strings.ContainsAny(text, ".eE"):
		return "number"
	default:
		return "integer"
	}
}

func article(typ string) string {
	switch typ {
	case "integer", "object", "array":
		return "an " + typ
	case "null":
		return typ
	default:
		return "a " + typ
	}
}

// closest returns the candidate that name most likely stands for, or "".
func closest(name string, candidates []string) string {
	plain := func(s string) string { return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(s)) }
	want, best, bestCost := plain(name), "", 3
	for _, candidate := range candidates {
		have := plain(candidate)
		cost := editDistance(want, have)
		if cost > 0 && (strings.Contains(want, have) || strings.Contains(have, want)) {
			cost = 1
		}
		if cost < bestCost {
			best, bestCost = candidate, cost
		}
	}
	return best
}

func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := diagonal
			if a[i] != b[j] {
				cost = 1 + min(diagonal, row[j], row[j+1])
			}
			diagonal, row[j+1] = row[j+1], cost
		}
	}
	return row[len(b)]
}

type clientCallKey struct{}

// clientCall is in the context of a call that a client made, so parallel calls of
// one session do not mix. args is what the call log shows as its arguments.
type clientCall struct {
	args  any
	began time.Time
}

// begin binds the session and keeps the decoded arguments for the call log. In the
// text of the client, a long Content can stand before the Path, and an escaped
// letter can hide a secret from the filter.
func begin(ctx context.Context, rt *runtime.Runtime, req *mcp.CallToolRequest, in any) string {
	if call, ok := ctx.Value(clientCallKey{}).(*clientCall); ok {
		call.args = in
	}
	return bindSession(rt, req)
}

// logCalls writes one row for each call of a client, with its time and the size of
// the answer. It is the outermost part of this package, so it also sees what the
// others add, a refused call, and an unknown name. It sees no call of a script.
func logCalls(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			start := time.Now()
			sid := bindSession(rt, call)
			// Before the call: after it, the task no longer waits for a password.
			row := &clientCall{args: rawArgsForLog(rt, sid, call), began: start}
			defer func() { // Also after a bug in the tool.
				took := time.Since(start)
				text, size, failed := answerForLog(result, err)
				rt.RecordClientCall(sid, call.Params.Name, argText(row.args), text, failed, took, size)
			}()
			return next(context.WithValue(ctx, clientCallKey{}, row), method, req)
		}
	}
}

// answerForLog returns the text of an answer and the size of all its parts.
func answerForLog(result mcp.Result, err error) (text string, size int, failed bool) {
	if err != nil {
		return err.Error(), len(err.Error()), true
	}
	answer, _ := result.(*mcp.CallToolResult)
	if answer == nil { // The server writes the answer to a bug outside of this package.
		return "The tool stopped because of a bug.", 0, true
	}
	var texts []string
	for _, item := range answer.Content {
		switch part := item.(type) {
		case *mcp.TextContent:
			texts = append(texts, part.Text)
			size += len(part.Text)
		case *mcp.ImageContent:
			size += len(part.Data)
		}
	}
	return strings.Join(texts, "\n\n"), size, answer.IsError
}

// rawArgsForLog is argsForLog for a call as the client sent it.
func rawArgsForLog(rt *runtime.Runtime, sessionID string, call *mcp.CallToolRequest) any {
	var args map[string]any
	if !mayHoldAnswer(call.Params.Name) || json.Unmarshal(call.Params.Arguments, &args) != nil {
		return call.Params.Arguments
	}
	return argsForLog(rt, sessionID, call.Params.Name, args)
}

// adviseOneStep adds the advice of runtime.StartCall to the answer of a read. It
// sees every call of a client, but none that a script makes.
func adviseOneStep(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			end := rt.StartCall(bindSession(rt, call), singleRead(call.Params))
			var answer *mcp.CallToolResult
			defer func() { // Also after a bug in the tool, or the call would count as running for ever.
				if advice := end(answer != nil && !answer.IsError); advice != "" {
					answer.Content = append(answer.Content, &mcp.TextContent{Text: advice})
				}
			}()
			result, err := next(ctx, method, req)
			if err == nil {
				answer, _ = result.(*mcp.CallToolResult)
			}
			return result, err
		}
	}
}

// singleRead reports whether a call only looks at one thing in the workspace.
func singleRead(call *mcp.CallToolParamsRaw) bool {
	switch call.Name {
	case "read_file":
		var in ReadFileIn
		return json.Unmarshal(call.Arguments, &in) != nil || in.Paths == nil
	case "grep_search", "find_by_name", "list_dir", "code_outline":
		return true
	}
	return false
}

// refuseBadArgs applies checkArgs to normal MCP calls, and then the gate for the
// level and the role. The SDK checks required names and types itself, but it
// accepts unknown names without a word.
func refuseBadArgs(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok {
				return next(ctx, method, req)
			}
			err := checkArgs(call.Params.Name, call.Params.Arguments)
			if err == nil {
				err = rt.MayUse(call.Params.Name)
			}
			if err != nil {
				refused := &mcp.CallToolResult{}
				refused.SetError(err)
				return refused, nil
			}
			return next(ctx, method, req)
		}
	}
}
