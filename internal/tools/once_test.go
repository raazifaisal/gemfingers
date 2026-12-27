//go:build unix

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
)

// The connection ends while the checkpoint before a file change is saved. A hook
// of Git runs outside of the sandbox, and the owner has approved it.
func TestAFileIsNotWrittenAfterItsConnection(t *testing.T) {
	const owner = "client:a"
	for tool, change := range map[string]func(ctx context.Context, rt *runtime.Runtime, path string) (string, error){
		"write_file": func(ctx context.Context, rt *runtime.Runtime, path string) (string, error) {
			return writeFile(ctx, rt, "s1", WriteFileIn{Path: path, Content: "new\n", Overwrite: true})
		},
		"edit_file": func(ctx context.Context, rt *runtime.Runtime, path string) (string, error) {
			return editFile(ctx, rt, "s1", EditFileIn{Path: path, Target: "old", Replacement: "new"})
		},
		"write_file in a script": func(ctx context.Context, rt *runtime.Runtime, path string) (string, error) {
			reply, err := DispatchReply(runtime.InScript(ctx), rt, "s1", "write_file", map[string]any{"Path": path, "Content": "new\n", "Overwrite": true})
			return reply.Text, err
		},
	} {
		for _, name := range []string{"plain.txt", ".husky/pre-commit"} {
			asks := name != "plain.txt"
			if asks && strings.Contains(tool, "script") {
				continue // It does not wait for the owner.
			}
			t.Run(tool+" "+name, func(t *testing.T) {
				t.Setenv("GEMFINGERS_HOME", t.TempDir())
				rt := runtime.New(20_000, t.TempDir())
				t.Cleanup(func() { rt.KillAll() })
				rt.SetWebApproval(true, "/web")
				rt.SetPhonePage(true)
				rt.Session("s1", owner)
				in, hold := make(chan bool, 1), make(chan bool)
				rt.SetChangeHooks(runtime.ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return nil }})
				path := filepath.Join(rt.Root(), name)
				write(t, path, "old\n")
				out := make(chan error, 1)
				go func() {
					_, err := rt.Once(t.Context(), "s1", runtime.Call{Tool: tool, Text: name}, func(ctx context.Context) (string, error) { return change(ctx, rt, path) })
					out <- err
				}()
				if asks {
					for end := time.Now().Add(5 * time.Second); len(rt.PendingApprovals()) == 0; time.Sleep(5 * time.Millisecond) {
						if time.Now().After(end) {
							t.Fatal("no question")
						}
					}
					if _, err := rt.Decide(rt.PendingApprovals()[0].ID, true); err != nil {
						t.Fatal(err)
					}
				}
				<-in
				rt.EndClient(owner)
				close(hold)
				if err := <-out; err == nil {
					t.Error("no error")
				}
				if got := content(t, path); got != "old\n" {
					t.Errorf("the file has %q", got)
				}
			})
		}
	}
}

// Gemini sends a script twice. The input that the script gave to a program is no
// reason to run it again.
func TestAScriptThatSendsInputRunsOnce(t *testing.T) {
	rt, ws := protected(t)
	started, err := Run(rt, "s1", RunIn{CommandLine: "cat >> got", IsDaemon: true, WaitMsBeforeAsync: 500})
	if err != nil {
		t.Fatal(err)
	}
	_, id, _ := strings.Cut(started, "task id: ")
	id = strings.Fields(id)[0]
	sent, out := make(chan bool, 2), make(chan string, 2)
	call := func() {
		text, err := rt.Once(t.Context(), "s1", runtime.Call{Tool: "execute", Text: "x", Join: true}, func(ctx context.Context) (string, error) {
			_, err := DispatchReply(runtime.InScript(ctx), rt, "s1", "manage_task", map[string]any{"Action": "send_input", "TaskId": id, "Input": "x\n"})
			sent <- true
			time.Sleep(300 * time.Millisecond)
			return "end", err
		})
		if err != nil {
			text = err.Error()
		}
		out <- text
	}
	go call()
	<-sent
	go call()
	if a, b := <-out, <-out; !strings.HasPrefix(a, "end") || !strings.HasPrefix(b, "end") || !strings.Contains(a+b, "came twice") {
		t.Errorf("%q %q", a, b)
	}
	time.Sleep(200 * time.Millisecond)
	if got := content(t, filepath.Join(ws, "got")); got != "x\n" {
		t.Errorf("the program got %q", got)
	}
}

// Two equal file changes at the same time are one.
func TestADoubleFileChangeHappensOnce(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"write_file": {"Append": true, "Content": "two\n"},
		"edit_file":  {"Target": "one\n", "Replacement": "one\ntwo\n"},
	} {
		t.Run(tool, func(t *testing.T) {
			rt, ws := protected(t)
			path := filepath.Join(ws, "a.txt")
			write(t, path, "one\n")
			in, hold := make(chan bool, 2), make(chan bool)
			rt.SetChangeHooks(runtime.ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return nil }})
			args["Path"] = path
			session, out := connect(t, rt), make(chan *mcp.CallToolResult, 2)
			call := func() {
				result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil {
					t.Error(err)
				}
				out <- result
			}
			go call()
			<-in
			go call()
			time.Sleep(200 * time.Millisecond)
			close(hold)
			joined := false
			for range 2 {
				result := <-out
				if result == nil || result.IsError {
					t.Fatalf("%+v", result)
				}
				joined = joined || strings.Contains(result.Content[0].(*mcp.TextContent).Text, "came twice")
			}
			if got := content(t, path); got != "one\ntwo\n" || !joined {
				t.Errorf("the file has %q, joined: %v", got, joined)
			}
		})
	}
}

// The same with the real checkpoint and the time that was measured with Gemini: the
// first change has ended long before its double comes. A third one, after Gemini has seen
// the result, is meant.
func TestADoubleFileChangeAfterTheFirstOneHappensOnce(t *testing.T) {
	rt, ws := protected(t)
	session := connect(t, rt)
	path := filepath.Join(ws, "a.txt")
	for tool, args := range map[string]map[string]any{
		"write_file": {"Append": true, "Content": "two\n"},
		"edit_file":  {"Target": "one\n", "Replacement": "one\ntwo\n"},
		"execute":    {"code": `await tools.write_file({"Path": "` + path + `", "Append": True, "Content": "two\n"})`},
	} {
		write(t, path, "one\n")
		if tool != "execute" {
			args["Path"] = path
		}
		var texts []string
		for i, want := range []int{1, 1, 2} {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil || result.IsError {
				t.Fatalf("%s: %+v %v", tool, result, err)
			}
			texts = append(texts, result.Content[0].(*mcp.TextContent).Text)
			if got := strings.Count(content(t, path), "two"); got != want || strings.Contains(texts[i], "ran once") != (i == 1) {
				t.Errorf("%s: call %d, the text is there %d times, want %d: %q", tool, i, got, want, texts)
			}
			if i == 0 {
				time.Sleep(460 * time.Millisecond)
			} else {
				time.Sleep(1100 * time.Millisecond)
			}
		}
	}
}

// The answer to a script can come before its first change: its yield time is over. The
// double gets this answer, and no second script starts.
func TestADoubleScriptThatChangesLaterRunsOnce(t *testing.T) {
	rt, ws := protected(t)
	session := connect(t, rt)
	path := filepath.Join(ws, "a.txt")
	write(t, path, "one\n")
	args := map[string]any{"yield_time_ms": 200, "code": `await sleep(0.8)
await tools.write_file({"Path": "` + path + `", "Append": True, "Content": "two\n"})`}
	var ids []any
	for range 2 {
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "execute", Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%+v %v", result, err)
		}
		text, _, _ := strings.Cut(result.Content[0].(*mcp.TextContent).Text, "\n\n")
		ids = append(ids, JSON(text)["execution_id"])
		time.Sleep(260 * time.Millisecond)
	}
	if ids[0] == nil || ids[0] != ids[1] {
		t.Errorf("two scripts: %v", ids)
	}
	time.Sleep(1500 * time.Millisecond)
	if got := content(t, path); strings.Count(got, "two") != 1 {
		t.Errorf("%q", got)
	}
}

// The input is in, and then the client goes. The same call comes again, and it does not
// answer the next question.
func TestInputWhoseClientHasGoneIsSentOnce(t *testing.T) {
	rt, ws := protected(t)
	_, send := asker(t, rt, map[string]any{"NeedsInput": true, "CommandLine": `printf 'Keep a? '; read a; echo x > got; sleep 1.5; printf 'Delete b? '; read b; echo "a=$a b=$b" > out`})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	go send(ctx, "yes\n")
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(ws, "got")); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("no input")
		}
	}
	leave()
	time.Sleep(200 * time.Millisecond)
	if text := send(t.Context(), "yes\n"); !strings.Contains(text, "Sent input") {
		t.Errorf("%q", text)
	}
	time.Sleep(1800 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(ws, "out")); err == nil {
		t.Errorf("the next question was answered too: %q", content(t, filepath.Join(ws, "out")))
	}
}

// asker is a client with a program that waits for input.
func asker(t *testing.T, rt *runtime.Runtime, args map[string]any) (id string, send func(ctx context.Context, input string) string) {
	t.Helper()
	session := connect(t, rt)
	do := func(ctx context.Context, name string, args map[string]any) string {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			return "no answer: " + err.Error()
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	args["toolSummary"], args["WaitMsBeforeAsync"] = "x", 500
	started := do(t.Context(), "run_command", args)
	_, rest, ok := strings.Cut(started, "task id: ")
	if !ok {
		t.Fatal(started)
	}
	id = strings.Fields(rest)[0]
	return id, func(ctx context.Context, input string) string {
		return do(ctx, "manage_task", map[string]any{"Action": "send_input", "TaskId": id, "Input": input})
	}
}

// Gemini sends an answer twice, and has not seen the next question of the program.
func TestADoubleAnswerIsNotForTheNextQuestion(t *testing.T) {
	rt, _ := protected(t)
	_, send := asker(t, rt, map[string]any{"NeedsInput": true, "CommandLine": `printf 'Keep a? '; read a; printf 'Delete b? '; read b; echo "a=$a b=$b"`})
	out := make(chan string, 2)
	go func() { out <- send(t.Context(), "yes\n") }()
	time.Sleep(300 * time.Millisecond)
	go func() { out <- send(t.Context(), "yes\n") }()
	a, b := <-out, <-out
	if !strings.Contains(a, "Delete b?") || !strings.Contains(b, "Delete b?") || !strings.Contains(a+b, "came twice") || strings.Contains(a+b, "b=yes") {
		t.Fatalf("%q\n%q", a, b)
	}
	time.Sleep(1100 * time.Millisecond)                                             // Gemini has read it.
	if text := send(t.Context(), "yes\n"); !strings.Contains(text, "a=yes b=yes") { // This one is for the next question.
		t.Errorf("%q", text)
	}
}

// Input that needs the owner does not wait for him, also when he has a phone.
func TestInputDoesNotWaitForTheOwner(t *testing.T) {
	rt, ws := protected(t)
	_, send := asker(t, rt, map[string]any{"IsDaemon": true, "CommandLine": "sh"})
	write(t, filepath.Join(ws, "src", "a.txt"), "a\n")
	rt.SetWebApproval(true, "/web")
	rt.SetPhonePage(true)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if text := send(ctx, "rm -rf src\n"); !strings.Contains(text, "Refused a destructive command") {
		t.Fatalf("%q", text)
	}
	list := rt.PendingApprovals()
	if len(list) != 1 {
		t.Fatalf("%+v", list)
	}
	if waits, err := rt.Decide(list[0].ID, true); err != nil || waits {
		t.Fatalf("a call waits: %v, %v", waits, err)
	}
	if text := send(t.Context(), "rm -rf src\n"); !strings.Contains(text, "Sent input") {
		t.Fatalf("%q", text)
	}
}

// The client goes during the checkpoint, and the call comes again. The program gets
// the input once.
func TestInputOfAClientThatHasGoneIsNotSent(t *testing.T) {
	rt, ws := protected(t)
	_, send := asker(t, rt, map[string]any{"IsDaemon": true, "CommandLine": "cat >> got"})
	in, hold := make(chan bool, 2), make(chan bool)
	rt.SetChangeHooks(runtime.ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return nil }})
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	go send(ctx, "x\n")
	<-in
	leave()
	time.Sleep(200 * time.Millisecond) // The server hears of it.
	out := make(chan string, 1)
	go func() { out <- send(t.Context(), "x\n") }()
	time.Sleep(200 * time.Millisecond)
	close(hold)
	if text := <-out; !strings.Contains(text, "Sent input") {
		t.Errorf("%q", text)
	}
	time.Sleep(200 * time.Millisecond)
	if got := content(t, filepath.Join(ws, "got")); got != "x\n" {
		t.Errorf("the program got %q", got)
	}
}

// The client of a file change goes during the checkpoint, and the same call comes
// again. The change is made once.
func TestAFileChangeThatWasGivenUpHappensOnce(t *testing.T) {
	for tool, c := range map[string]struct {
		want string
		args map[string]any
	}{
		"write_file": {"one\ntwo\n", map[string]any{"Append": true, "Content": "two\n"}},
		"edit_file":  {"1\n", map[string]any{"Target": "one", "Replacement": "1"}},
	} {
		t.Run(tool, func(t *testing.T) {
			rt, ws := protected(t)
			path := filepath.Join(ws, "a.txt")
			write(t, path, "one\n")
			in, hold := make(chan bool, 2), make(chan bool)
			rt.SetChangeHooks(runtime.ChangeHooks{Before: func(_, _ string) error { in <- true; <-hold; return nil }})
			c.args["Path"] = path
			session, out := connect(t, rt), make(chan *mcp.CallToolResult, 1)
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			go session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: c.args})
			<-in
			leave()
			time.Sleep(200 * time.Millisecond) // The server hears of it.
			go func() {
				result, _ := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: c.args})
				out <- result
			}()
			time.Sleep(200 * time.Millisecond)
			close(hold)
			if result := <-out; result == nil || result.IsError {
				t.Errorf("%+v", result)
			}
			if got := content(t, path); got != c.want {
				t.Errorf("the file has %q", got)
			}
		})
	}
}

// approvedChange is one call that the owner has approved, and whose checkpoint is just
// saved. in has a value for each checkpoint, and all end when hold is closed.
type approvedChange struct {
	rt       *runtime.Runtime
	in, hold chan bool
	out      chan string
	leave    func()
	send     func(ctx context.Context) string
	happened func() bool
}

func approvedChanges(t *testing.T, each func(t *testing.T, x approvedChange, waits bool)) {
	for name, waits := range map[string]bool{"write_file": true, "edit_file": true, "send_input": false} {
		t.Run(name, func(t *testing.T) {
			rt, ws := protected(t)
			rt.SetWebApproval(true, "/web")
			rt.SetPhonePage(true)
			x := approvedChange{rt: rt, in: make(chan bool, 9), hold: make(chan bool), out: make(chan string, 1)}
			path := filepath.Join(ws, ".husky", "pre-commit")
			write(t, path, "old\n")
			x.happened = func() bool { return content(t, path) != "old\n" }
			if waits {
				session := connect(t, rt)
				args := map[string]any{"Path": path, "Content": "new\n", "Overwrite": true}
				if name == "edit_file" {
					args = map[string]any{"Path": path, "Target": "old", "Replacement": "new"}
				}
				x.send = func(ctx context.Context) string {
					result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
					if err != nil {
						return "no answer: " + err.Error()
					}
					return result.Content[0].(*mcp.TextContent).Text
				}
			} else {
				got := filepath.Join(ws, "got")
				_, send := asker(t, rt, map[string]any{"IsDaemon": true, "CommandLine": "cat > got"})
				x.send = func(ctx context.Context) string { return send(ctx, "rm -rf src\n") }
				x.happened = func() bool { time.Sleep(200 * time.Millisecond); return content(t, got) != "" }
				if text := x.send(t.Context()); !strings.Contains(text, "Refused a destructive command") {
					t.Fatal(text)
				}
				x.approve(t)
			}
			rt.SetChangeHooks(runtime.ChangeHooks{Before: func(_, _ string) error { x.in <- true; <-x.hold; return nil }})
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			x.leave = leave
			go func() { x.out <- x.send(ctx) }()
			if waits {
				x.approve(t)
			}
			<-x.in
			each(t, x, waits)
		})
	}
}

// approve approves the one request, and waits for it first.
func (x approvedChange) approve(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); len(x.rt.PendingApprovals()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no question")
		}
	}
	if _, err := x.rt.Decide(x.rt.PendingApprovals()[0].ID, true); err != nil {
		t.Fatal(err)
	}
}

// The client goes during the checkpoint. Nothing happens, and the approval is still
// good for the same call.
func TestAnApprovalStaysWhenTheClientGoesDuringTheCheckpoint(t *testing.T) {
	approvedChanges(t, func(t *testing.T, x approvedChange, _ bool) {
		x.leave()
		<-x.out
		time.Sleep(200 * time.Millisecond) // The server hears of it.
		close(x.hold)
		time.Sleep(200 * time.Millisecond)
		if x.happened() {
			t.Fatal("it happened without a client")
		}
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		text := x.send(ctx)
		if list := x.rt.PendingApprovals(); len(list) != 0 || !x.happened() {
			t.Errorf("%q, requests: %+v", text, list)
		}
	})
}

// A role without the tool begins during the checkpoint. The approval is over, also
// when the role ends at once.
func TestAnApprovalOfAChangeEndsWhenLessIsAllowed(t *testing.T) {
	less := &runtime.RoleLimits{Name: "r", Level: runtime.Build, Tools: []string{"read_file"}}
	t.Run("for a moment", func(t *testing.T) {
		approvedChanges(t, func(t *testing.T, x approvedChange, waits bool) {
			x.rt.SetRoleLimits(less)
			x.rt.SetRoleLimits(nil)
			close(x.hold)
			if !waits {
				if text := <-x.out; !strings.Contains(text, "Refused a destructive command") || x.happened() {
					t.Fatalf("%q", text)
				}
				go func() { x.out <- x.send(t.Context()) }()
			}
			for end := time.Now().Add(5 * time.Second); len(x.rt.PendingApprovals()) == 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the owner is not asked again")
				}
			}
			if x.happened() {
				t.Fatal("it happened before the second answer")
			}
			x.approve(t)
			text := <-x.out
			if !waits {
				text = x.send(t.Context())
			}
			if !x.happened() {
				t.Errorf("%q", text)
			}
		})
	})
	t.Run("it stays", func(t *testing.T) {
		approvedChanges(t, func(t *testing.T, x approvedChange, _ bool) {
			x.rt.SetRoleLimits(less)
			close(x.hold)
			if text := <-x.out; !strings.Contains(text, "does not have the tool") || x.happened() {
				t.Errorf("%q", text)
			}
			if list := x.rt.PendingApprovals(); len(list) != 0 {
				t.Errorf("requests: %+v", list)
			}
		})
	})
}
