package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/toolerr"
)

// RoleIn is the input for role.
type RoleIn struct {
	Action string `json:"Action"`
	Name   string `json:"Name,omitempty"`
	Text   string `json:"Text,omitempty"`
}

func mountRoleTool(server *mcp.Server, rt *runtime.Runtime) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "role",
		Description: "Work in a role: a text that the owner has accepted. The server enforces its level, tools, and folders. The other lines are for you to follow. A role holds for every chat until leave. Use one when the owner names it or its \"use when\" fits.",
		Annotations: writeHints("Role", false, false),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "draft sends the owner a new role or a new text for one. use and leave need his click when they allow more than the active role.", []string{"list", "show", "draft", "use", "leave"}},
			prop{"Name", "string", "For show and use."},
			prop{"Text", "string", "For draft, one line each, only the first three are required: \"name: a-z0-9-\", \"use when: ...\", \"level: look|build|wide\", \"tools: read_file, ...\", \"folders: src, ...\" (changes only there), \"do not change: ...\", \"checks: ...\", \"complete when: ...\", \"rules:\" and up to 10 lines \"- ...\". At most 4 KB."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RoleIn) (*mcp.CallToolResult, any, error) {
		sid := begin(ctx, rt, req, in)
		text, err := UseRoles(rt, sid, in)
		if err != nil {
			return nil, nil, err
		}
		return textResult(ctx, rt, sid, "", "role", text), nil, nil
	})
}

// UseRoles lists, shows, drafts, starts, or ends a role.
func UseRoles(rt *runtime.Runtime, sessionID string, in RoleIn) (string, error) {
	switch in.Action {
	case "list":
		return listRoles(rt), nil
	case "show":
		r, err := rt.Role(in.Name)
		if err != nil {
			return "", err
		}
		return r.Text, nil
	case "draft":
		return rt.DraftRole(sessionID, in.Text)
	case "use":
		return rt.UseRole(sessionID, in.Name)
	case "leave":
		return rt.LeaveRole(sessionID)
	default:
		return "", toolerr.Newf("unknown Action %q; use list, show, draft, use, or leave", in.Action)
	}
}

func listRoles(rt *runtime.Runtime) string {
	var out strings.Builder
	active, _ := rt.ActiveRole()
	for _, r := range rt.Roles() {
		mark := ""
		if r.Name == active.Name {
			mark = " (active)"
		}
		fmt.Fprintf(&out, "%s%s: use when %s\n", r.Name, mark, r.UseWhen)
	}
	if out.Len() == 0 {
		out.WriteString("The owner has not accepted a role yet.\n")
	}
	for _, item := range rt.PendingApprovals() {
		if item.IsDraft() {
			name, _, _ := strings.Cut(item.Text, "\n")
			fmt.Fprintf(&out, "Waits for the owner, request %s: a draft, %s\n", item.ID, name)
		}
	}
	return out.String()
}
