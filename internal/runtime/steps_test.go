package runtime

import (
	"fmt"
	"slices"
	"testing"
)

func TestTheOwnerReadsWhatARequestIsFor(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	rt := New(1000, t.TempDir())
	for i := range mostSteps + 5 {
		rt.BeginStep("read_file", fmt.Sprint("file ", i), "", "")(i%2 == 0)
	}
	if steps := rt.Steps(); len(steps) != mostSteps || steps[0].Text != "file 34" || !steps[0].Failed || steps[0].End.IsZero() {
		t.Fatalf("%d steps, the newest one is %+v", len(steps), steps[0])
	}
	const command = "rm -rf /tmp/demo"
	end := rt.BeginStep("run_command", "Clean up", "Clean up\nthe demo", command)
	want := []string{"file 32", "file 33", "file 34"}
	if b := rt.Brief(rt.RequestKind("s", KindCommand, "git push", "r")); b.Why != "" || !slices.Equal(b.Before, want) {
		t.Errorf("another command runs, so a script asks: %+v", b)
	}
	// With a second call, the reason of the wrong one would be worse than none.
	defer rt.BeginStep("run_command", "Other", "Other", "ls")(false)
	if b := rt.Brief(rt.RequestKind("s", KindCommand, "git push -f", "r")); b.Why != "" {
		t.Errorf("not clear which one asks: %+v", b)
	}
	if b := rt.Brief(rt.RequestKind("s", KindCommand, command, "r")); b.Why != "Clean up the demo" {
		t.Errorf("the command says which one asks: %+v", b)
	}
	end(false)
}
