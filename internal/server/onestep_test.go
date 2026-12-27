package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/tools"
)

// fourSessions are the sessions that Google opens for one chat.
func fourSessions(t *testing.T) (ctx context.Context, root string, sessions []*mcp.ClientSession) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	root = runtime.Canonical(t.TempDir())
	rt := runtime.New(10_000, root) // A script starts slowly on a busy Windows.
	t.Cleanup(func() { rt.KillAll() })
	tools.Protect(rt)
	ts := httptest.NewServer(HandlerWith(rt, Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: root,
	}))
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	token := ownerAccessToken(t, ts)
	for range 4 {
		sessions = append(sessions, connectMCP(t, ctx, ts.URL+"/mcp", token))
	}
	return ctx, root, sessions
}

const fasterWay = "[GemFingers] These reads came one by one"

func TestTwelveCallsAtOnceOverFourSessions(t *testing.T) {
	ctx, root, sessions := fourSessions(t)
	type question struct {
		tool string
		args map[string]any
		want string
	}
	var questions []question
	for i := range 12 {
		dir := filepath.Join(root, fmt.Sprintf("dir%02d", i))
		file, other := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
		word := fmt.Sprintf("word%02d", i)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{file, other} {
			if err := os.WriteFile(name, []byte(word+" in "+filepath.Base(name)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		one := func(name string) string {
			return fmt.Sprintf("Lines 1-1 of 1 from %s\n1: %s in %s", name, word, filepath.Base(name))
		}
		questions = append(questions, []question{
			{"read_file", map[string]any{"Path": file}, one(file)},
			{"read_file", map[string]any{"Paths": []string{file, other}}, "--- " + file + "\n" + one(file) + "\n--- " + other + "\n" + one(other)},
			{"grep_search", map[string]any{"Path": root, "Query": word + " in a"}, "dir" + word[4:] + "/a.txt"},
			{"execute", map[string]any{"code": fmt.Sprintf("r = await tools.read_file({'Path': %q})\nreturn r['plain']", file)}, `"result":"` + word + ` in a.txt\n"`},
		}[i%4])
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, q := range questions {
		wg.Go(func() {
			<-start
			res, err := sessions[(i+i/4)%4].CallTool(ctx, &mcp.CallToolParams{Name: q.tool, Arguments: q.args})
			if err != nil || res.IsError {
				t.Errorf("call %d: %+v %v", i, res, err)
				return
			}
			got := textOf(res)
			if !strings.Contains(got, q.want) || q.tool == "read_file" && got != q.want {
				t.Errorf("call %d, %s: got\n%s\nwant\n%s", i, q.tool, got, q.want)
			}
			for other := range 12 {
				if other != i && strings.Contains(got, fmt.Sprintf("word%02d", other)) {
					t.Errorf("call %d got the answer to call %d: %s", i, other, got)
				}
			}
			if strings.Contains(got, fasterWay) {
				t.Errorf("call %d: advice for calls in one step", i)
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestSlowReadsOverSeveralSessionsGetOneAdvice(t *testing.T) {
	ctx, root, sessions := fourSessions(t)
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if i > 0 {
			time.Sleep(1100 * time.Millisecond)
		}
		res, err := sessions[i%4].CallTool(ctx, &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"Path": file}})
		if err != nil || res.IsError {
			t.Fatalf("%+v %v", res, err)
		}
		if got := res.Content[0].(*mcp.TextContent).Text; got != "Lines 1-1 of 1 from "+file+"\n1: a" {
			t.Errorf("read %d: %q", i+1, got)
		}
		last := res.Content[len(res.Content)-1].(*mcp.TextContent).Text
		if strings.HasPrefix(last, fasterWay) != (i == 2) || strings.Contains(last, "\n") != (i != 2) || len(res.Content) > 2 {
			t.Errorf("read %d ends with %q", i+1, last)
		}
	}
}

// The plain text of a file goes to a script and not to the chat. The rule for
// hidden values holds for it, also in a file that is not known as a secret one.
func TestScriptsGetThePlainTextOfAFile(t *testing.T) {
	ctx, root, sessions := fourSessions(t)
	const value = "aB3xK9mQ2wE7rT5yU8iO1pL4sD6f"
	for name, text := range map[string]string{".env": "PAYMENT_LINK=" + value + "\n", "copy.txt": "see " + value + "\nend", "a.json": "{\"n\": [1,\r\n 2]}\r\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The server looks for new secret files again only after a short pause.
	within(t, "the new .env was not found", func() bool {
		values := secretfile.For(root)
		values.Refresh()
		return !strings.Contains(values.Net(value), value)
	})
	code := fmt.Sprintf(`
names = ["a.json", ".env", "copy.txt", "none"]
a, env, copy, none = await gather([tools.read_file({"Path": %q + n}) for n in names])
first = await tools.read_file({"Path": %q + "copy.txt", "EndLine": 1})
return [json.loads(a["plain"])["n"], a["plain"], a["text"][:9], env["plain"], copy["plain"], first["plain"], sorted(none)]
`, root+"/", root+"/")
	res, err := sessions[0].CallTool(ctx, &mcp.CallToolParams{Name: "execute", Arguments: map[string]any{"code": code}})
	if err != nil || res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	got := textOf(res)
	want := `"result":[[1,2],"{\"n\": [1,\r\n 2]}\r\n","Lines 1-2","PAYMENT_LINK=[HIDDEN:PAYMENT_LINK]\n","see [HIDDEN:PAYMENT_LINK]\nend","see [HIDDEN:PAYMENT_LINK]\n",["isError","text"]]`
	if !strings.Contains(got, want) || strings.Contains(got, value) {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	read, err := sessions[0].CallTool(ctx, &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"Path": filepath.Join(root, "a.json")}})
	if err != nil || textOf(read) != "Lines 1-2 of 2 from "+filepath.Join(root, "a.json")+"\n1: {\"n\": [1,\n2:  2]}" {
		t.Errorf("the chat gets %q %v", textOf(read), err)
	}
}
