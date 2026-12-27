package tunnel

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gemfingers/internal/i18n"
)

// fakeTailscale is a program in the folder of the test. It never talks to the
// real one. It writes down its arguments and answers with the texts given here.
func fakeTailscale(t *testing.T, status, serve, onServe string) (program string, calls func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the program of the test is a shell script")
	}
	dir := t.TempDir()
	program, log := filepath.Join(dir, "tailscale"), filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
echo "$*" >>'%s'
case "$*" in
"status --json") cat <<'END'
%s
END
;;
"serve status --json") cat <<'END'
%s
END
;;
"serve --bg"*) %s ;;
esac
`, log, status, serve, onServe)
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, func() []string {
		data, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
}

const (
	runs      = `{"BackendState":"Running","Self":{"DNSName":"Mac.Example.ts.net."}}`
	funnel443 = `"TCP":{"443":{"HTTPS":true}%s},"Web":{"mac.example.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:7676"}}}%s},"AllowFunnel":{"mac.example.ts.net:443":true%s}`
	openCall  = "serve --bg --yes --https=8444 http://127.0.0.1:7710"
	closeCall = "serve --https=8444 off"
)

func TestThePageIsShownOnlyInTheTailnet(t *testing.T) {
	i18n.Set("en")
	page := func(address, handlers string) string {
		return fmt.Sprintf(`,"%s":{"Handlers":{%s}}`, address, handlers)
	}
	const own = `"/":{"Proxy":"http://127.0.0.1:7710"}`
	for name, c := range map[string]struct{ serve, refused string }{
		"nothing is served":       {`null`, ""},
		"an empty status":         {`{}`, ""},
		"only Funnel for MCP":     {"{" + fmt.Sprintf(funnel443, "", "", "") + "}", ""},
		"left from a crash":       {"{" + fmt.Sprintf(funnel443, `,"8444":{"HTTPS":true}`, page("mac.example.ts.net:8444", own), `,"mac.example.ts.net:8444":false`) + "}", ""},
		"8444 is public":          {"{" + fmt.Sprintf(funnel443, "", page("mac.example.ts.net:8444", own), `,"mac.example.ts.net:8444":true`) + "}", "Port 8444 is public in Tailscale. Run: tailscale funnel --https=8444 off"},
		"public from a terminal":  {`{"Foreground":{"x":{"AllowFunnel":{"mac.example.ts.net:8444":true}}}}`, "Port 8444 is public"},
		"another page":            {"{" + fmt.Sprintf(funnel443, "", page("mac.example.ts.net:8444", `"/":{"Proxy":"http://127.0.0.1:3000"}`), "") + "}", "tailscale serve --https=8444 off"},
		"another page beside it":  {"{" + fmt.Sprintf(funnel443, "", page("mac.example.ts.net:8444", own+`,"/notes":{"Proxy":"http://127.0.0.1:3000"}`), "") + "}", "shows something else"},
		"another kind of service": {`{"TCP":{"8444":{"TCPForward":"127.0.0.1:22"}}}`, "shows something else"},
		"no JSON":                 {`Funnel on`, "serve status"},
		"nothing":                 {``, "serve status"},
	} {
		program, calls := fakeTailscale(t, runs, c.serve, "true")
		tail := &Tailnet{Program: program, Port: 8444, Local: 7710}
		host, err := tail.Open(context.Background())
		if c.refused == "" {
			if err != nil || host != "mac.example.ts.net" || calls()[2] != openCall {
				t.Errorf("%s: %q %v %q", name, host, err, calls())
			}
			if err := tail.Close(); err != nil || calls()[3] != closeCall {
				t.Errorf("%s: not closed: %v %q", name, err, calls())
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.refused) {
			t.Errorf("%s: %v", name, err)
		}
		_ = tail.Close()
		if len(calls()) != 2 { // What the owner has there stays as it is.
			t.Errorf("%s: it changed something: %q", name, calls())
		}
	}
}

// "config set approval-page=off" may take away only our own page.
func TestRemoveLeavesTheOtherPagesOfTheOwner(t *testing.T) {
	i18n.Set("en")
	at := func(handlers string) string {
		return fmt.Sprintf(`{"Web":{"mac.example.ts.net:8444":{"Handlers":{%s}}}}`, handlers)
	}
	const own, other = `"/":{"Proxy":"http://127.0.0.1:7710"}`, `"/":{"Proxy":"http://127.0.0.1:3000"}`
	for name, c := range map[string]struct {
		serve   string
		removes bool
		says    string
	}{
		"our page":             {at(own), true, ""},
		"nothing":              {"{}", false, ""},
		"another page":         {at(other), false, "shows something else"},
		"another page beside":  {at(own + `,"/notes":{"Path":"/notes"}`), false, "shows something else"},
		"our page, now public": {strings.Replace(at(own), "{", `{"AllowFunnel":{"mac.example.ts.net:8444":true},`, 1), false, "is public"},
	} {
		program, calls := fakeTailscale(t, runs, c.serve, "true")
		err := (&Tailnet{Program: program, Port: 8444, Local: 7710}).Remove()
		if (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		if removed := calls()[len(calls())-1] == closeCall; removed != c.removes {
			t.Errorf("%s: %q", name, calls())
		}
	}
}

func TestTailscaleThatDoesNotWork(t *testing.T) {
	i18n.Set("en")
	for name, c := range map[string]struct{ status, onServe, want string }{
		"no name":     {`{"BackendState":"NeedsLogin","Self":{"DNSName":""}}`, "true", "not connected"},
		"no JSON":     {`logged out`, "true", "not connected"},
		"serve fails": {runs, `echo "access denied" >&2; exit 1`, "access denied"},
		// It prints an address for the owner, and its child keeps the output open.
		"serve waits": {runs, `echo "visit https://login.example/f/serve"; sleep 30`, "visit https://login.example/f/serve"},
	} {
		program, calls := fakeTailscale(t, c.status, "{}", c.onServe)
		tail := &Tailnet{Program: program, Port: 8444, Local: 7710, Limit: time.Second}
		start := time.Now()
		_, err := tail.Open(context.Background())
		if err == nil || !strings.Contains(err.Error(), c.want) || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %v after %s", name, err, time.Since(start))
		}
		_ = tail.Close()
		// After a call that failed in the middle, nothing may stay.
		if last := calls()[len(calls())-1]; strings.HasPrefix(name, "serve") != (last == closeCall) {
			t.Errorf("%s: the last call is %q", name, last)
		}
	}
	if _, err := (&Tailnet{}).Open(context.Background()); err == nil || (&Tailnet{}).Remove() != nil {
		t.Error("without the program")
	}
}
