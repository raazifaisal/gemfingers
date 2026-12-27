package tools

import (
	"path/filepath"
	"strings"
	"testing"

	"gemfingers/internal/guard"
)

// The guard is told only the private home. It takes the folder next to it for
// $TMPDIR, so this must be the $TMPDIR of a real command.
func TestTheGuardKnowsTheTemporaryFolderOfCommands(t *testing.T) {
	rt, ws := protected(t)
	text, err := Run(rt, "s1", RunIn{CommandLine: `echo "tmp=$TMPDIR"; echo "home=$HOME"`, ToolSummary: "x", WaitMsBeforeAsync: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	home := rt.SandboxHome()
	if !strings.Contains(text, "home="+home) || !strings.Contains(text, "tmp="+filepath.Join(filepath.Dir(home), "tmp")) {
		t.Fatalf("the folders of the command are not next to each other, as the guard expects:\n%s", text)
	}
	if reason := guard.DestructiveReason(`rm -rf "$TMPDIR"/x`, ws, home); reason != "" {
		t.Fatalf("clean-up in $TMPDIR asks: %s", reason)
	}
	// Without the sandbox the guard is the protection, so it keeps its old rules.
	rt.SetSandbox(false)
	if home := rt.SandboxHome(); home != "" {
		t.Fatalf("the sandbox is off, but the guard would get %s", home)
	}
	if _, err := Run(rt, "s1", RunIn{CommandLine: "cd sub && rm -rf ./*", ToolSummary: "x", WaitMsBeforeAsync: 10_000}); err == nil || !strings.Contains(err.Error(), "top-level or home path") {
		t.Fatalf("err %v", err)
	}
}
