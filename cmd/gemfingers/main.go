package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"

	"gemfingers/internal/auth"
	"gemfingers/internal/checkpoint"
	"gemfingers/internal/codemode"
	"gemfingers/internal/config"
	"gemfingers/internal/doctor"
	"gemfingers/internal/gitpush"
	"gemfingers/internal/i18n"
	"gemfingers/internal/instance"
	"gemfingers/internal/pathid"
	"gemfingers/internal/runtime"
	"gemfingers/internal/server"
	"gemfingers/internal/settings"
	"gemfingers/internal/setup"
	"gemfingers/internal/tools"
	"gemfingers/internal/tui"
	"gemfingers/internal/tunnel"
	"gemfingers/internal/version"
)

func main() {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	i18n.Activate()
	if len(os.Args) < 2 {
		if !isTTY() {
			usage(os.Stderr)
			os.Exit(2)
		}
		os.Exit(runPanel())
	}
	if code, done := explain(os.Args[1], os.Args[2:]); done {
		os.Exit(code)
	}
	switch os.Args[1] {
	case "stdio":
		os.Exit(runStdio(os.Args[2:]))
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "setup":
		os.Exit(runTUI(false, resolveAuditLog("", false)))
	case "init":
		os.Exit(runInit(os.Args[2:]))
	case "doctor", "status":
		code, text := doctor.Report()
		fmt.Println(text)
		os.Exit(code)
	case "password":
		os.Exit(runPassword())
	case "url":
		os.Exit(runURL())
	case "stop":
		os.Exit(runStop())
	case "config":
		os.Exit(runConfig(os.Args[2:]))
	case "open", "projects", "checkpoints", "trust", "git-settings", "allow", "level", "phone", "push", "pair", "connections", "revoke":
		os.Exit(runOwner(os.Args[1], os.Args[2:]))
	case "version", "--version", "-version":
		fmt.Printf("gemfingers %s\n", version.Version)
	case "help", "--help", "-h":
		os.Exit(runHelp(os.Args[2:], os.Stdout))
	default:
		fmt.Println(i18n.T("cli.help", nil))
		os.Exit(2)
	}
}

// plainCommands take no arguments.
var plainCommands = map[string]string{
	"setup":       "Opens the setup screen to change the configuration.",
	"doctor":      "Checks the configuration and the tunnel.",
	"status":      "Checks the configuration and the tunnel. It is the same as doctor.",
	"password":    "Shows the owner password and copies it to the clipboard.",
	"url":         "Shows the address that Gemini on the web needs.",
	"stop":        "Stops the running server and every command that it started.",
	"connections": "Lists the connected apps and when each one was last used, also when the server is stopped.",
	"revoke":      "Ends every connection now and deletes the static Bearer token, also when the server is\nstopped. To connect Gemini again, run: gemfingers pair --auto",
	"version":     "Prints the version.",
}

// configUsage explains "gemfingers config" and names all its keys.
func configUsage() string {
	var b strings.Builder
	b.WriteString(`Usage: gemfingers config [show|path|set <key=value ...>]
Examples:
  gemfingers config show
  gemfingers config path
  gemfingers config set workspace=/path/to/project language=zh
  gemfingers config set allow-ports=5432
  gemfingers config set cf-token=CF_TUNNEL_TOKEN cf-protocol=http2
Keys for config set:
`)
	for _, key := range config.SetKeys {
		fmt.Fprintf(&b, "  %-15s %s\n", key[0], key[1])
	}
	b.WriteString("An empty value, such as allow-ports=, clears a list. A running server uses new allow-hosts and check-command at once. Everything else needs a restart.\n")
	return b.String()
}

// explain answers a request for help before the command can do anything. Somebody
// who types "revoke --help" wants to read first. A help flag counts at every
// place: as the value of another flag it would become a password or an address.
func explain(command string, args []string) (code int, done bool) {
	if slices.ContainsFunc(args, func(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }) {
		return runHelp([]string{command}, os.Stdout), true
	}
	if _, plain := plainCommands[command]; plain && len(args) > 0 {
		runHelp([]string{command}, os.Stderr)
		return 2, true
	}
	return 0, false
}

// unknownWord refuses a word that is left after the flags. Without this check
// "serve --yolo false" starts with YOLO and ignores the rest of the line.
func unknownWord(fs *flag.FlagSet) bool {
	if fs.NArg() == 0 {
		return false
	}
	fmt.Fprintf(fs.Output(), "gemfingers %s does not know %q, so it did nothing. See: gemfingers help %s\n", fs.Name(), fs.Arg(0), fs.Name())
	return true
}

func runHelp(args []string, out io.Writer) int {
	if len(args) > 0 {
		if text, plain := plainCommands[args[0]]; plain {
			fmt.Fprintf(out, "Usage: gemfingers %s\n\n%s\n", args[0], text)
			return 0
		}
		switch args[0] {
		case "stdio":
			fs, _ := newStdioFlagSet(out)
			fs.Usage()
			return 0
		case "serve":
			fs, _ := newServeFlagSet(out)
			fs.Usage()
			return 0
		case "init":
			_ = runInitWithOutput([]string{"-h"}, out)
			return 0
		case "open", "projects", "checkpoints", "trust", "git-settings", "allow", "level", "phone", "push", "pair":
			runOwner(args[0], []string{"-h"})
			return 0
		case "config":
			fmt.Fprint(out, configUsage())
			return 0
		}
	}
	fmt.Fprintln(out, i18n.T("cli.help", nil))
	return 0
}

func usage(out *os.File) { fmt.Fprintln(out, i18n.T("cli.help", nil)) }

func isTTY() bool {
	return fileIsTerminal(os.Stdin)
}

// fileIsTerminal matches Python sys.stdin.isatty. /dev/null is a character
// device, so a ModeCharDevice check would treat it as a terminal and the
// setup UI would then fail.
func fileIsTerminal(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

// runTUI opens the setup form.
func runTUI(startIfSaved bool, auditPath string) int {
	var existing *config.Config
	if cfg, err := config.Load(); err == nil {
		existing = &cfg
		i18n.ApplyConfig(cfg.Language)
	}
	result, err := tui.Run(existing, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if result == nil {
		return 0
	}
	i18n.ApplyConfig(result.Config.Language)
	if result.Start || startIfSaved { // The owner has just chosen the folder.
		return runApp(serveArgs(auditPath), tui.Opening{Start: true})
	}
	fmt.Println(i18n.T("cli.written", map[string]any{"path": result.Path}))
	fmt.Println(strings.Join(setup.ClientLines(result.Config), "\n"))
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": result.Token}))
	return 0
}

func runInit(args []string) int {
	return runInitWithOutput(args, os.Stderr)
}

func runInitWithOutput(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	connect := fs.String("connect", "", "Connection mode: local, tailscale, cloudflare, or public")
	public := fs.String("public-url", "", "Public https origin (required for public mode)")
	port := fs.Int("port", config.DefaultPort, "HTTP listen port")
	host := fs.String("listen-host", "", "HTTP listen address: an IP address or localhost")
	workspace := fs.String("workspace", "", "Project folder bound to this server (required)")
	language := fs.String("language", "", "UI/CLI language: en or zh")
	cfToken := fs.String("cf-token", "", "Cloudflare Named Tunnel token (saved 0600 in cloudflare.json; omit for trycloudflare)")
	cfTokenStdin := fs.Bool("cf-token-stdin", false, "Read Cloudflare Named Tunnel token from stdin")
	cfProtocol := fs.String("cf-protocol", "", "Cloudflare transport protocol: auto, http2, or quic")
	cfProxy := fs.String("cf-proxy", "", "Outbound proxy URL for cloudflared (http/https/socks5)")
	bearerToken := fs.String("bearer-token", "", "Optional static Bearer token for remote MCP clients (or 'auto')")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if unknownWord(fs) {
		return 2
	}
	example := initExample(*connect, *public)
	if *connect == "" {
		fmt.Fprintln(os.Stderr, "init needs --connect and --workspace, for example: "+example)
		return 2
	}
	if *connect == "public" && *public == "" {
		fmt.Fprintln(os.Stderr, "The public mode needs --public-url, for example: "+example)
		return 2
	}
	if err := checkInitWorkspace(*workspace, example); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	rawCFToken := strings.TrimSpace(*cfToken)
	if rawCFToken == "" && *cfTokenStdin {
		data, readErr := io.ReadAll(os.Stdin)
		if readErr != nil {
			fmt.Fprintf(os.Stderr, "failed to read --cf-token-stdin: %v\n", readErr)
			return 1
		}
		rawCFToken = strings.TrimSpace(string(data))
	}
	cfg, err := setup.FromForm(*connect, fmt.Sprint(*port), *public, *workspace, *language, config.DefaultHold)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *host != "" {
		i18n.ApplyConfig(cfg.Language)
		if cfg.ListenHost, err = config.ListenAddress(*host); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	old, oldErr := config.Load()
	if oldErr == nil {
		cfg.Keep(old)
	} else if !errors.Is(oldErr, config.ErrNotFound) {
		fmt.Fprintln(os.Stderr, "The old config.json could not be read, so none of its settings are kept.", oldErr)
	}
	var cfSettings *tunnel.CloudflareSettings
	var generatedBearer string
	if rawCFToken != "" || strings.TrimSpace(*cfProtocol) != "" || strings.TrimSpace(*cfProxy) != "" || strings.TrimSpace(*bearerToken) != "" {
		var existing tunnel.CloudflareSettings
		if loaded, loadErr := tunnel.LoadCloudflareSettings(); loadErr == nil {
			existing = loaded
		}
		if rawCFToken != "" {
			existing.Token = rawCFToken
		}
		if strings.TrimSpace(*cfProtocol) != "" {
			existing.Protocol = *cfProtocol
		}
		if strings.TrimSpace(*cfProxy) != "" {
			existing.Proxy = *cfProxy
		}
		if bTok := strings.TrimSpace(*bearerToken); bTok != "" {
			if strings.EqualFold(bTok, "auto") {
				gen, genErr := tunnel.GenerateBearerToken()
				if genErr != nil {
					fmt.Fprintln(os.Stderr, genErr)
					return 1
				}
				existing.BearerToken = gen
				generatedBearer = gen
			} else {
				existing.BearerToken = bTok
			}
		}
		cfSettings = &existing
	}
	if cfSettings != nil {
		if _, err := tunnel.SaveCloudflareSettings(*cfSettings); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		loaded, _ := tunnel.LoadCloudflareSettings()
		cfSettings = &loaded
	}
	path, err := config.Write(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(i18n.T("cli.written", map[string]any{"path": path}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	if kept := cfg.Reach(); len(kept) > 0 {
		fmt.Println(i18n.T("cli.kept", map[string]any{"settings": strings.Join(kept, " ")}))
	}
	if old.RemoteConsole && !cfg.RemoteConsole {
		fmt.Println(i18n.T("cli.console_closed", nil))
	}
	if oldErr == nil {
		fmt.Println(i18n.T("cli.restart_hint", nil))
	}
	if cfSettings != nil && !cfSettings.IsEmpty() {
		printCloudflareSettingsSummary(*cfSettings, generatedBearer)
	}
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	if !created {
		fmt.Println(i18n.T("cli.password_reused", nil))
	}
	return 0
}

func runPassword() int {
	if cfg, err := config.Load(); err == nil {
		i18n.ApplyConfig(cfg.Language)
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if created {
		fmt.Println(i18n.T("cli.password_new", nil))
	}
	fmt.Println(token)
	if auth.CopyToClipboard(token) {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_copied", nil))
	} else {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_paste", nil))
	}
	return 0
}

func runURL() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	endpoint := config.ResolveEndpoint(cfg)
	urls := endpoint.MCPURLs
	if live := instance.Find(&cfg); live != nil && len(live.MCPURLs) > 0 {
		urls = live.MCPURLs
	}
	var public []string
	for _, url := range urls {
		if strings.HasPrefix(url, "https://") {
			public = append(public, url)
		}
	}
	if len(public) > 0 {
		fmt.Println(public[len(public)-1])
		return 0
	}
	if len(urls) > 0 {
		fmt.Println(urls[0])
	}
	if cfg.Connect != "local" {
		fmt.Fprintln(os.Stderr, i18n.T("cli.url_after_start", nil))
	}
	return 0
}

func runStop() int {
	var cfg *config.Config
	if loaded, err := config.Load(); err == nil {
		cfg = &loaded
		i18n.ApplyConfig(loaded.Language)
	}
	live := instance.Stop(cfg)
	if live == nil {
		fmt.Println(i18n.T("cli.not_running", nil))
		return 0
	}
	if live.Foreign {
		fmt.Fprintln(os.Stderr, i18n.T("cli.stop_foreign", map[string]any{"pid": live.PID, "port": live.ListenPort, "folder": config.Dir()}))
		return 1
	}
	fmt.Println(i18n.T("cli.stopped", map[string]any{"pid": live.PID, "host": live.ListenHost, "port": live.ListenPort}))
	return 0
}

// initExample is a complete init command for the mode that the user chose.
func initExample(connect, public string) string {
	if connect == "" {
		connect = "local"
	}
	if connect == "public" && public == "" {
		public = "https://space.example.com"
	}
	command := "gemfingers init --connect " + connect
	if public != "" {
		command += " --public-url " + public
	}
	return command + " --workspace /path/to/project"
}

func checkInitWorkspace(workspace, example string) error {
	if strings.TrimSpace(workspace) == "" {
		return config.CheckWorkspaceFor("", example)
	}
	expanded, err := config.ExpandWorkspace(workspace)
	if err != nil {
		return err
	}
	return config.CheckWorkspaceFor(expanded, example)
}

func runConfig(args []string) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		return runHelp([]string{"config"}, os.Stdout)
	}
	action := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		rest = args[1:]
	}
	if action != "set" && len(rest) > 0 {
		fmt.Fprint(os.Stderr, configUsage())
		return 2
	}
	switch action {
	case "path":
		fmt.Println(config.Path())
		return 0
	case "show", "":
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		i18n.ApplyConfig(cfg.Language)
		fmt.Println(i18n.T("cli.config_file", map[string]any{"path": config.Path()}))
		fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
		fmt.Println(pretty(cfg))
		if reach := cfg.Reach(); len(reach) > 0 {
			fmt.Println(i18n.T("cli.reach", nil))
			fmt.Println("  " + strings.Join(reach, "\n  "))
		}
		if cf, cfErr := tunnel.LoadCloudflareSettings(); cfErr == nil && !cf.IsEmpty() {
			fmt.Println()
			fmt.Printf("Cloudflare settings (%s):\n", tunnel.CloudflareSettingsPath())
			printCloudflareSettingsSummary(cf, "")
		}
		if live := instance.Find(&cfg); live != nil {
			fmt.Println()
			fmt.Println(instance.Format(*live))
		}
		return 0
	case "set":
		return runConfigSet(rest)
	default:
		fmt.Fprintln(os.Stderr, i18n.T("cli.config_usage", nil))
		return 1
	}
}

func runConfigSet(args []string) int {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	connect := fs.String("connect", "", "")
	public := fs.String("public-url", "", "")
	port := fs.Int("port", 0, "")
	host := fs.String("listen-host", "", "")
	workspace := fs.String("workspace", "", "")
	hold := fs.Int("hold-ms", 0, "")
	language := fs.String("language", "", "")
	cfToken := fs.String("cf-token", "", "")
	cfProtocol := fs.String("cf-protocol", "", "")
	cfProxy := fs.String("cf-proxy", "", "")
	bearerToken := fs.String("bearer-token", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	for i, word := range args {
		// "bearer-token --port" and "--bearer-token --port" would store the flag as
		// the token. Every flag here takes a value, so none may follow another one.
		isValue := i > 0 && strings.HasPrefix(args[i-1], "-") && !strings.Contains(args[i-1], "=")
		if strings.HasPrefix(word, "-") && (isValue || i >= len(args)-fs.NArg()) {
			fmt.Fprintf(os.Stderr, "gemfingers config set does not know %q, so it did nothing. If it is a value, write key=value. See: gemfingers help config\n", word)
			return 2
		}
	}
	restPairs, cfUpdates := splitCloudflareSetPairs(fs.Args())
	if flagWasSet(args, "--cf-token") {
		cfUpdates["cf-token"] = *cfToken
	}
	if flagWasSet(args, "--cf-protocol") {
		cfUpdates["cf-protocol"] = *cfProtocol
	}
	if flagWasSet(args, "--cf-proxy") {
		cfUpdates["cf-proxy"] = *cfProxy
	}
	if flagWasSet(args, "--bearer-token") {
		cfUpdates["bearer-token"] = *bearerToken
	}

	updates, err := config.ParseSetPairs(restPairs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *connect != "" {
		updates["connect"] = *connect
	}
	if fs.Lookup("public-url") != nil && publicSet(args) {
		if *public == "" {
			updates["publicBaseUrl"] = nil
		} else {
			updates["publicBaseUrl"] = *public
		}
	}
	if *port != 0 {
		updates["listenPort"] = *port
	}
	if *workspace != "" {
		updates["workspace"] = *workspace
	}
	if publicSetHost(args) {
		if *host == "" {
			updates["listenHost"] = nil
		} else {
			updates["listenHost"] = *host
		}
	}
	if *hold != 0 {
		updates["holdMs"] = *hold
	}
	if *language != "" {
		updates["language"] = *language
	}
	if len(updates) == 0 && len(cfUpdates) == 0 {
		fmt.Fprintln(os.Stderr, i18n.T("cli.no_set_items", nil))
		return 1
	}

	if len(cfUpdates) > 0 {
		now, cfPath, generatedBearer, err := settings.SaveCloudflare(cfUpdates)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if now.IsEmpty() {
			fmt.Printf("Cleared Cloudflare settings (%s)\n", cfPath)
		} else {
			fmt.Printf("Wrote %s (mode 0600)\n", cfPath)
			printCloudflareSettingsSummary(now, generatedBearer)
		}
	}

	if len(updates) == 0 {
		fmt.Println(i18n.T("cli.restart_hint", nil))
		return 0
	}
	saved, err := settings.Save(updates, hidePhonePage)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(saved.Config.Language)
	fmt.Println(i18n.T("cli.written", map[string]any{"path": saved.Path}))
	fmt.Println(strings.Join(setup.ClientLines(saved.Config), "\n"))
	if saved.PageError != nil {
		fmt.Fprintln(os.Stderr, i18n.T("phone.off", map[string]any{"reason": saved.PageError}))
	}
	if len(cfUpdates) > 0 || saved.Restart {
		fmt.Println(i18n.T("cli.restart_hint", nil))
	}
	return 0
}

func flagWasSet(args []string, name string) bool {
	prefix := name + "="
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, prefix) {
			return true
		}
	}
	return false
}

func splitCloudflareSetPairs(pairs []string) ([]string, map[string]string) {
	cfKeyMap := map[string]string{
		"cf-token": "cf-token", "cftoken": "cf-token", "cf_token": "cf-token",
		"cf-protocol": "cf-protocol", "cfprotocol": "cf-protocol", "cf_protocol": "cf-protocol", "protocol": "cf-protocol",
		"cf-proxy": "cf-proxy", "cfproxy": "cf-proxy", "cf_proxy": "cf-proxy", "proxy": "cf-proxy",
		"bearer-token": "bearer-token", "bearertoken": "bearer-token", "bearer_token": "bearer-token",
	}
	cfUpdates := map[string]string{}
	if len(pairs) == 2 && !strings.Contains(pairs[0], "=") && !strings.Contains(pairs[1], "=") {
		if canon, ok := cfKeyMap[strings.ToLower(strings.TrimSpace(pairs[0]))]; ok {
			cfUpdates[canon] = strings.TrimSpace(pairs[1])
			return nil, cfUpdates
		}
	}
	var rest []string
	for _, item := range pairs {
		if k, v, hasEq := strings.Cut(item, "="); hasEq {
			if canon, ok := cfKeyMap[strings.ToLower(strings.TrimSpace(k))]; ok {
				cfUpdates[canon] = strings.TrimSpace(v)
				continue
			}
		}
		rest = append(rest, item)
	}
	return rest, cfUpdates
}

func printCloudflareSettingsSummary(s tunnel.CloudflareSettings, generatedBearer string) {
	if s.Token != "" {
		fmt.Printf("  CF Tunnel ID:    %s\n", s.TunnelID)
		fmt.Printf("  CF Tunnel Token: %s\n", tunnel.MaskSecret(s.Token))
	} else {
		fmt.Println("  CF Tunnel Mode:  trycloudflare (quick tunnel; set --cf-token for a fixed domain)")
	}
	if s.Protocol != "" {
		fmt.Printf("  CF Protocol:     %s\n", s.Protocol)
	}
	if s.Proxy != "" {
		fmt.Printf("  CF Proxy:        %s\n", tunnel.MaskProxyURL(s.Proxy))
	}
	if generatedBearer != "" {
		fmt.Printf("  Bearer Token:    %s (save this; masked in future output)\n", generatedBearer)
	} else if s.BearerToken != "" {
		fmt.Printf("  Bearer Token:    %s\n", tunnel.MaskSecret(s.BearerToken))
	}
	if s.BearerToken != "" {
		fmt.Println("                   It skips the login, so the remote modes start only with: gemfingers serve --allow-bearer-without-login")
	}
}

func publicSet(args []string) bool {
	for _, arg := range args {
		if arg == "--public-url" || strings.HasPrefix(arg, "--public-url=") {
			return true
		}
	}
	return false
}

func publicSetHost(args []string) bool {
	for _, arg := range args {
		if arg == "--listen-host" || strings.HasPrefix(arg, "--listen-host=") {
			return true
		}
	}
	return false
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		*s = append(*s, trimmed)
	}
	return nil
}

type stdioFlags struct {
	workspace   *string
	hold        *int
	auditLog    *string
	noAuditLog  *bool
	noSandbox   *bool
	noSaves     *bool
	yolo        *bool
	hideSecrets *bool
	sandboxRO   stringSliceFlag
}

func newStdioFlagSet(out io.Writer) (*flag.FlagSet, *stdioFlags) {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &stdioFlags{
		workspace:   fs.String("workspace", "", "Workspace directory bound to this stdio server (default from config.json)"),
		hold:        fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		auditLog:    fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemfingers/audit.jsonl)"),
		noAuditLog:  fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:   fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
		noSaves:     fs.Bool("no-checkpoints", false, "Allow changes without saving the files first. Changes can then not be undone with checkpoints. Use it only when checkpoints fail"),
		yolo:        fs.Bool("yolo", false, "Skip this server's own approval step for commands (keeps OS sandbox and workspace limits; Gemini may still show its own confirmation cards)"),
		hideSecrets: fs.Bool("sandbox-hide-secrets", false, "Hide the home folder from run_command even if show-home is on (or GEMFINGERS_SANDBOX_HIDE_SECRETS=1). Hiding is already the default. No effect on Windows or when the sandbox is off"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemfingers stdio [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Start the MCP server over stdin/stdout for Gemini Desktop or local MCP clients.")
		fmt.Fprintln(out, "Each server process binds a single workspace, exposes its AGENTS.md / CLAUDE.md and")
		fmt.Fprintln(out, ".agents/skills in MCP instructions, and isolates run_command with OS sandboxing")
		fmt.Fprintln(out, "(macOS Seatbelt or Linux bwrap with a private $HOME and $TMPDIR; without it, a guard refuses destructive commands).")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Environment variables:")
		fmt.Fprintln(out, "  GEMFINGERS_HOME             Override config & default audit directory (~/.gemfingers)")
		fmt.Fprintln(out, "  GEMFINGERS_AUDIT_LOG        Override audit log path, or off/none to disable")
		fmt.Fprintln(out, "  GEMFINGERS_NO_SANDBOX=1     Disable OS sandbox; use static Confirm guard")
		fmt.Fprintln(out, "  GEMFINGERS_YOLO=1           YOLO mode: no server approval step (keeps OS sandbox and workspace limits)")
		fmt.Fprintln(out, "  GEMFINGERS_SANDBOX_RO       Extra read-only host paths for sandbox (OS path-list separated)")
		fmt.Fprintln(out, "  GEMFINGERS_SANDBOX_HIDE_SECRETS=1")
		fmt.Fprintln(out, "                                Hide the home folder from commands even if show-home is on.")
		fmt.Fprintln(out, "                                Hiding is already the default. No effect on Windows or if the")
		fmt.Fprintln(out, "                                sandbox is off")
		fmt.Fprintln(out, "  GEMFINGERS_NO_LOGIN_PATH=1  Skip probing macOS/Unix login shell PATH")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Example mcpServers entry:")
		fmt.Fprintln(out, stdioMCPConfigJSON(stdioStartupOptions{
			Command:   "gemfingers",
			Workspace: "/path/to/project",
		}))
	}
	return fs, fl
}

type serveFlags struct {
	workspace   *string
	hold        *int
	port        *int
	host        *string
	stdio       *bool
	setupUI     *bool
	auditLog    *string
	noAuditLog  *bool
	noSandbox   *bool
	noSaves     *bool
	yolo        *bool
	hideSecrets *bool
	sandboxRO   stringSliceFlag
	cfToken     *string
	protocol    *string
	proxy       *string
	bearerToken *string
	allowBearer *bool
	plain       *bool
	attached    *bool
}

type serveTunnelOpts struct {
	CFToken     string
	Protocol    string
	ProxyURL    string
	BearerToken string
	AllowBearer bool

	Again []string // The arguments with which this server starts again for another project.
	Fixed bool     // The flag --workspace names the project.
	Was   *carried // From before a switch.

	Alive context.Context // Nil, or done when the app that started this server has gone.
}

func newServeFlagSet(out io.Writer) (*flag.FlagSet, *serveFlags) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &serveFlags{
		workspace:   fs.String("workspace", "", "Workspace directory bound to this server (default from config.json)"),
		hold:        fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		port:        fs.Int("port", 0, "HTTP listen port (default 7676)"),
		host:        fs.String("listen-host", "", "HTTP listen address: an IP address or localhost (default from config.json)"),
		stdio:       fs.Bool("stdio", false, "Run MCP over stdin/stdout instead of HTTP (same as 'gemfingers stdio')"),
		setupUI:     fs.Bool("setup", false, "Open interactive setup TUI before starting"),
		auditLog:    fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemfingers/audit.jsonl)"),
		noAuditLog:  fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:   fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
		noSaves:     fs.Bool("no-checkpoints", false, "Allow changes without saving the files first. Changes can then not be undone with checkpoints. Use it only when checkpoints fail"),
		yolo:        fs.Bool("yolo", false, "Skip this server's own approval step for commands (keeps OS sandbox and workspace limits; Gemini may still show its own confirmation cards)"),
		hideSecrets: fs.Bool("sandbox-hide-secrets", false, "Hide the home folder from run_command even if show-home is on (or GEMFINGERS_SANDBOX_HIDE_SECRETS=1). Hiding is already the default. No effect on Windows or when the sandbox is off"),
		cfToken:     fs.String("cf-token", "", "Override Cloudflare Named Tunnel token (or env CLOUDFLARE_TUNNEL_TOKEN)"),
		protocol:    fs.String("protocol", "", "Cloudflare transport protocol: auto, http2, or quic (or env GEMFINGERS_TUNNEL_PROTOCOL)"),
		proxy:       fs.String("proxy", "", "Outbound proxy URL for cloudflared (or env GEMFINGERS_TUNNEL_PROXY / HTTPS_PROXY)"),
		bearerToken: fs.String("bearer-token", "", "Static Bearer token that /mcp accepts instead of the login (or env GEMFINGERS_BEARER_TOKEN). The remote modes refuse to start with one"),
		plain:       fs.Bool("plain", false, "Print a log here and not the app, and serve the project that was chosen last. A start without a terminal always does this"),
		attached:    fs.Bool("attached", false, "Like --plain, and end when the standard input closes. The app starts its server with it"),
		allowBearer: fs.Bool("allow-bearer-without-login", false, "Start a remote mode with a static Bearer token. Whoever has the token gets in without pairing and without the owner password"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemfingers serve [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Open the app and serve the folder where you are, or the one of --workspace.")
		fmt.Fprintln(out, "The other settings come from ~/.gemfingers/config.json.")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Examples:")
		fmt.Fprintln(out, "  gemfingers serve --workspace /path/to/project --port 7676")
		fmt.Fprintln(out, "  gemfingers serve --stdio --workspace /path/to/project")
	}
	return fs, fl
}

func runStdio(args []string) int {
	fs, fl := newStdioFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if unknownWord(fs) {
		return 2
	}
	cfg, code := resolve(*fl.workspace, *fl.hold, 0)
	if code != 0 {
		return code
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	checkpoint.Open(cfg.Workspace).SetOff(*fl.noSaves)
	return serveStdio(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, resolveSandboxRO(fl.sandboxRO))
}

func runServe(args []string) int {
	fs, fl := newServeFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if unknownWord(fs) {
		return 2
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	sandboxRO := resolveSandboxRO(fl.sandboxRO)
	if *fl.stdio {
		cfg, code := resolve(*fl.workspace, *fl.hold, 0)
		if code != 0 {
			return code
		}
		checkpoint.Open(cfg.Workspace).SetOff(*fl.noSaves)
		return serveStdio(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, sandboxRO)
	}
	if *fl.setupUI {
		return runTUI(true, auditPath)
	}
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		if !isTTY() {
			fmt.Fprintln(os.Stderr, i18n.T("err.no_config", map[string]any{"path": config.Path()}))
			return 1
		}
		return runTUI(true, auditPath)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	was := takeCarried()
	if was == nil && !*fl.plain && !*fl.attached && isTTY() && fileIsTerminal(os.Stdout) {
		here, err := os.Getwd()
		if *fl.workspace != "" {
			here, err = config.ExpandWorkspace(*fl.workspace)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		opening := tui.Opening{Start: true, Here: pathid.Canonical(here)}
		if settings.CheckFolder(opening.Here) != nil {
			opening = tui.Opening{Start: true, Refused: opening.Here}
		}
		// In the app, the owner can choose another folder later.
		return runApp(append([]string{"serve"}, withoutFlag(args, "workspace")...), opening)
	}
	var alive context.Context
	if *fl.attached {
		alive = untilClosed(os.Stdin)
	}
	if cfg, err = was.into(cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *fl.workspace != "" {
		expanded, err := config.ExpandWorkspace(*fl.workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg.Workspace = expanded
	}
	if *fl.hold != 0 {
		cfg.HoldMs = *fl.hold
	}
	if *fl.port != 0 {
		cfg.ListenPort = *fl.port
	}
	if *fl.host != "" { // A name in an older config.json still works.
		i18n.ApplyConfig(cfg.Language)
		if cfg.ListenHost, err = config.ListenAddress(*fl.host); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	checkpoint.Open(cfg.Workspace).SetOff(*fl.noSaves)
	return serveConfig(cfg, auditPath, *fl.noSandbox, *fl.yolo, *fl.hideSecrets, sandboxRO, serveTunnelOpts{
		CFToken:     *fl.cfToken,
		Protocol:    *fl.protocol,
		ProxyURL:    *fl.proxy,
		BearerToken: *fl.bearerToken,
		AllowBearer: *fl.allowBearer,
		Again:       os.Args[1:],
		Fixed:       *fl.workspace != "",
		Was:         was,
		Alive:       alive,
	})
}

// withoutFlag takes a flag with its value away.
func withoutFlag(args []string, name string) (rest []string) {
	for i := 0; i < len(args); i++ {
		word, isFlag := strings.CutPrefix(args[i], "-")
		word = strings.TrimPrefix(word, "-")
		switch {
		case isFlag && word == name:
			i++
		case isFlag && strings.HasPrefix(word, name+"="):
		default:
			rest = append(rest, args[i])
		}
	}
	return rest
}

// untilClosed is done when the other side of a pipe has gone.
func untilClosed(pipe io.Reader) context.Context {
	ctx, gone := context.WithCancel(context.Background())
	go func() {
		_, _ = io.Copy(io.Discard, pipe)
		gone()
	}()
	return ctx
}

// alreadyRuns is the end of a start when there is a server. The password of this
// folder is not for the server of another one.
func alreadyRuns(live instance.Live) int {
	if live.Foreign {
		fmt.Fprintln(os.Stderr, instance.Format(live))
		return 1
	}
	fmt.Println(instance.Format(live))
	printPassword()
	return 0
}

// serveConfig runs the server until its end. After a switch it starts again for the
// other project, in the same process and terminal.
func serveConfig(cfg config.Config, auditPath string, disableSandbox, yolo, hideSecrets bool, sandboxRO []string, tunnelOpts serveTunnelOpts) int {
	code, next := serveProject(cfg, auditPath, disableSandbox, yolo, hideSecrets, sandboxRO, tunnelOpts)
	if next == nil {
		return code
	}
	return next.start(tunnelOpts.Again)
}

// serveProject returns next when the server ended for a switch.
func serveProject(cfg config.Config, auditPath string, disableSandbox, yolo, hideSecrets bool, sandboxRO []string, tunnelOpts serveTunnelOpts) (code int, next *carried) {
	i18n.ApplyConfig(cfg.Language)
	if err := config.CheckWorkspace(cfg.Workspace); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	if !disableSandbox {
		if err := runtime.CheckSandbox(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1, nil
		}
	}
	if live := instance.Find(&cfg); live != nil {
		return alreadyRuns(*live), nil
	}
	bearerToken, bearerSource, bearerRemove := findBearer(cfg.Connect, tunnelOpts.BearerToken)
	forgotten := tunnelOpts.Was != nil && tunnelOpts.Was.NoBearer
	if forgotten { // The owner has revoked it, and a flag must not bring it back.
		bearerToken = ""
	}
	if err := checkBearer(cfg.Connect, bearerToken, bearerSource, bearerRemove, tunnelOpts.AllowBearer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	owner, err := auth.LoadOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	var effectiveCF tunnel.CloudflareSettings
	if cfg.Connect == "cloudflare" {
		var cfErr error
		effectiveCF, cfErr = tunnel.ResolveCloudflareEffective(tunnel.PrepareOptions{
			CFToken:  tunnelOpts.CFToken,
			Protocol: tunnelOpts.Protocol,
			ProxyURL: tunnelOpts.ProxyURL,
		})
		if cfErr != nil {
			fmt.Fprintln(os.Stderr, cfErr)
			return 1, nil
		}
		if effectiveCF.Token != "" {
			fmt.Println(i18n.T("cli.opening_named_tunnel", nil))
		} else if tunnel.NeedsAutoTunnel(cfg) {
			fmt.Println(i18n.T("cli.opening_tunnel", nil))
		}
	} else if tunnel.NeedsFunnel(cfg) {
		if err := tunnel.TailscaleReady(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1, nil
		}
		fmt.Println(i18n.T("cli.opening_funnel", nil))
	}
	started, _ := settings.Load() // For the panel. A broken file is an error before this.
	prepared, handle, err := tunnel.PrepareWithOptions(cfg, tunnel.PrepareOptions{
		CFToken:  tunnelOpts.CFToken,
		Protocol: tunnelOpts.Protocol,
		ProxyURL: tunnelOpts.ProxyURL,
		Alive:    tunnelOpts.Alive,
	})
	if err != nil {
		if already, ok := err.(*instance.AlreadyRunning); ok {
			return alreadyRuns(already.Live), nil
		}
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	cfg = prepared
	started.Config.PublicBaseURL = cfg.PublicBaseURL // The tunnel has just stored it in the file.
	if handle != nil && handle.Warning != "" {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", handle.Warning)
	}
	if err := instance.Record(cfg); err != nil {
		if handle != nil {
			handle.Close()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	defer func() {
		if next == nil { // Otherwise "gemfingers stop" must still find this process.
			instance.Clear()
		}
	}()
	endpoint := config.ResolveEndpoint(cfg)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	root := rt.Root() // As it is now, for the way back after a switch.
	rt.SetPolicy(cfg.Policy)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	startLevel(rt, cfg.Level, tunnelOpts.Was.until(cfg.Level))
	tools.Protect(rt)
	rt.SetPusher(gitpush.Open(rt.Workspace))
	if yolo {
		rt.SetYolo(true)
	}
	if hideSecrets {
		rt.SetSandboxHideSecrets(true)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	mcpURL := fmt.Sprintf("http://127.0.0.1:%d/mcp", endpoint.ListenPort)
	if len(endpoint.MCPURLs) > 0 {
		mcpURL = endpoint.MCPURLs[len(endpoint.MCPURLs)-1]
	}
	if cfg.PublicBaseURL != "" {
		printPublicEndpointBanner(os.Stdout, cfg.Connect, cfg.PublicBaseURL, endpoint.ListenHost, endpoint.ListenPort, cfg.RemoteConsole, effectiveCF)
	}
	fmt.Println(i18n.T("cli.listening", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	printPassword()
	if bearerToken != "" {
		fmt.Printf("Static Bearer:   %s\n", tunnel.MaskSecret(bearerToken))
		if cfg.Connect != "local" {
			fmt.Println(i18n.T("bearer.allowed", nil))
		}
		fmt.Println(formatHTTPStartupFull(rt.Root(), rt.SandboxMode(), auditPath, mcpURL, bearerToken, rt.Yolo(), rt.SandboxHideSecrets(), rt.SandboxReadOnly()...))
	} else {
		fmt.Println(formatHTTPStartup(rt.Root(), rt.SandboxMode(), auditPath, mcpURL, rt.Yolo(), rt.SandboxHideSecrets(), rt.SandboxReadOnly()...))
	}
	if cfg.PhonePage && cfg.Connect == "local" {
		fmt.Println(i18n.T("phone.off", map[string]any{"reason": i18n.T("phone.off_local", nil)}))
	}
	alive := tunnelOpts.Alive
	if alive == nil {
		alive = context.Background()
	}
	ctx, stop := signal.NotifyContext(alive, stopSignals()...)
	defer stop()
	defer func() {
		if ctx.Err() != nil { // Somebody wants the server to stop, also during a switch.
			next = nil
		}
	}()
	serverCtx, cancelServer := context.WithCancel(ctx)
	defer cancelServer()
	var again atomic.Pointer[carried]
	var revoked atomic.Bool
	revoked.Store(forgotten)
	handler := server.HandlerWith(rt, server.Options{
		ApproveInApp: true, PhonePage: cfg.PhonePage, Connect: cfg.Connect, PublicBase: cfg.PublicBaseURL, ListenHost: endpoint.ListenHost,
		ListenPort: endpoint.ListenPort, OwnerToken: owner, Workspace: cfg.Workspace, RemoteConsole: cfg.RemoteConsole,
		Started: started, BearerToken: bearerToken, ForgetBearer: func() string { revoked.Store(true); return forgetBearer(tunnelOpts.BearerToken) },
		Restart: server.Restart{
			Can: func() error { return canStartAgain(cfg, effectiveCF.Token != "", tunnelOpts.Fixed) },
			Now: func(folder string, served []string) {
				again.Store(&carried{To: folder, Served: served})
				cancelServer()
			},
			Did:    tunnelOpts.Was != nil,
			Served: tunnelOpts.Was.served(),
		},
	})
	if handle != nil {
		defer handle.Close()
	}
	tunnelFailed := make(chan error, 1)
	if handle != nil && handle.Done() != nil {
		go func() {
			select {
			case waitErr, ok := <-handle.Done():
				if ok && ctx.Err() == nil {
					tunnelFailed <- waitErr
					cancelServer()
				}
			case <-serverCtx.Done():
			}
		}()
	}
	if err := server.Listen(serverCtx, rt, handler, endpoint.ListenHost, endpoint.ListenPort); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1, nil
	}
	select {
	case waitErr := <-tunnelFailed:
		if waitErr != nil {
			fmt.Fprintf(os.Stderr, "cloudflared exited unexpectedly: %v\n", waitErr)
		} else {
			fmt.Fprintln(os.Stderr, "cloudflared exited unexpectedly")
		}
		return 1, nil
	default:
		if to := again.Load(); to != nil {
			level, until := rt.LevelToKeep()
			next = &carried{To: to.To, From: root, Level: level.String(), Until: until, Served: to.Served, NoBearer: revoked.Load()}
		}
		return 0, next
	}
}

func formatHTTPStartupWithBearer(workspace, sandboxMode, auditPath, mcpURL, bearerToken string, sandboxRO ...string) string {
	return formatHTTPStartupFull(workspace, sandboxMode, auditPath, mcpURL, bearerToken, false, false, sandboxRO...)
}

func printPublicEndpointBanner(w io.Writer, connect, publicURL, listenHost string, listenPort int, remoteConsole bool, cf tunnel.CloudflareSettings) {
	origin := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if origin == "" {
		return
	}
	host := ""
	if parsed, err := url.Parse(origin); err == nil {
		host = parsed.Hostname()
	}
	fmt.Fprintln(w, "================================================================")
	switch {
	case connect == "cloudflare" && cf.Token != "":
		fmt.Fprintf(w, "Cloudflare Named Tunnel Ready (%s)\n", cf.TunnelID)
	case connect == "cloudflare" && strings.Contains(strings.ToLower(host), "trycloudflare.com"):
		fmt.Fprintln(w, "Cloudflare Quick Tunnel Ready (trycloudflare — temporary)")
	default:
		fmt.Fprintf(w, "Public Endpoint Ready (%s)\n", connect)
	}
	if host != "" {
		fmt.Fprintf(w, "Public Domain:   %s\n", host)
	}
	fmt.Fprintf(w, "Public Origin:   %s\n", origin)
	fmt.Fprintf(w, "Public MCP URL:  %s/mcp\n", origin)
	fmt.Fprintf(w, "Web Console:     %s (only on this computer)\n", server.ConsoleURL(listenPort))
	if remoteConsole {
		fmt.Fprintf(w, "Web Console:     %s/web (open to the internet: remote-console is on)\n", origin)
	}
	fmt.Fprintf(w, "Local HTTP:      http://%s:%d/mcp\n", listenHost, listenPort)
	if connect == "cloudflare" {
		proto := cf.Protocol
		if proto == "" {
			proto = "auto"
		}
		fmt.Fprintf(w, "CF Protocol:     %s\n", proto)
		if cf.Proxy != "" {
			fmt.Fprintf(w, "CF Proxy:        %s\n", tunnel.MaskProxyURL(cf.Proxy))
		} else if envProxy, envName := tunnel.ResolveEnvProxy(); envProxy != "" {
			fmt.Fprintf(w, "CF Proxy:        %s (from %s)\n", tunnel.MaskProxyURL(envProxy), envName)
		}
	}
	fmt.Fprintln(w, "================================================================")
}

func serveStdio(cfg config.Config, auditPath string, disableSandbox, yolo, hideSecrets bool, sandboxRO []string) int {
	i18n.ApplyConfig(cfg.Language)
	if err := config.CheckWorkspaceFor(cfg.Workspace, "gemfingers stdio --workspace /path/to/project"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !disableSandbox {
		if err := runtime.CheckSandbox(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	rt.SetPolicy(cfg.Policy)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	startLevel(rt, cfg.Level, time.Time{})
	tools.Protect(rt)
	if yolo {
		rt.SetYolo(true)
	}
	if hideSecrets {
		rt.SetSandboxHideSecrets(true)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	fmt.Fprintln(os.Stderr, formatStdioStartup(stdioStartupOptions{
		Command:        resolvedBinaryPath(),
		Workspace:      rt.Root(),
		HoldMs:         cfg.HoldMs,
		AuditPath:      auditPath,
		DisableAudit:   auditPath == "",
		DisableSandbox: disableSandbox,
		SandboxMode:    rt.SandboxMode(),
		Yolo:           rt.Yolo(),
		HideSecrets:    rt.SandboxHideSecrets(),
		SandboxRO:      rt.SandboxReadOnly(),
	}))
	mcpServer := server.New(rt, true, "", 0)
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop() // Not before the last look at the project, which a second signal must not cut off.
	ending, end := context.WithCancel(ctx)
	defer end()
	// After a signal, Run waits for the open tool calls, and one that waits for a
	// command takes up to HoldMs. The end of the commands ends it at once.
	stopped := make(chan struct{})
	context.AfterFunc(ending, func() { rt.KillAll(); close(stopped) })
	err := mcpServer.Run(ctx, &mcp.StdioTransport{})
	end()
	<-stopped
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func resolveSandboxRO(flagValues []string) []string {
	var merged []string
	if env := strings.TrimSpace(os.Getenv("GEMFINGERS_SANDBOX_RO")); env != "" {
		for _, item := range filepath.SplitList(env) {
			if t := strings.TrimSpace(item); t != "" {
				merged = append(merged, t)
			}
		}
	}
	for _, item := range flagValues {
		if t := strings.TrimSpace(item); t != "" {
			merged = append(merged, t)
		}
	}
	return merged
}

func resolveAuditLog(flagPath string, disable bool) string {
	if disable {
		return ""
	}
	val := strings.TrimSpace(flagPath)
	if val == "" {
		val = strings.TrimSpace(os.Getenv("GEMFINGERS_AUDIT_LOG"))
	}
	if val != "" {
		switch strings.ToLower(val) {
		case "off", "none", "false", "0":
			return ""
		default:
			return val
		}
	}
	return filepath.Join(config.Dir(), "audit.jsonl")
}

func resolve(workspace string, hold, port int) (config.Config, int) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		cfg, err = config.Defaults()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return config.Config{}, 1
	}
	if workspace != "" {
		expanded, err := config.ExpandWorkspace(workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return config.Config{}, 1
		}
		cfg.Workspace = expanded
	}
	if hold != 0 {
		cfg.HoldMs = hold
	}
	if port != 0 {
		cfg.ListenPort = port
	}
	if cfg.ListenPort == 0 {
		cfg.ListenPort = config.DefaultPort
	}
	return cfg, 0
}

func printPassword() {
	token, err := auth.LoadOwnerToken()
	if err != nil {
		return
	}
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	fmt.Println(i18n.T("cli.password_hint", nil))
}

func pretty(cfg config.Config) string {
	return marshalPrettyJSON(map[string]any{
		"connect":    cfg.Connect,
		"listenPort": cfg.ListenPort,
		"workspace":  cfg.Workspace,
		"language":   cfg.Language,
	})
}

// stopSignals end the server cleanly: Ctrl-C, "gemfingers stop", and a closed
// terminal window. A server that was started with nohup keeps ignoring the last one.
func stopSignals() []os.Signal {
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}
