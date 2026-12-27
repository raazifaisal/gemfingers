package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/runtime"
)

func TestLevelWithoutAServerSaysWhatToDo(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	for _, args := range [][]string{{}, {"look"}, {"build", "--for", "3h"}, {"--for=3h", "build"}} {
		var out, errOut bytes.Buffer
		if code := runLevel(args, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "gemfingers config set level=look") {
			t.Errorf("%q: exit %d, %q %q", args, code, out.String(), errOut.String())
		}
	}
	for _, args := range [][]string{{"look", "build"}, {"--for", "3h"}} {
		var out, errOut bytes.Buffer
		if code := runLevel(args, &out, &errOut); code != 2 {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

func TestTheLevelAtTheStartOfAServer(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	for name, want := range map[string]runtime.Level{"look": runtime.Look, "build": runtime.Build, "": runtime.Build, "nonsense": runtime.Look} {
		rt := runtime.New(1000, t.TempDir())
		if startLevel(rt, name, time.Time{}); rt.Effective() != want {
			t.Errorf("%q gives %s", name, rt.Effective())
		}
	}
}
