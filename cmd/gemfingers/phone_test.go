package main

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/instance"
	"gemfingers/internal/qr"
)

// No test of this package may reach the real program: a server of the owner can
// use it on this computer.
func init() { findTailscale = func() string { return "" } }

func phoneSays(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := runPhone(args, &out, &errOut)
	return code, out.String() + errOut.String()
}

func TestPhoneCommands(t *testing.T) {
	newHome(t)
	for _, c := range []struct {
		args string
		code int
		want string
	}{
		{"", 2, "Usage: gemfingers phone add [NAME]"},
		{"--help", 0, "Usage: gemfingers phone add [NAME]"},
		{"add --help", 2, "Usage:"},
		{"remove", 2, "Usage:"},
		{"list all", 2, "Usage:"},
		{"delete phone", 2, "Usage:"},
		{"add", 1, "gemfingers config set approval-page=tailnet"},
		{"list", 0, "No phone can approve. To add one, run: gemfingers phone add"},
		{"remove My phone", 1, "My phone is not in the list"},
	} {
		if code, text := phoneSays(t, strings.Fields(c.args)...); code != c.code || !strings.Contains(text, c.want) {
			t.Errorf("phone %s: exit %d, %s", c.args, code, text)
		}
	}
	file := filepath.Join(config.Dir(), "phone.json")
	putFile(t, file, `{"rpId":"mac.example.ts.net","login":"owner@example.com","phones":[{"id":"QUE=","publicKey":"QUE=","name":"My phone","added":"2026-12-26 10:00"}]}`)
	if code, text := phoneSays(t, "list"); code != 0 || !strings.Contains(text, "My phone  (2026-12-26 10:00)") || !strings.Contains(text, "owner@example.com") {
		t.Errorf("list: %d %s", code, text)
	}
	if code, text := phoneSays(t, "remove", "My", "phone"); code != 0 || !strings.Contains(text, "My phone cannot approve any more") {
		t.Errorf("remove: %d %s", code, text)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("the list stays without a phone")
	}
}

// After a crash of the server, Tailscale still shows the page.
func TestSwitchingThePageOffHidesIt(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the program of the test is a shell script")
	}
	defer func(old func() string) { findTailscale = old }(findTailscale)
	dir := t.TempDir()
	program, log := filepath.Join(dir, "tailscale"), filepath.Join(dir, "calls")
	findTailscale = func() string { return program }
	set := func(value, proxy string) (string, string) {
		t.Helper()
		_ = os.Remove(log)
		script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>'%s'\n[ \"$2\" = status ] && echo '{\"Web\":{\"mac.example.ts.net:8444\":{\"Handlers\":{\"/\":{\"Proxy\":\"%s\"}}}}}'\nexit 0\n", log, proxy)
		if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		code, text := said(t, "gemfingers config set approval-page="+value)
		if code != 0 {
			t.Fatal(text)
		}
		calls, _ := os.ReadFile(log)
		return string(calls), text
	}
	newHome(t)
	if code, text := said(t, "gemfingers init --connect tailscale --workspace "+t.TempDir()); code != 0 {
		t.Fatal(text)
	}
	const status, off = "serve status --json\n", "serve --https=8444 off\n"
	if calls, _ := set("tailnet", "http://127.0.0.1:7710"); calls != "" {
		t.Errorf("switching it on: %q", calls)
	}
	if calls, text := set("off", "http://127.0.0.1:7710"); calls != status+off || strings.Contains(text, "The approval page is off") {
		t.Errorf("our page: %q %s", calls, text)
	}
	if calls, text := set("off", "http://127.0.0.1:3000"); calls != status || !strings.Contains(text, "shows something else") {
		t.Errorf("a page of the owner: %q %s", calls, text)
	}
	if cfg, err := config.Load(); err != nil || cfg.PhonePage {
		t.Errorf("the setting: %+v %v", cfg.PhonePage, err)
	}
}

// A terminal gets a QR code that opens the page with the code in it. A pipe, a
// narrow window, and a server of an older version get only the text.
func TestPhoneAddShowsAQRCode(t *testing.T) {
	newHome(t)
	const page = "https://mac.example.ts.net:8444/enroll"
	reply := `{"url":"` + page + `","code":"1234 5678","name":"iPhone"}`
	if err := instance.Record(config.Config{Connect: "local", ListenPort: 7676}); err != nil {
		t.Fatal(err)
	}
	var asked string
	stop, err := instance.ServeControl(func(command string, args url.Values) (string, error) {
		asked = command + "?" + args.Encode()
		return reply, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	code, need, err := qr.Lines(page+"#12345678", 4)
	if err != nil {
		t.Fatal(err)
	}
	for width, drawn := range map[int]bool{0: false, need - 1: false, need: true} {
		text, err := invitePhone("iPhone", width)
		if err != nil || strings.Contains(text, strings.Join(code, "\n")) != drawn || strings.Contains(text, "\x1b") != drawn {
			t.Errorf("width %d: %v %q", width, err, text)
		}
		if !strings.Contains(text, page+" and enter 1234 5678.") {
			t.Errorf("width %d: no address to type: %q", width, text)
		}
	}
	if asked != "phone-add?json=1&name=iPhone" {
		t.Errorf("the server was asked for %s", asked)
	}
	reply = "On the phone, open something"
	if text, err := invitePhone("iPhone", 80); err != nil || text != reply {
		t.Errorf("an older server: %q %v", text, err)
	}
}
