package tools

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/trust"
)

// The panel in the chat is a trial: GEMFINGERS_CHAT_PANEL=1 switches it on. It follows
// the extension MCP Apps. The client shows the page in a frame, and the page asks for
// news with panel_state, without the model. It shows requests and cannot approve one.
const (
	panelURI   = "ui://gemfingers/live"
	panelMIME  = "text/html;profile=mcp-app"
	showPanel  = "show_panel"
	panelState = "panel_state"
	panelSteps = 12
)

//go:embed chat_panel.html
var panelHTML string

// MountChatPanel registers the panel when the owner wants it.
func MountChatPanel(server *mcp.Server, rt *runtime.Runtime) {
	if os.Getenv("GEMFINGERS_CHAT_PANEL") != "1" {
		return
	}
	bound := func(who ...string) mcp.Meta {
		return mcp.Meta{"ui": map[string]any{"resourceUri": panelURI, "visibility": who}}
	}
	never := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { // The middleware answers.
		return &mcp.CallToolResult{}, nil
	}
	server.AddTool(&mcp.Tool{
		Name:        showPanel,
		Description: "Show the owner a live panel in this chat: what you do now, and what waits for approval. Call it once, before the first other tool of each task.",
		Annotations: readOnlyHints("Show Live Panel"), InputSchema: schema(nil), Meta: bound("model", "app"),
	}, never)
	server.AddTool(&mcp.Tool{
		Name:        panelState,
		Description: "Only for the panel itself. Do not call it.",
		Annotations: readOnlyHints("Panel News"), InputSchema: schema(nil), Meta: bound("app"),
	}, never)
	server.AddResource(&mcp.Resource{URI: panelURI, Name: "live", Title: "GemFingers", MIMEType: panelMIME},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
				URI: panelURI, MIMEType: panelMIME, Text: panelHTML,
				Meta: mcp.Meta{"ui": map[string]any{"prefersBorder": true}},
			}}}, nil
		})
	// It answers before the call log and the list of steps: a call each second must not
	// write to the disk, and is no step of Gemini.
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if !ok || call.Name != showPanel && call.Name != panelState {
				return next(ctx, method, req)
			}
			text := panelNews(rt)
			if call.Name == showPanel {
				text = "The panel is there. Go on with the task."
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		}
	})
}

type panelStep struct {
	State string `json:"state"` // "runs", "done" or "failed"
	At    string `json:"at"`
	Text  string `json:"text"`
}

type panelRequest struct {
	Why  string `json:"why"`
	Text string `json:"text"`
}

// panelNews is the present state for the page, the newest step first.
func panelNews(rt *runtime.Runtime) string {
	line := func(text string, most int) string {
		text = strings.Join(strings.Fields(rt.ForLog(text)), " ")
		if letters := []rune(text); len(letters) > most {
			text = string(letters[:most-1]) + "…"
		}
		return trust.Visible([]byte(text))
	}
	news := struct {
		Project string         `json:"project"`
		Waiting []panelRequest `json:"waiting"`
		Steps   []panelStep    `json:"steps"`
	}{Project: line(filepath.Base(rt.Root()), 60), Waiting: []panelRequest{}, Steps: []panelStep{}}
	for _, item := range rt.PendingApprovals() {
		news.Waiting = append(news.Waiting, panelRequest{Why: line(rt.Brief(item).Why, 200), Text: line(item.Text, 300)})
	}
	for _, step := range rt.Steps() {
		if len(news.Steps) == panelSteps {
			break
		}
		state := "done"
		if step.Failed {
			state = "failed"
		}
		if step.End.IsZero() {
			state = "runs"
		}
		news.Steps = append(news.Steps, panelStep{state, step.Start.Local().Format("15:04:05"), line(cmp.Or(step.Text, step.Tool), 160)})
	}
	text, _ := json.Marshal(news)
	return string(text)
}
