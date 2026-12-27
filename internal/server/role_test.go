package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A script passes the same gate, and it cannot leave the role by itself.
func TestAScriptStaysInTheRole(t *testing.T) {
	rt, ws, call := levelLab(t)
	path := filepath.Join(ws, "a.txt")
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, failed := call("role", map[string]any{"Action": "draft", "Text": "name: reader\nuse when: always\nlevel: build\ntools: read_file, execute\n"}); failed {
		t.Fatal(text)
	}
	if list := rt.PendingApprovals(); len(list) != 1 || !rt.DecideApproval(list[0].ID, true) {
		t.Fatalf("%+v", list)
	}
	text, failed := call("execute", map[string]any{"code": `
use = await tools.role({"Action": "use", "Name": "reader"})
a = await tools.write_file({"Path": "` + path + `", "Content": "x", "Overwrite": True})
b = await tools.run_command({"CommandLine": "echo x > a.txt"})
c = await tools.role({"Action": "leave"})
d = await tools.read_file({"Path": "` + path + `"})
e = await tools.grep_search({"Path": "` + ws + `", "Query": "one"})
return [use["isError"], a["isError"], b["isError"], c["isError"], d["plain"], e["isError"]]`, "yield_time_ms": 15000})
	if failed || !strings.Contains(text, `[false,true,true,true,"one\n",true]`) {
		t.Errorf("%s", text)
	}
}
