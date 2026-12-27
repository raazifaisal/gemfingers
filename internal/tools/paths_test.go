package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func anyList(items []string) (out []any) {
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func TestReadFileWithPaths(t *testing.T) {
	rt, ws := protected(t)
	at := func(name string) string { return filepath.Join(ws, name) }
	write(t, at("a.txt"), "alpha\nbeta\n")
	write(t, at(".env"), "PAYMENT_LINK=aB3xK9mQ2wE7rT5yU8iO1pL4sD6f\n")
	write(t, at("empty"), "")
	write(t, at("p.gif"), "GIF89a.....")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{at("a.txt"), at("no.txt"), "/etc/hosts", filepath.Join(home, ".ssh", "id_rsa"), "b.txt", "", at(".env"), at("empty"), at("p.gif"), ws}
	alone := func(path string) string {
		one, err := ReadFile(rt, "s1", ReadFileIn{Path: path})
		if err != nil {
			return "Error: " + err.Error()
		}
		if one.Image != nil {
			return one.Text + ". To see it, read it alone with Path"
		}
		return one.Text
	}
	want := ""
	for _, path := range paths {
		want += "--- " + path + "\n" + alone(path) + "\n"
	}
	for _, part := range []string{"\n1: alpha\n2: beta\n", "does not exist", "outside the configured workspace", "sensitive path", "absolute path", "[HIDDEN:PAYMENT_LINK]", "File is empty", "Image ", "is a directory"} {
		if !strings.Contains(want, part) {
			t.Errorf("no %q in\n%s", part, want)
		}
	}
	res, err := connect(t, rt).CallTool(t.Context(), &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"Paths": paths}})
	if err != nil || res.IsError || len(res.Content) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; got+"\n" != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// The record names each file, with its own answer.
	rows := rt.Activity()
	if len(rows) != len(paths)+1 {
		t.Fatalf("%d rows", len(rows))
	}
	for i, path := range paths[:4] {
		if row := rows[i]; row.Tool != "read_file" || row.Args != fmt.Sprintf(`{"Path":%q}`, path) || row.IsError != (i > 0) {
			t.Errorf("row %d: %+v", i, row)
		}
	}
	script, err := DispatchReply(t.Context(), rt, "s1", "read_file", map[string]any{"Paths": anyList(paths)})
	if err != nil || script.Text+"\n" != want || script.Plain != nil {
		t.Errorf("a script gets %q %v", script.Text, err)
	}
}

func TestReadFileWithPathsStaysInOneAnswer(t *testing.T) {
	rt, ws := protected(t)
	var paths []string
	for i := range 20 {
		paths = append(paths, filepath.Join(ws, fmt.Sprintf("%02d.txt", i)))
		write(t, paths[i], strings.Repeat(fmt.Sprintf("file %d %s\n", i, strings.Repeat("x", 80)), 100+20*i))
	}
	seen, calls := "", 0
	for left := paths; len(left) > 0; calls++ {
		got, err := ReadFile(rt, "s1", ReadFileIn{Paths: left})
		if err != nil || len(got.Text) > maxToolOutputBytes || calls == 20 {
			t.Fatalf("call %d: %d bytes, %v", calls, len(got.Text), err)
		}
		for _, line := range strings.Split(got.Text, "\n") {
			if path, ok := strings.CutPrefix(line, "--- "); ok {
				seen += path + "\n"
			}
		}
		_, list, found := strings.Cut(got.Text, "[GemFingers] This answer is full (64 KB). Still to read, with Paths: ")
		left = nil
		if found && json.Unmarshal([]byte(list), &left) != nil {
			t.Fatalf("no list: %s", list)
		}
	}
	if want := strings.Join(paths, "\n") + "\n"; seen != want || calls < 3 {
		t.Errorf("%d calls gave\n%s", calls, seen)
	}
	if rows := rt.Activity(); len(rows) != len(paths) {
		t.Errorf("%d rows for %d files", len(rows), len(paths))
	}
}

func TestReadFileRefusesMixedArguments(t *testing.T) {
	rt, ws := protected(t)
	file, one := filepath.Join(ws, "a.txt"), 1
	write(t, file, "a\n")
	for want, in := range map[string]ReadFileIn{
		"use Paths":           {},
		"not both":            {Path: file, Paths: []string{file}},
		"work only with Path": {Paths: []string{file, file}, StartLine: &one},
		"up to 20 files":      {Paths: make([]string, 21)},
		"not 0":               {Paths: []string{}},
	} {
		if got, err := ReadFile(rt, "s1", in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %q %v", want, got.Text, err)
		}
	}
}

// The number of steps decides how fast Gemini is, and only these texts tell it.
func TestTextsSayThatOneStepIsFaster(t *testing.T) {
	for _, mode := range []string{"seatbelt", "bwrap", "none"} {
		if !strings.Contains(guideText(mode), "Each of your steps costs seconds, a tool call only milliseconds. So send independent reads and searches in ONE step: several calls at once, or read_file with Paths. For three or more steps of reading and searching, send ONE execute script with gather.") {
			t.Errorf("%s: the guide does not say it", mode)
		}
	}
	if len(baseGuide) > 4120 {
		t.Errorf("the guide has grown to %d characters", len(baseGuide))
	}
	rt, _ := protected(t)
	listed, err := connect(t, rt).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]string{
		"read_file":   "Read several files in ONE step with Paths",
		"grep_search": "Send independent searches and reads in ONE step",
		"execute":     "For three or more steps of reading and searching, send ONE script with await gather([...])",
	}
	for _, tool := range listed.Tools {
		if rule := rules[tool.Name]; rule != "" && !strings.Contains(tool.Description, rule+": a step costs seconds, a call milliseconds.") {
			t.Errorf("%s: %s", tool.Name, tool.Description)
		}
	}
}
