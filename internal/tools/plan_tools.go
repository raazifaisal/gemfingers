package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// PlanIn is the input for manage_plan.
type PlanIn struct {
	Action   string             `json:"Action"`
	Goal     string             `json:"Goal,omitempty"`
	Steps    []runtime.PlanStep `json:"Steps,omitempty"`
	Findings []string           `json:"Findings,omitempty"`
	Note     string             `json:"Note,omitempty"`
}

func mountPlanTool(server *mcp.Server, rt *runtime.Runtime) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "manage_plan",
		Description: "Keep the plan of the work and a note for the next chat. Both stay on the owner's Mac after a restart, and workspace_context shows them. Use it for tasks with many steps, and write the note before a chat ends.",
		Annotations: writeHints("Manage Plan and Note", true, false),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "set replaces Goal, Steps, and Findings together. The Note is separate: each stays when you send only the other. clear deletes both.", []string{"set", "get", "clear"}},
			prop{"Goal", "string", "The goal in one line."},
			rawProp{
				name: "Steps",
				def: map[string]any{
					"type":        "array",
					"description": "All steps in order.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"Title", "Status"},
						"properties": map[string]any{
							"Title": map[string]any{"type": "string", "description": "What to do."},
							"Status": map[string]any{
								"type": "string",
								"enum": []string{"pending", "in_progress", "done", "skipped", "failed"},
							},
							"Note": map[string]any{"type": "string", "description": "Progress or result."},
						},
					},
				},
			},
			rawProp{
				name: "Findings",
				def: map[string]any{
					"type":        "array",
					"description": "Short facts to remember.",
					"items":       map[string]any{"type": "string"},
				},
			},
			prop{"Note", "string", "For the next chat: purpose, work that is done, next step. At most 2 KB."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PlanIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := ManagePlan(rt, in)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "manage_plan", text), nil, nil
	})
}

// markedPlan is a plan for Gemini. Each answer names the origin of the text: a set
// that changes only one part shows the other part of an earlier chat too.
func markedPlan(plan runtime.Plan) (string, error) {
	b, err := json.Marshal(struct {
		About string `json:"aboutPlanAndNote"`
		runtime.Plan
	}{aboutPlan, plan})
	return string(b), err
}

// ManagePlan updates, reads, or clears the plan and the note of the workspace.
func ManagePlan(rt *runtime.Runtime, in PlanIn) (string, error) {
	if rt == nil {
		return "", toolerr.New("runtime unavailable")
	}
	switch strings.ToLower(strings.TrimSpace(in.Action)) {
	case "set":
		plan, err := rt.PlanSet(in.Goal, in.Steps, in.Findings, in.Note)
		if err != nil {
			return "", err
		}
		return markedPlan(plan)
	case "get":
		plan, ok := rt.PlanGet()
		if !ok {
			return `{"active":false}`, nil
		}
		return markedPlan(plan)
	case "clear":
		had, err := rt.PlanClear()
		if err != nil {
			return "", err
		}
		if had {
			return "Deleted the plan and the note", nil
		}
		return "There is no plan", nil
	default:
		return "", toolerr.New("Action must be set, get, or clear")
	}
}
