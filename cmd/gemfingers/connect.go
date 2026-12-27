package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/oauth"
	"gemfingers/internal/tunnel"
)

// These commands decide who may connect. Like the others in owner.go, none of
// them is a tool.

const pairUsage = `Usage: gemfingers pair --auto
       gemfingers pair --approve CODE
       gemfingers pair --deny CODE
       gemfingers pair [--redirect ADDRESS]

Lets one Gemini app connect during the next 15 minutes.

With --auto, Gemini needs only the address of this server. Your browser shows a
code, and you approve that code here. This is the first way to try.

Without a flag, it prints a client ID and a client secret for the dialog in
Gemini. The secret is shown only once.

The connection that you have now continues to work until the new one works.

Flags:
`

func runPair(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(errOut)
	auto := fs.Bool("auto", false, "Let Gemini connect with the address only. During these 15 minutes, everybody who knows the address can ask for your approval, so approve only the code that your browser shows")
	approve := fs.String("approve", "", "Approve the request with this code. Your browser shows it")
	deny := fs.String("deny", "", "Deny the request with this code")
	redirect := fs.String("redirect", "", "Accept only this callback address (Gemini calls it the redirect URI). Without this flag, your first approval sets it")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), pairUsage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	flags, command := map[string]bool{}, ""
	fs.Visit(func(f *flag.Flag) { flags[f.Name] = true })
	switch {
	case flags["approve"]:
		command = "pair-approve"
	case flags["deny"]:
		command = "pair-deny"
	}
	if command != "" && len(flags) == 1 {
		if first := *approve + *deny; first != "" { // The code has a space in the middle.
			text, err := instance.Control(command, url.Values{"code": {strings.Join(append([]string{first}, fs.Args()...), " ")}})
			return tell(out, errOut, text, err)
		}
	}
	if command != "" || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	query := url.Values{"redirect": {*redirect}}
	if *auto {
		query.Set("auto", "1")
	}
	text, err := instance.Control("pair", query)
	return tell(out, errOut, text, err)
}

// runConnections lists who is connected, also when the server is stopped.
func runConnections(out, errOut io.Writer) int {
	text, err := instance.Control("connections", nil)
	if errors.Is(err, instance.ErrNoControl) {
		var lines []string
		for _, client := range storedLogin().Connected() {
			lines = append(lines, client.String())
		}
		if text, err = strings.Join(lines, "\n"), nil; text == "" {
			text = i18n.T("conn.none", nil)
		}
	}
	return tell(out, errOut, text, err)
}

// runRevoke ends every connection, also when the server is stopped.
func runRevoke(out, errOut io.Writer) int {
	text, err := revokeAll()
	return tell(out, errOut, text, err)
}

func revokeAll() (string, error) {
	text, err := instance.Control("revoke", nil)
	if !errors.Is(err, instance.ErrNoControl) {
		return text, err
	}
	var cfg *config.Config
	if loaded, loadErr := config.Load(); loadErr == nil {
		cfg = &loaded
	}
	// A running server has the tokens in memory and would write them again. The server
	// of another folder has others.
	if live := instance.Find(cfg); live != nil && !live.Foreign {
		return "", errors.New(i18n.T("revoke.no_answer", map[string]any{"pid": live.PID}))
	}
	login := storedLogin()
	login.OnRevokeAll = func() string { return forgetBearer("") }
	return login.RevokeAll()
}

// storedLogin is the login of a server that does not run. It prints nothing: an
// error comes back from each call too.
func storedLogin() *oauth.Provider {
	login := oauth.New("", "", oauth.DefaultPath(), nil)
	login.Print = func(string) {}
	return login
}

func tell(out, errOut io.Writer, text string, err error) int {
	if text != "" {
		fmt.Fprintln(out, text)
	}
	if errors.Is(err, instance.ErrNoControl) {
		err = errors.New(i18n.T("pair.not_running", nil))
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

const bearerEnv = "GEMFINGERS_BEARER_TOKEN"

// findBearer returns the static bearer token, where it is set, and how to remove
// it there.
func findBearer(connect, fromFlag string) (token, source, remove string) {
	if token = strings.TrimSpace(fromFlag); token != "" {
		return token, "--bearer-token", "gemfingers serve"
	}
	if token = strings.TrimSpace(os.Getenv(bearerEnv)); token != "" {
		return token, bearerEnv, "unset " + bearerEnv
	}
	if connect != "local" {
		if settings, err := tunnel.LoadCloudflareSettings(); err == nil && settings.BearerToken != "" {
			return settings.BearerToken, tunnel.CloudflareSettingsPath(), "gemfingers config set bearer-token="
		}
	}
	return "", "", ""
}

// checkBearer refuses a static token in a mode that the internet can reach. The
// token skips the pairing, the callback address, and the owner's password, it has
// no end, and it does not show in the list of connections.
func checkBearer(connect, token, source, remove string, allowed bool) error {
	const shortest = 20
	switch {
	case connect == "local" || token == "":
		return nil
	case !allowed:
		return errors.New(i18n.T("bearer.refused", map[string]any{"source": source, "remove": remove}))
	case len(token) < shortest: // Also the word "auto", which only init and config set replace.
		return errors.New(i18n.T("bearer.short", map[string]any{"source": source, "n": shortest}))
	}
	return nil
}

// forgetBearer removes the static token from the settings file. One from a flag
// or from the environment would come back at the next start, so it says so.
func forgetBearer(fromFlag string) string {
	var notes []string
	settings, err := tunnel.LoadCloudflareSettings()
	if err == nil && settings.BearerToken != "" {
		settings.BearerToken = ""
		if _, err = tunnel.SaveCloudflareSettings(settings); err == nil {
			notes = append(notes, i18n.T("revoke.bearer", nil))
		}
	}
	if err != nil && !errors.Is(err, tunnel.ErrSettingsNotFound) {
		notes = append(notes, i18n.T("revoke.bearer_stays", map[string]any{"path": tunnel.CloudflareSettingsPath(), "error": err}))
	}
	if strings.TrimSpace(fromFlag) != "" || strings.TrimSpace(os.Getenv(bearerEnv)) != "" {
		notes = append(notes, i18n.T("revoke.bearer_start", nil))
	}
	return strings.Join(notes, "\n")
}
