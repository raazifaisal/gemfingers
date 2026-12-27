package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

func TestThePanelInTheChat(t *testing.T) {
	if list, _ := json.Marshal(listTools(t, runtime.New(1000, t.TempDir()))); strings.Contains(string(list), "panel") {
		t.Fatal("the trial is on by itself")
	}
	t.Setenv("GEMFINGERS_CHAT_PANEL", "1")
	rt := runtime.New(1000, t.TempDir())
	clientSide, serverSide := mcp.NewInMemoryTransports()
	go func() { _ = New(rt, true, "", 0).Run(t.Context(), serverSide) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(list.Tools)
	for _, want := range []string{`"resourceUri":"ui://gemfingers/live"`, `"visibility":["app"]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the list of tools has no %s", want)
		}
	}
	page, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "ui://gemfingers/live"})
	if err != nil || len(page.Contents) != 1 || page.Contents[0].MIMEType != "text/html;profile=mcp-app" || !strings.Contains(page.Contents[0].Text, "panel_state") {
		t.Fatalf("the page: %+v %v", page, err)
	}
	call := func(name string) string {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	call("show_panel")
	end := rt.BeginStep("run_command", "Clean <b>up</b>", "Clean up", "rm -rf demo")
	defer end(false)
	rt.RequestKind("s", runtime.KindCommand, "rm -rf demo", "a reason")
	var news struct {
		Waiting []struct{ Why, Text string }
		Steps   []struct{ State, Text string }
	}
	if err := json.Unmarshal([]byte(call("panel_state")), &news); err != nil {
		t.Fatal(err)
	}
	if len(news.Waiting) != 1 || news.Waiting[0].Why != "Clean up" || len(news.Steps) != 1 || news.Steps[0].State != "runs" {
		t.Errorf("the news: %+v", news) // And its own calls are no steps.
	}
}
