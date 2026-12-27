package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCheckWorkspace(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "Home")
	project := filepath.Join(home, "Documents", "Code", "app")
	for _, dir := range []string{project, filepath.Join(home, "Library", "Application Support", "X"), filepath.Join(home, ".gemfingers")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(home, link); err != nil {
		t.Skip(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // The same on Windows.
	t.Setenv("GEMFINGERS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")
	for _, ok := range []string{project, filepath.Dir(project), filepath.Join(home, "new-project")} {
		if err := CheckWorkspace(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	refused := []string{
		"", "/", home, home + "/", base, link, filepath.Join(project, "..", "..", ".."),
		filepath.Join(home, "Documents"), filepath.Join(home, "Library"),
		filepath.Join(home, "Library", "Application Support", "X"),
		filepath.Join(home, ".gemfingers"), "/Users", "/private/etc", "/usr/local", "/Volumes",
		strings.ToUpper(home), filepath.Join(home, "DOCUMENTS"),
	}
	for _, bad := range refused {
		if err := CheckWorkspace(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestPolicyIsStrictByDefaultAndSurvivesARoundTrip(t *testing.T) {
	cfg, err := Parse([]byte(`{"workspace":"/work/app"}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Policy; p.Network != NetworkList || len(p.AllowHosts)+len(p.AllowPorts)+len(p.PassEnv) != 0 || p.AllowSSH || p.ShowHome {
		t.Fatalf("not strict: %+v", p)
	}
	updates, err := ParseSetPairs([]string{"network=list", "allow-hosts=Registry.npmjs.org,*.pypi.org", "allow-ports=5432,3000", "pass-env=CI", "allow-ssh=true", "check-command= A=1 make test, all "})
	if err != nil {
		t.Fatal(err)
	}
	next, err := ApplyUpdates(cfg, updates)
	if err != nil || next.CheckCommand != "A=1 make test, all" {
		t.Fatalf("%v %q", err, next.CheckCommand)
	}
	want := Policy{Network: NetworkList, AllowHosts: []string{"*.pypi.org", "registry.npmjs.org"}, AllowPorts: []int{5432, 3000}, PassEnv: []string{"CI"}, AllowSSH: true}
	if !reflect.DeepEqual(next.Policy, want) {
		t.Fatalf("%+v", next.Policy)
	}
	again, err := ApplyUpdates(next, map[string]any{"language": "en"})
	if err != nil || !reflect.DeepEqual(again.Policy, want) {
		t.Fatalf("lost settings: %+v %v", again.Policy, err)
	}
	for _, bad := range []string{`"network":"all"`, `"allowHosts":["*"]`, `"allowHosts":["127.0.0.1"]`, `"allowHosts":["http://a.b"]`, `"allowHosts":["localhost"]`, `"allowPorts":[0]`, `"passEnv":["A=B"]`} {
		if _, err := Parse([]byte(`{` + bad + `}`)); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
}

// Was is what a text field showed, Now is what the owner left in it, and disk is what
// another program has saved in the meantime.
func TestAListEditChangesOnlyTheDifference(t *testing.T) {
	for _, c := range []struct{ key, disk, was, now, want string }{
		{"allow-hosts", "a.com,b.com", "a.com", "a.com, c.com", "a.com,b.com,c.com"},
		{"allow-hosts", "a.com,b.com", "a.com", "", "b.com"},
		{"allow-hosts", "b.com", "a.com", "a.com,c.com", "b.com,c.com"}, // Somebody took a.com away.
		{"allow-hosts", "a.com,b.com", "a.com", "b.com", "b.com"},
		{"allow-hosts", "", "a.com", "", ""},
		{"allow-hosts", "a.com,b.com", "a.com", "A.com.", "a.com,b.com"},
		{"allow-ports", "1,2", "1", "01 , 3,3", "1,2,3"},
		{"allow-ports", "1,2", "1", "2", "2"},
		{"pass-env", "A,B", "A", "C,a", "B,C,a"},
	} {
		parse := func(text string) any {
			updates, err := ParseSetPairs([]string{c.key + "=" + text})
			if err != nil {
				t.Fatal(err)
			}
			return updates[setKeys[c.key]]
		}
		cfg, err := ApplyUpdates(Config{Connect: "local", ListenPort: 1, HoldMs: 500}, map[string]any{setKeys[c.key]: parse(c.disk)})
		if err != nil {
			t.Fatal(err)
		}
		next, err := ApplyUpdates(cfg, map[string]any{setKeys[c.key]: ListEdit{Was: parse(c.was), Now: parse(c.now)}})
		if got := strings.TrimPrefix(strings.Join(next.Reach(), " "), c.key+"="); err != nil || got != c.want {
			t.Errorf("%+v: got %q %v", c, got, err)
		}
	}
}

func TestTheListenAddressIsAnIPAddressOrLocalhost(t *testing.T) {
	old, err := Parse([]byte(`{"listenHost":"my-mac.local"}`))
	if err != nil {
		t.Fatal("an older file must still work:", err)
	}
	if next, err := ApplyUpdates(old, map[string]any{"language": "zh"}); err != nil || next.ListenHost != "my-mac.local" {
		t.Errorf("another setting cannot be changed: %q %v", next.ListenHost, err)
	}
	for host, want := range map[string]string{"0.0.0.0": "0.0.0.0", " 192.168.1.5 ": "192.168.1.5", "::1": "::1", "[::]": "::", "LocalHost": "localhost", "fe80::1%en0": "fe80::1%en0", "": ""} {
		updates, err := ParseSetPairs([]string{"listen-host=" + host})
		if err != nil {
			t.Fatal(err)
		}
		if next, err := ApplyUpdates(old, updates); err != nil || next.ListenHost != want {
			t.Errorf("%q: got %q %v", host, next.ListenHost, err)
		}
	}
	for _, host := range []string{"my-mac.local", "127.0.0.1:80", "http://127.0.0.1", "127.0.0.256", "127.0.0.1, ::1", "[localhost", " "} {
		if next, err := ApplyUpdates(old, map[string]any{"listenHost": host}); err == nil || !strings.Contains(err.Error(), "or localhost, not") {
			t.Errorf("%q was accepted as %q: %v", host, next.ListenHost, err)
		}
	}
}

func TestEveryModeListensOnThisComputerOnly(t *testing.T) {
	for _, connect := range []string{"local", "tailscale", "cloudflare", "public"} {
		if got := ResolveEndpoint(Config{Connect: connect, ListenPort: 7676, PublicBaseURL: "https://a.example"}).ListenHost; got != "127.0.0.1" {
			t.Errorf("%s listens on %s", connect, got)
		}
	}
}

func TestTheLevelAtTheStart(t *testing.T) {
	cfg, err := Parse([]byte("{}"))
	if err != nil || cfg.Level != "build" {
		t.Fatalf("the default is %q %v", cfg.Level, err)
	}
	updates, err := ParseSetPairs([]string{"level=Look"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = ApplyUpdates(cfg, updates); err != nil || cfg.Level != "look" {
		t.Fatalf("%q %v", cfg.Level, err)
	}
	fresh := Config{Level: "build"}
	fresh.Keep(cfg)
	if fresh.Level != "look" {
		t.Error("init sets the level back to build")
	}
	for _, bad := range []string{"wide", "all"} {
		if _, err := ApplyUpdates(cfg, map[string]any{"level": bad}); err == nil {
			t.Errorf("level=%s was accepted", bad)
		}
	}
}
