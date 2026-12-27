package tunnel

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/logfile"
)

func TestChangedPortIsForThisRunOnly(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	if _, err := config.Write(config.Config{Connect: "local", ListenPort: port, HoldMs: 45_000, Workspace: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(config.Path())
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := Prepare(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if run.ListenPort == port {
		t.Fatal("the busy port was used")
	}
	after, _ := os.ReadFile(config.Path())
	if string(after) != string(before) {
		t.Fatalf("the changed port was saved:\n%s", after)
	}
}

// The public address is still saved, because the next start and other commands use it.
func TestAddressIsSavedWithoutTheOtherValues(t *testing.T) {
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	if _, err := config.Write(config.Config{Connect: "tailscale", ListenPort: 7676, HoldMs: 45_000, Workspace: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if err := saveAddress("https://demo.trycloudflare.com"); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load()
	if err != nil || saved.PublicBaseURL != "https://demo.trycloudflare.com" || saved.ListenPort != 7676 || saved.Connect != "tailscale" {
		t.Fatalf("saved %+v, %v", saved, err)
	}
}

func TestTunnelLogHasALimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary test runs on unix")
	}
	start := map[string]func(binary string) (*Handle, error){
		"quick": func(binary string) (*Handle, error) {
			return StartQuickTunnelWithOptions(context.Background(), QuickTunnelOptions{Port: 7676, Binary: binary, Timeout: 10 * time.Second})
		},
		"named": func(binary string) (*Handle, error) {
			return StartNamedTunnel(context.Background(), NamedTunnelOptions{Token: makeTestCFToken(t, "acc", "tun", "sec"), Binary: binary, Timeout: 10 * time.Second})
		},
	}
	for name, open := range start {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GEMFINGERS_HOME", home)
			t.Setenv("GEMINI_SPACE_HOME", "")
			binary, done := filepath.Join(home, "fake-cloudflared"), filepath.Join(home, "done")
			script := `#!/bin/sh
echo 'INF |  https://demo-quick.trycloudflare.com  |'
echo 'INF Registered tunnel connection connIndex=0'
echo 'INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"mcp.demo.dev\",\"service\":\"http://127.0.0.1:7766\"},{\"service\":\"http_status:404\"}]}" version=1'
yes 'DBG one more line of a tunnel that runs for a long time' | head -c 14000000
touch "` + done + `"
trap 'exit 0' INT TERM
while true; do sleep 0.1; done
`
			if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			handle, err := open(binary)
			if err != nil {
				t.Fatal(err)
			}
			defer handle.Close()
			deadline := time.Now().Add(20 * time.Second)
			for {
				if _, err := os.Stat(done); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the tunnel output was not read")
				}
				time.Sleep(50 * time.Millisecond)
			}
			var total int64
			logs, _ := filepath.Glob(filepath.Join(home, "cloudflared.log*"))
			for _, log := range logs {
				if info, err := os.Stat(log); err == nil {
					total += info.Size()
				}
			}
			if len(logs) != 2 || total > 2*logfile.MaxBytes {
				t.Fatalf("%d files with %d bytes", len(logs), total)
			}
		})
	}
}
