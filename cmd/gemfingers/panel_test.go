package main

import (
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/settings"
	"gemfingers/internal/tui"
)

// panelHome is a data folder for the panel. Its port is not the usual one: the
// server of the person who runs this test must not be found.
func panelHome(t *testing.T) string {
	t.Helper()
	newHome(t)
	t.Setenv(bearerEnv, "")
	cfg, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Connect, cfg.PublicBaseURL, cfg.ListenPort, cfg.Workspace = "tailscale", "https://mac.example.ts.net", 22999, t.TempDir()
	if _, err := config.Write(cfg); err != nil {
		t.Fatal(err)
	}
	return config.Dir()
}

func TestThePanelWithoutAServer(t *testing.T) {
	home := panelHome(t)
	state := `{"clients":{"c1":{"client_id":"c1","client_name":"Gemini\u001b[2J","pinned_redirect_uri":"https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"}},
		"grants":{"g1":{"client_id":"c1","refresh":"00","created_at":4000000000,"expires_at":4000000100,"access":{}}}}`
	putFile(t, filepath.Join(home, "oauth.json"), state)
	putFile(t, filepath.Join(home, "phone.json"), `{"rpId":"mac.example.ts.net","login":"o@example.com","phones":[{"id":"AA==","publicKey":"AA==","name":"iPhone","added":"2026-12-26"}]}`)
	o := &owner{}
	r := o.Look()
	s := r.State
	if r.Server != tui.Stopped || r.Err != nil || r.PhonesErr != nil || len(r.Phones) != 1 || r.Phones[0].Name != "iPhone" {
		t.Fatalf("%+v", r)
	}
	if s.Address != "https://mac.example.ts.net/mcp" || s.Apps.N != 1 || strings.Contains(s.Apps.First[0].Name, "\x1b") || s.Log != filepath.Join(home, "audit.jsonl") {
		t.Fatalf("%+v", s)
	}
	if _, err := o.Level("look", ""); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("level: %v", err)
	}
	if text, err := o.Disconnect("c1"); err != nil || !strings.Contains(text, "Gemini") || o.Look().State.Apps.N != 0 {
		t.Errorf("disconnect: %q %v", text, err)
	}
	if _, err := o.Disconnect("c1"); err == nil {
		t.Error("the app is gone, and nobody says it")
	}
	if text, err := o.RemovePhone("iPhone"); err != nil || len(o.Look().Phones) != 0 {
		t.Errorf("remove: %q %v", text, err)
	}

	// The address of a quick tunnel from the last start is not valid any more.
	for connect, want := range map[string]string{"cloudflare": "", "local": "http://127.0.0.1:22999/mcp"} {
		cfg := r.Settings.Config
		if cfg.Connect = connect; connect == "cloudflare" {
			cfg.PublicBaseURL = "https://old-words.trycloudflare.com"
		}
		if got := fromFiles(cfg, false).Address; got != want {
			t.Errorf("%s: the address is %q, want %q", connect, got, want)
		}
		if connect == "cloudflare" {
			want = cfg.PublicBaseURL + "/mcp" // A server that runs and tells nothing has stored its address.
		}
		if got := fromFiles(cfg, true).Address; got != want {
			t.Errorf("%s with a server: the address is %q, want %q", connect, got, want)
		}
	}
}

func TestThePanelKnowsTheServer(t *testing.T) {
	panelHome(t)
	answer, failed := `{"connect":"tailscale","level":"wide"}`, error(nil)
	if err := instance.Record(config.Config{Connect: "tailscale", ListenPort: 22999}); err != nil {
		t.Fatal(err)
	}
	var asked []string
	stop, err := instance.ServeControl(func(command string, args url.Values) (string, error) {
		asked = append(asked, command+" "+args.Encode())
		return answer, failed
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	o := &owner{}
	if r := o.Look(); r.Server != tui.Running || r.State.Level != "wide" {
		t.Errorf("a server that runs: %+v", r)
	}
	answer = `{"url":"https://mac.example.ts.net:8444/enroll","code":"1234 5678","name":"iPhone"}`
	if got, err := o.AddPhone("iPhone"); err != nil || got.Code != "1234 5678" {
		t.Errorf("add a phone: %+v %v", got, err)
	}
	answer = "On the phone, open ..." // What an older server says.
	if _, err := o.AddPhone("iPhone"); err == nil {
		t.Error("a text is not an invitation")
	}
	answer = "Pairing is open until ... the secret is ..."
	for _, auto := range []bool{true, false} {
		if _, err := o.Pair(auto); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("a text is no ID and secret: %v", err)
		}
	}
	answer = `{"id":"an-id","secret":"a-secret"}`
	if keys, err := o.Pair(false); err != nil || keys != (instance.Keys{ID: "an-id", Secret: "a-secret"}) || asked[len(asked)-1] != "pair json=1" {
		t.Errorf("pair: %+v %v %q", keys, err, asked)
	}
	answer = "{}"
	if _, err := o.Pair(true); err != nil || asked[len(asked)-1] != "pair auto=1&json=1" {
		t.Errorf("pair with the address: %v %q", err, asked)
	}
	for yes, want := range map[bool]string{true: "pair-approve code=ABCD+EFGH&id=x", false: "pair-deny code=ABCD+EFGH&id=x"} {
		if text, err := o.Answer("x", "ABCD EFGH", yes); err != nil || text != "{}" || asked[len(asked)-1] != want {
			t.Errorf("answer: %q %v %q", text, err, asked)
		}
	}
	if _, err := o.Disconnect("x y"); err != nil || asked[len(asked)-1] != "disconnect id=x+y" {
		t.Errorf("disconnect: %v %q", err, asked)
	}
	answer, failed = "", errors.New("I do not know this command")
	if r := o.Look(); r.Server != tui.Old || r.State.Workspace == "" || r.State.Apps.N != 0 {
		t.Errorf("an older server: %+v", r)
	}
	if _, err := o.Level("look", ""); err == nil || err.Error() != "I do not know this command" {
		t.Errorf("the error of the server: %v", err)
	}
}

// What the owner reads beside the field, and nothing is saved.
func TestThePanelSaysWhatIsWrong(t *testing.T) {
	home := panelHome(t)
	o := &owner{}
	before := o.Look().Settings
	for _, wrong := range []struct {
		values map[string]string
		want   string
	}{
		{map[string]string{"port": "7676x"}, `A port is a number from 1 to 65535, not "7676x".`},
		{map[string]string{"port": "70000"}, `A port is a number from 1 to 65535, not "70000".`},
		{map[string]string{"port": ""}, `A port is a number from 1 to 65535, not "".`},
		{map[string]string{"port": "18446744073709551696"}, `A port is a number from 1 to 65535, not "18446744073709551696".`}, // 2^64 + 80
		{map[string]string{"allow-ports": "5432, x"}, `A port is a number from 1 to 65535, not "x".`},
		{map[string]string{"allow-ports": "0"}, `A port is a number from 1 to 65535, not "0".`},
		{map[string]string{"hold-ms": "5"}, `The waiting time (hold-ms) is a number from 500 to 55000 milliseconds, not "5".`},
		{map[string]string{"hold-ms": "1 s"}, `The waiting time (hold-ms) is a number from 500 to 55000 milliseconds, not "1 s".`},
		{map[string]string{"listen-host": "my-mac"}, `The listen address is an IP address, such as 127.0.0.1, or localhost, not "my-mac".`},
		{map[string]string{"allow-hosts": "https://pypi.org"}, `"https://pypi.org" is not a host name. Write it like registry.npmjs.org or *.example.com, without https:// and without a port.`},
		{map[string]string{"pass-env": "CI, A=B"}, `"A=B" is not the name of a variable. Write only names, without values, such as CI or NODE_ENV.`},
		{map[string]string{"connect": "public", "public-url": "https://"}, `Write the whole address, with https:// and the name of the host, such as https://mac.example.com, not "https://".`},
		{map[string]string{"connect": "public", "public-url": "http://a.example.com"}, `Write the whole address, with https:// and the name of the host, such as https://mac.example.com, not "http://a.example.com".`},
		{map[string]string{"connect": "public", "public-url": ""}, "The mode public needs your own address (public-url), such as https://mac.example.com"},
		{map[string]string{"connect": "public", "public-url": "https://a.example.com/x"}, "Write the address without a path. The server adds /mcp by itself."},
		{map[string]string{"connect": "public", "public-url": "https://me:pw@a.example.com"}, "The address cannot have a user name, a ? or a #."},
		{map[string]string{"connect": "internet"}, "connect must be local, tailscale, cloudflare, or public"},
		{map[string]string{"allow-ssh": "maybe"}, "allowSsh must be true or false"},
		{map[string]string{"show-home": "maybe"}, "showHome must be true or false"},
		{map[string]string{"remote-console": "maybe"}, "remoteConsole must be true or false"},
	} {
		if err := o.Check(wrong.values, nil); err == nil || err.Error() != wrong.want {
			t.Errorf("Check of %q: %v", wrong.values, err)
		}
		if _, err := o.Save(wrong.values, nil); err == nil || err.Error() != wrong.want {
			t.Errorf("Save of %q: %v", wrong.values, err)
		}
	}
	if err := o.Check(map[string]string{"bearer-token": "auto"}, nil); err != nil { // Before the owner confirms it.
		t.Error(err)
	}
	if now := o.Look().Settings; !reflect.DeepEqual(now, before) {
		t.Errorf("something was saved: %+v", now)
	}
	if _, err := os.Stat(filepath.Join(home, "cloudflare.json")); err == nil {
		t.Error("there is a cloudflare.json")
	}
}

func TestThePanelChangesTheProjectFolder(t *testing.T) {
	home := panelHome(t)
	o, base := &owner{}, t.TempDir()
	folder, file := filepath.Join(base, "My Project (1)"), filepath.Join(base, "a file")
	putFile(t, filepath.Join(folder, "x"), "")
	putFile(t, file, "")
	before, _ := os.ReadFile(filepath.Join(home, "config.json"))
	for typed, want := range map[string]string{
		filepath.Join(base, "missing"):                "There is no folder with this path: " + filepath.Join(base, "missing"),
		strings.ReplaceAll(file, " ", `\ `):           "There is no folder with this path: " + file,
		o.Look().Settings.Value("workspace") + folder: "There is no folder with this path: ", // The dragged path stands behind the old one.
		"My Project": "/path/to/project",
		"/":          "Choose one project folder: /path/to/project",
		"":           "Choose one project folder: /path/to/project",
	} {
		values := map[string]string{"workspace": typed}
		if err := o.Check(values, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Check of %q: %v", typed, err)
		}
		if _, err := o.Save(values, nil); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "config set") {
			t.Errorf("Save of %q: %v", typed, err)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(home, "config.json")); string(before) != string(after) {
		t.Errorf("a wrong folder has changed the file: %s", after)
	}
	for _, typed := range []string{folder, strings.NewReplacer(" ", `\ `, "(", `\(`, ")", `\)`).Replace(folder) + " ", "'" + folder + "'", `"` + folder + `"`} {
		saved, err := o.Save(map[string]string{"workspace": typed}, nil)
		if err != nil || saved.Settings.Config.Workspace != folder || saved.Warning != nil {
			t.Errorf("%s: %q %v %v", typed, saved.Settings.Config.Workspace, saved.Warning, err)
		}
		put, _ := config.Defaults()
		put.ListenPort, put.Workspace = 22999, base
		if _, err := config.Write(put); err != nil {
			t.Fatal(err)
		}
	}

	// The folder goes away later. Other settings can still be changed.
	if o.Look().NoFolder {
		t.Error("the folder is there")
	}
	if _, err := o.Save(map[string]string{"workspace": folder}, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(folder, folder+" old"); err != nil {
		t.Fatal(err)
	}
	if !o.Look().NoFolder {
		t.Error("nobody sees that the folder is missing")
	}
	if _, err := o.Save(map[string]string{"hold-ms": "9000"}, nil); err != nil {
		t.Error(err)
	}
}

func TestThePanelSavesSettings(t *testing.T) {
	home := panelHome(t)
	o := &owner{}
	opened := o.Look().Settings // The panel is open, and then the server adds a host.
	if _, err := settings.Save(map[string]any{"allowHosts": []string{"pypi.org"}}, nil); err != nil {
		t.Fatal(err)
	}
	saved, err := o.Save(map[string]string{"hold-ms": "9000", "cf-token": "", "cf-protocol": "http2"}, nil)
	if err != nil || saved.Warning != nil || saved.Made != "" {
		t.Fatalf("%+v %v", saved, err)
	}
	now := o.Look().Settings
	if now.Config.HoldMs != 9000 || strings.Join(now.Config.Policy.AllowHosts, " ") != "pypi.org" || now.Cloudflare.Protocol != "http2" {
		t.Errorf("the file has %+v", now)
	}
	if got := opened.Changed(now); !slices.Equal(got, []string{"hold-ms", "cf-protocol"}) {
		t.Errorf("a server with the old settings must start again for %q", got)
	}

	before, _ := os.ReadFile(filepath.Join(home, "config.json"))
	for _, wrong := range []map[string]string{
		{"port": "x"}, {"port": "0"}, {"hold-ms": "1"}, {"workspace": "/"}, {"connect": "public", "public-url": ""}, {"public-url": "http://a.example.com"},
		{"allow-ports": "99999999"}, {"cf-token": "no token"}, {"cf-proxy": "ftp://x"}, {"cf-protocol": "tcp"},
	} {
		if err := o.Check(wrong, nil); err == nil {
			t.Errorf("%v is good for Check", wrong)
		}
		if _, err := o.Save(wrong, nil); err == nil {
			t.Errorf("%v was saved", wrong)
		}
	}
	after, _ := os.ReadFile(filepath.Join(home, "config.json"))
	if string(before) != string(after) || o.Look().Settings.Cloudflare != now.Cloudflare {
		t.Errorf("a wrong value has changed the file: %s", after)
	}

	// The field showed only pypi.org, and then "gemfingers allow" added a host.
	was := map[string]string{"allow-hosts": "pypi.org"}
	if code := runAllow([]string{"added.example.com"}, io.Discard, io.Discard); code != 0 {
		t.Fatal(code)
	}
	for _, step := range [][2]string{{"pypi.org, new.example.com", "added.example.com,new.example.com,pypi.org"}, {"", "added.example.com,new.example.com"}} {
		saved, err = o.Save(map[string]string{"allow-hosts": step[0]}, was)
		if got := saved.Settings.Value("allow-hosts"); err != nil || got != step[1] {
			t.Errorf("%q: got %q, want %q, %v", step[0], got, step[1], err)
		}
	}

	saved, err = o.Save(map[string]string{"bearer-token": "auto"}, nil)
	if err != nil || len(saved.Made) < 20 || saved.Settings.Cloudflare.BearerToken != saved.Made {
		t.Errorf("a new token: %+v %v", saved, err)
	}
	defer func(old func() string) { findTailscale = old }(findTailscale)
	hidden := 0
	findTailscale = func() string { hidden++; return "/usr/bin/false" }
	if saved, err = o.Save(map[string]string{"approval-page": "off"}, nil); err != nil || hidden != 1 || saved.Warning == nil {
		t.Errorf("the page of a server that crashed: %+v %v, %d", saved.Warning, err, hidden)
	}
}

// The browser here is a script: the real one belongs to the person who runs the test.
func TestThePanelOpensOnlyAWebAddress(t *testing.T) {
	name := map[string]string{"darwin": "open", "linux": "xdg-open"}[goruntime.GOOS]
	if name == "" {
		t.Skip("no script for this system")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir) // Nothing else is in it.
	o := &owner{}
	const console = "http://127.0.0.1:7676/web"
	if o.Open(console) {
		t.Error("without a program, nothing can open")
	}
	seen := filepath.Join(dir, "seen")
	script := func(code string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nprintf '%s|' \"$@\" >>'"+seen+"'\nexit "+code+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script("0")
	for _, bad := range []string{"", "/etc/passwd", "-a", "file:///etc/passwd", "ssh://host", "http://", "127.0.0.1:7676/web"} {
		if o.Open(bad) {
			t.Errorf("%q was opened", bad)
		}
	}
	if !o.Open(console) {
		t.Error("the address was not opened")
	}
	if raw, _ := os.ReadFile(seen); string(raw) != console+"|" {
		t.Errorf("the browser got %q", raw)
	}
	script("1")
	if o.Open(console) {
		t.Error("the browser did not open, and nobody says it")
	}
}
