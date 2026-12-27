package runtime

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"gemfingers/internal/config"
)

// storeHosts writes config.json as the owner would, and returns the runtime of a
// server that started when the list was known.
func storeHosts(t *testing.T, known []string, stored ...string) *Runtime {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Policy.AllowHosts = stored
	cfg.Policy.ShowHome = true // This one needs a new start of the server.
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	rt := New(1000, t.TempDir())
	rt.SetPolicy(config.Policy{Network: config.NetworkList, AllowHosts: known})
	return rt
}

func storedHosts(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(cfg.Policy.AllowHosts, " ")
}

// The file is what the owner has decided. The list in memory can be older.
func TestAllowHostAddsOnlyThisHostToTheFile(t *testing.T) {
	for _, step := range []struct {
		name          string
		known, stored []string
		want          string
	}{
		{"added in a terminal", []string{"old.example"}, []string{"old.example", "terminal.example"}, "new.example old.example terminal.example"},
		{"removed by hand", []string{"kept.example", "removed.example"}, []string{"kept.example"}, "kept.example new.example"},
	} {
		t.Run(step.name, func(t *testing.T) {
			rt := storeHosts(t, step.known, step.stored...)
			if err := rt.AllowHost("New.example"); err != nil {
				t.Fatal(err)
			}
			if got := storedHosts(t); got != step.want {
				t.Errorf("in the file: %s, want %s", got, step.want)
			}
			policy := rt.Policy()
			if got := strings.Join(policy.AllowHosts, " "); got != step.want {
				t.Errorf("in memory: %s, want %s", got, step.want)
			}
			if policy.ShowHome {
				t.Error("the click also took over another setting")
			}
		})
	}
}

func TestAllowHostSaysWhenItCannotSave(t *testing.T) {
	for name, broken := range map[string]func() error{
		"not valid": func() error { return os.WriteFile(config.Path(), []byte(`{"allowHosts": [`), 0o600) },
		"missing":   func() error { return os.Remove(config.Path()) },
	} {
		t.Run(name, func(t *testing.T) {
			rt := storeHosts(t, []string{"old.example"}, "old.example")
			rt.NoteBlockedHost("new.example")
			if err := broken(); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(config.Path())
			err := rt.AllowHost("new.example")
			if err == nil || !strings.Contains(err.Error(), config.Path()) || !strings.Contains(err.Error(), "new.example") {
				t.Errorf("the error does not name the host and the file: %v", err)
			}
			if after, _ := os.ReadFile(config.Path()); string(after) != string(before) {
				t.Errorf("the file was changed to %s", after)
			}
			if got := strings.Join(rt.Policy().AllowHosts, " "); got != "old.example" || len(rt.BlockedHosts()) != 1 {
				t.Errorf("open now: %s, still blocked: %v", got, rt.BlockedHosts())
			}
		})
	}
}

func TestAllowHostTwiceAtTheSameTime(t *testing.T) {
	rt := storeHosts(t, nil)
	var clicks sync.WaitGroup
	const hosts = 16
	for i := range hosts {
		clicks.Go(func() {
			if err := rt.AllowHost(fmt.Sprintf("host-%d.example", i)); err != nil {
				t.Error(err)
			}
		})
	}
	clicks.Wait()
	if got := strings.Fields(storedHosts(t)); len(got) != hosts {
		t.Errorf("the file lost a host: %v", got)
	}
	if got := rt.Policy().AllowHosts; len(got) != hosts {
		t.Errorf("the server lost a host: %v", got)
	}
}
