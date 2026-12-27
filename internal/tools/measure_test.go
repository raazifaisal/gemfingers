package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/codemode"
	"gemfingers/internal/runtime"
)

func TestMain(m *testing.M) {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	os.Exit(m.Run())
}

// logRow is a row of the call log. A row of a client call has MS and Bytes.
type logRow struct {
	TS, Tool, Args, Output string
	IsError                bool
	MS                     *float64
	Bytes                  *int
}

// logged is a runtime with a call log, a client, and the rows that came since the last look.
func logged(t *testing.T) (*runtime.Runtime, string, *mcp.ClientSession, func() []logRow) {
	t.Helper()
	rt, ws := protected(t)
	log, seen := filepath.Join(t.TempDir(), "audit.jsonl"), 0
	rt.SetAuditLog(log)
	return rt, ws, connect(t, rt), func() (rows []logRow) {
		t.Helper()
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(raw[seen:])) {
			var row logRow
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		seen = len(raw)
		return rows
	}
}

// Every call of a client has one row with its time and the size of the answer as
// the client got it. The calls inside of it have a row without them.
func TestOneMeasuredRowForEachClientCall(t *testing.T) {
	_, ws, client, rows := logged(t)
	at := func(name string) string { return filepath.Join(ws, name) }
	var paths []string
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		paths = append(paths, at(name))
		write(t, at(name), "text of "+name+"\n")
	}
	write(t, at("long.txt"), strings.Repeat("a long line with some words\n", 300))
	write(t, at("p.gif"), "GIF89a"+strings.Repeat(".", 3000))
	script := fmt.Sprintf("r = await gather([tools.read_file({'Path': p}) for p in %s])\nreturn len(r)", must(json.Marshal(paths)))
	hostile := "<b>" + strings.Repeat("x", 5000)
	for name, call := range map[string]struct {
		tool   string
		args   map[string]any
		inner  int
		failed bool
	}{
		"three files":      {"read_file", map[string]any{"Paths": paths}, 3, false},
		"a script":         {"execute", map[string]any{"code": script}, 3, false},
		"a long answer":    {"read_file", map[string]any{"Path": at("long.txt")}, 0, false},
		"an image":         {"read_file", map[string]any{"Path": at("p.gif")}, 0, false},
		"no arguments":     {"workspace_context", map[string]any{}, 0, false},
		"an error":         {"read_file", map[string]any{"Path": at("none")}, 0, true},
		"a wrong name":     {"read_file", map[string]any{"File": at("a.txt")}, 0, true},
		"a wrong value":    {"manage_task", map[string]any{"Action": "dance"}, 0, true},
		"a removed tool":   {"list_skills", map[string]any{}, 0, true},
		"an unknown tool":  {"fly", map[string]any{"To": "the moon"}, 0, true},
		"a very long name": {hostile, nil, 0, true},
	} {
		size := 0
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: call.tool, Arguments: call.args})
		if err != nil {
			size = len(call.tool) // At least: the error names the tool.
		} else {
			for _, item := range res.Content {
				switch part := item.(type) {
				case *mcp.TextContent:
					size += len(part.Text)
				case *mcp.ImageContent:
					size += len(part.Data)
				}
			}
		}
		got := rows()
		if len(got) != call.inner+1 {
			t.Errorf("%s: %d rows, the last one is %.600v", name, len(got), got[max(0, len(got)-1):])
			continue
		}
		for _, row := range got[:call.inner] {
			if row.MS != nil || row.Bytes != nil || row.Tool != "read_file" {
				t.Errorf("%s: the row of an inner call is %+v", name, row)
			}
		}
		row := got[call.inner]
		if row.MS == nil || row.Bytes == nil {
			t.Errorf("%s: no time or size in %.300v", name, row)
			continue
		}
		if *row.MS < 0 || *row.MS > 20_000 || *row.Bytes < size || err == nil && *row.Bytes != size {
			t.Errorf("%s: %v ms, %d bytes, and the client got %d", name, *row.MS, *row.Bytes, size)
		}
		if row.IsError != call.failed || !strings.HasPrefix(call.tool, strings.TrimSuffix(row.Tool, "…")) || len(row.Tool) > 200 || row.Output == "" {
			t.Errorf("%s: %.300v", name, row)
		}
		if name == "a long answer" && (size < 5000 || len(row.Output) > 1600) {
			t.Errorf("%s: %d bytes, %d in the log", name, size, len(row.Output))
		}
		if at, err := time.Parse("2006-01-02T15:04:05.000Z07:00", row.TS); err != nil || time.Since(at).Abs() > time.Minute {
			t.Errorf("%s: time %q %v", name, row.TS, err)
		}
	}
}

// The advice comes after the tool has ended, and it is a part of the answer too.
func TestTheSizeCountsTheAdvice(t *testing.T) {
	_, ws, client, rows := logged(t)
	write(t, filepath.Join(ws, "a.txt"), "a\n")
	for i := range 3 {
		if i > 0 {
			time.Sleep(1100 * time.Millisecond)
		}
		res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_dir", Arguments: map[string]any{"Path": ws}})
		if err != nil || len(res.Content) != 1+i/2 {
			t.Fatalf("call %d: %+v %v", i, res, err)
		}
		size := 0
		for _, item := range res.Content {
			size += len(item.(*mcp.TextContent).Text)
		}
		if got := rows(); len(got) != 1 || got[0].Bytes == nil || *got[0].Bytes != size {
			t.Errorf("call %d: %d bytes, the log has %+v", i, size, got)
		}
	}
}

func TestParallelCallsOfOneSessionHaveTheirOwnTime(t *testing.T) {
	if os.PathSeparator == '\\' {
		t.Skip("the command needs a Unix shell")
	}
	rt := runtime.New(20_000, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	log := filepath.Join(t.TempDir(), "audit.jsonl")
	rt.SetAuditLog(log)
	client := connect(t, rt)
	done := make(chan error, 1)
	go func() {
		_, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "run_command", Arguments: map[string]any{"CommandLine": "sleep 1.5", "toolSummary": "wait", "WaitMsBeforeAsync": 10_000}})
		done <- err
	}()
	for end := time.Now().Add(10 * time.Second); len(rt.RunningTasks()) == 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_dir", Arguments: map[string]any{"Path": rt.Root()}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var rows [2]logRow
	if err := json.Unmarshal([]byte("["+strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", ",")+"]"), &rows); err != nil {
		t.Fatal(err)
	}
	fast, slow := rows[0], rows[1]
	if fast.Tool != "list_dir" || slow.Tool != "run_command" || fast.MS == nil || slow.MS == nil || *fast.MS > 1000 || *slow.MS < 1400 || !strings.Contains(slow.Args, "sleep 1.5") {
		t.Errorf("the log:\n%s", raw)
	}
}
