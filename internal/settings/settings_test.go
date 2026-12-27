package settings

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/tunnel"
)

// home is a data folder with these settings. No test takes a page out of the real
// Tailscale: a server of the owner can use it on this computer.
func home(t *testing.T, pairs ...string) Set {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	put(t, append([]string{"workspace=" + t.TempDir()}, pairs...)...)
	return load(t)
}

func put(t *testing.T, pairs ...string) Saved {
	t.Helper()
	saved, err := change(pairs...)
	if err != nil {
		t.Fatal(pairs, err)
	}
	return saved
}

func change(pairs ...string) (Saved, error) {
	updates, err := config.ParseSetPairs(pairs)
	if err != nil {
		return Saved{}, err
	}
	return Save(updates, func() error { return errors.New("hidden") })
}

func load(t *testing.T) Set {
	t.Helper()
	set, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// The server adds a host while the panel is open and has an older copy.
func TestSaveKeepsWhatSomebodyElseSaved(t *testing.T) {
	old := home(t)
	now := old.Config
	now.Policy.AllowHosts = []string{"added.example.com"}
	if _, err := config.Write(now); err != nil {
		t.Fatal(err)
	}
	if saved := put(t, "allow-ports=5432"); !saved.Restart || saved.PageError != nil {
		t.Errorf("%+v", saved)
	}
	if set := load(t); set.Value("allow-hosts") != "added.example.com" || set.Value("allow-ports") != "5432" {
		t.Errorf("the file: %+v", set.Config.Policy)
	}
	if saved := put(t, "approval-page=tailnet"); saved.PageError != nil {
		t.Error("switching the page on hides it")
	}
	if saved := put(t, "approval-page=off"); saved.PageError == nil {
		t.Error("switching the page off does not hide it")
	}
	if saved := put(t, "allow-hosts="); saved.Restart {
		t.Error("a running server reads the hosts by itself")
	}
}

// Two panels are open with the same list, and both owners add hosts to it.
func TestTwoWritersKeepTheHostsOfEachOther(t *testing.T) {
	home(t, "allow-hosts=old.example.com,both.example.com")
	was := []string{"both.example.com", "old.example.com"}
	const each = 8
	failed := make(chan error, 2)
	for _, name := range []string{"a", "b"} {
		go func() {
			var err error
			for i := range each {
				edit := config.ListEdit{Was: was, Now: []string{"both.example.com", fmt.Sprintf("%s%d.example.com", name, i)}} // Without the old one.
				if _, one := Save(map[string]any{"allowHosts": edit}, nil); one != nil {
					err = one
				}
			}
			failed <- err
		}()
	}
	for range 2 {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
	if hosts := load(t).Config.Policy.AllowHosts; len(hosts) != 2*each+1 || slices.Contains(hosts, "old.example.com") || !slices.Contains(hosts, "both.example.com") {
		t.Errorf("the file has %q", hosts)
	}
}

func TestAWrongValueChangesNothing(t *testing.T) {
	home(t, "hold-ms=2000")
	before, _ := os.ReadFile(config.Path())
	for _, pair := range []string{"hold-ms=5", "network=some", "allow-hosts=no host", "workspace=/", "connect=public", "level=wide", "port=x"} {
		if _, err := change(pair); err == nil {
			t.Errorf("%s was saved", pair)
		}
		updates, err := config.ParseSetPairs([]string{pair})
		if err == nil {
			err = Check(updates)
		}
		if err == nil {
			t.Errorf("Check accepts %s", pair)
		}
	}
	for key, value := range map[string]string{"cf-token": "x", "cf-protocol": "x", "cf-proxy": "ftp://x"} {
		if CheckCloudflare(map[string]string{key: value}) == nil {
			t.Errorf("CheckCloudflare accepts %s=%s", key, value)
		}
		if _, _, _, err := SaveCloudflare(map[string]string{key: value}); err == nil {
			t.Errorf("%s=%s was saved", key, value)
		}
	}
	if after, _ := os.ReadFile(config.Path()); string(after) != string(before) {
		t.Errorf("the file has changed:\n%s", after)
	}
	if _, err := tunnel.LoadCloudflareSettings(); !errors.Is(err, tunnel.ErrSettingsNotFound) {
		t.Errorf("cloudflare.json: %v", err)
	}
}

func TestNoProtocolIsTheSameAsAuto(t *testing.T) {
	start := home(t)
	for _, protocol := range []string{"auto", ""} {
		if _, _, _, err := SaveCloudflare(map[string]string{"cf-protocol": protocol, "cf-proxy": "http://127.0.0.1:1"}); err != nil {
			t.Fatal(err)
		}
		set := load(t)
		if got := start.Changed(set); set.Value("cf-protocol") != "auto" || !slices.Equal(got, []string{"cf-proxy"}) {
			t.Errorf("%q: the value is %q, and a new start is necessary for %q", protocol, set.Value("cf-protocol"), got)
		}
	}
}

// Every key has a value that "config set" reads back, so none is forgotten here.
func TestChangedNamesEveryKey(t *testing.T) {
	start := home(t, "connect=tailscale")
	values := map[string]string{
		"connect": "public", "port": "7001", "workspace": t.TempDir(), "public-url": "https://a.example.com", "listen-host": "127.0.0.2",
		"hold-ms": "2000", "language": "zh", "network": "off", "allow-hosts": "a.example.com,b.example.com", "allow-ports": "1,2", "pass-env": "A,B",
		"allow-ssh": "true", "show-home": "true", "remote-console": "true", "approval-page": "tailnet", "level": "look", "check-command": "make a=b",
	}
	var pairs, want []string
	for key, value := range values {
		pairs = append(pairs, key+"="+value)
	}
	put(t, pairs...)
	cloudflare := map[string]string{"cf-protocol": "quic", "cf-proxy": "http://127.0.0.1:1", "bearer-token": "auto"}
	now, _, made, err := SaveCloudflare(cloudflare)
	if err != nil || made == "" || now.BearerToken != made {
		t.Fatalf("%+v %q %v", now, made, err)
	}
	set := load(t)
	for _, key := range config.SetKeys {
		switch value, plain := values[key[0]]; {
		case key[0] == "cf-token":
			continue // It needs a real one.
		case plain && set.Value(key[0]) != value:
			t.Errorf("%s is %q, want %q", key[0], set.Value(key[0]), value)
		case !plain && set.Value(key[0]) == "":
			t.Errorf("%s has no value", key[0])
		}
		if key[0] != "allow-hosts" && key[0] != "check-command" { // The server reads these two again.
			want = append(want, key[0])
		}
	}
	if got := start.Changed(set); !slices.Equal(got, want) {
		t.Errorf("changed: %s\nwant: %s", strings.Join(got, " "), strings.Join(want, " "))
	}
	if got := set.Changed(load(t)); len(got) > 0 {
		t.Errorf("the same files: %s", got)
	}
}
