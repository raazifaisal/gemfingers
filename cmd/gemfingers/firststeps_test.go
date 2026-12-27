package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
)

// said runs one command line in the present home and returns all that it prints.
func said(t *testing.T, line string) (int, string) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	out, errOut := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = write, write
	text := make(chan string)
	go func() {
		raw, _ := io.ReadAll(read)
		text <- string(raw)
	}()
	code := func() int {
		defer func() { os.Stdout, os.Stderr = out, errOut; write.Close() }()
		words := strings.Fields(line)
		switch words[1] {
		case "init":
			return runInit(words[2:])
		case "config":
			return runConfig(words[2:])
		case "serve":
			return runServe(words[2:])
		case "stdio": // Up to the point where the server would start.
			fs, fl := newStdioFlagSet(os.Stderr)
			if fs.Parse(words[2:]) != nil {
				return 2
			}
			cfg, code := resolve(*fl.workspace, *fl.hold, 0)
			if err := config.CheckWorkspace(cfg.Workspace); code == 0 && err != nil {
				code = 1
			}
			return code
		}
		t.Errorf("%q is not known here", line)
		return 2
	}()
	return code, <-text
}

func newHome(t *testing.T) {
	t.Helper()
	t.Setenv("GEMFINGERS_HOME", filepath.Join(t.TempDir(), "gh"))
	t.Setenv("GEMFINGERS_LANG", "en")
	i18n.ApplyConfig("en")
}

var nextStep = regexp.MustCompile(`gemfingers (init|config set|stdio) [^\n]*/path/to/project`)

// Each first message leads to a command, and that command works in the same home.
func TestTheFirstMessagesLeadToAWorkingCommand(t *testing.T) {
	for line, mode := range map[string]string{
		"gemfingers init":                                                     "local",
		"gemfingers init --connect local":                                     "local",
		"gemfingers init --connect tailscale":                                 "tailscale",
		"gemfingers init --connect public":                                    "public",
		"gemfingers init --connect public --public-url https://a.example.com": "public",
		"gemfingers serve":                                                    "local",
		"gemfingers config show":                                              "local",
		"gemfingers config set port=7700":                                     "local",
		"gemfingers config set language=zh":                                   "local",
	} {
		newHome(t)
		code, text := said(t, line)
		next := nextStep.FindString(text)
		if code == 0 || next == "" {
			t.Errorf("%q: exit %d and no next step in %q", line, code, text)
			continue
		}
		if code, text := said(t, strings.ReplaceAll(next, "/path/to/project", t.TempDir())); code != 0 {
			t.Errorf("%q names %q, which fails: %s", line, next, text)
		}
		if cfg, err := config.Load(); err != nil || cfg.Connect != mode {
			t.Errorf("%q leads to mode %q, want %q (%v)", line, cfg.Connect, mode, err)
		}
	}

	newHome(t)
	out := os.Stderr
	read, write, _ := os.Pipe()
	os.Stderr = write
	code := serveStdio(config.Config{}, "", true, false, false, nil)
	os.Stderr = out
	write.Close()
	raw, _ := io.ReadAll(read)
	if next := nextStep.FindString(string(raw)); code != 1 || next != "gemfingers stdio --workspace /path/to/project" {
		t.Errorf("stdio: exit %d, next step %q", code, next)
	}
}

// The commands of the documents, as a user copies them.
func TestTheCommandsOfTheDocumentsWork(t *testing.T) {
	block := regexp.MustCompile("(?s)```(bash|text)\n(.*?)```")
	inline := regexp.MustCompile("`(gemfingers [^`]+)`")
	known := regexp.MustCompile(`^gemfingers( (serve|setup|init|doctor|status|password|url|stop|config|checkpoints|trust|git-settings|allow|level|phone|push|pair|connections|revoke|open|projects|version|help|stdio)( |$)|$)`)
	token := base64.StdEncoding.EncodeToString([]byte(`{"a":"account","t":"11111111-2222-3333-4444-555555555555","s":"c2VjcmV0"}`))
	count := 0
	for _, name := range []string{"README.md", "docs/connect.md", "docs/reference.md"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, found := range block.FindAllStringSubmatch(string(raw), -1) {
			if name == "docs/reference.md" && found[1] == "text" {
				continue // A list of the command names, not of whole commands.
			}
			lines = append(lines, strings.Split(found[2], "\n")...)
		}
		for _, found := range inline.FindAllStringSubmatch(string(raw), -1) {
			if found[1] != "gemfingers stdio" { // In a sentence, this is only a name.
				lines = append(lines, strings.Split(found[1], " && ")...)
			}
		}
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "gemfingers") {
				continue
			}
			if !strings.Contains(line, "#") {
				line, _, _ = strings.Cut(line, "  ") // An explanation follows, in a list.
			}
			// The zsh of a Mac takes a pasted "# comment" for more words of the command.
			if strings.ContainsAny(line, "<>~#") || !known.MatchString(line) {
				t.Errorf("%s: %q does not work as it is", name, line)
			}
			if !strings.HasPrefix(line, "gemfingers init ") && !strings.HasPrefix(line, "gemfingers config set ") && !strings.HasPrefix(line, "gemfingers stdio") {
				continue
			}
			if strings.HasSuffix(line, "--help") {
				continue
			}
			count++
			newHome(t)
			if !strings.Contains(line, "/path/to/project") && strings.HasPrefix(line, "gemfingers config set ") {
				if code, text := said(t, "gemfingers init --connect tailscale --workspace "+t.TempDir()); code != 0 {
					t.Fatal(text)
				}
			}
			if code, text := said(t, strings.NewReplacer("/path/to/project", t.TempDir(), "CF_TUNNEL_TOKEN", token).Replace(line)); code != 0 {
				t.Errorf("%s: %q gives %d: %s", name, line, code, text)
			}
		}
	}
	if count < 20 {
		t.Fatalf("only %d commands were found", count)
	}
}

func TestInitKeepsWhatCommandsMayReach(t *testing.T) {
	newHome(t)
	ws := t.TempDir()
	run := func(line string) string {
		t.Helper()
		code, text := said(t, line)
		if code != 0 {
			t.Fatalf("%q gives %d: %s", line, code, text)
		}
		return text
	}
	start := "gemfingers init --connect local --workspace " + ws
	if text := run(start); strings.Contains(text, "Kept") || strings.Contains(text, "restart") {
		t.Fatalf("a first init keeps nothing: %s", text)
	}
	if text := run("gemfingers config show"); strings.Contains(text, "not the default") {
		t.Fatalf("nothing differs from the default: %s", text)
	}
	settings := []string{"network=open", "allow-hosts=a.example.com,b.example.com", "allow-ports=5432,6379", "pass-env=CI", "allow-ssh=true", "show-home=true", "check-command=make", "remote-console=true"}
	run("gemfingers config set " + strings.Join(settings, " "))
	text := run("gemfingers config show")
	for _, setting := range settings {
		if !strings.Contains(text, "\n  "+setting+"\n") {
			t.Errorf("config show does not print %s: %s", setting, text)
		}
	}
	if text := run(start); !strings.Contains(text, "Kept from the old config: "+strings.Join(settings, " ")) || !strings.Contains(text, "needs a restart") {
		t.Fatalf("init does not say what it kept: %s", text)
	}
	cfg, err := config.Load()
	if err != nil || !slices.Equal(cfg.Reach(), settings) {
		t.Fatalf("init kept %q, want %q (%v)", cfg.Reach(), settings, err)
	}

	// In local mode the open console reached nobody. The internet is a new decision.
	text = run("gemfingers init --connect tailscale --workspace " + ws)
	if cfg, err := config.Load(); err != nil || cfg.RemoteConsole || !slices.Equal(cfg.Reach(), settings[:7]) || !strings.Contains(text, "Not kept: remote-console=true") {
		t.Fatalf("from local to tailscale: %q (%v)\n%s", cfg.Reach(), err, text)
	}
	run("gemfingers config set remote-console=true")
	run("gemfingers init --connect cloudflare --workspace " + ws)
	if cfg, err := config.Load(); err != nil || !cfg.RemoteConsole {
		t.Fatalf("from one remote mode to another: %q (%v)", cfg.Reach(), err)
	}

	if err := os.WriteFile(config.Path(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text := run(start); !strings.Contains(text, "none of its settings are kept") {
		t.Fatalf("a broken config is replaced without a word: %s", text)
	}
}

func TestConfigSetSaysWhenARestartIsNecessary(t *testing.T) {
	newHome(t)
	for line, restart := range map[string]bool{
		"allow-hosts=a.example.com":              false,
		"allow-ports=5432":                       true,
		"check-command=make":                     false,
		"allow-hosts=a.example.com network=list": true,
		"port=7700":                              true,
		"cf-protocol=http2":                      true,
		"cf-protocol=http2 allow-hosts=":         true,
	} {
		said(t, "gemfingers init --connect local --workspace "+t.TempDir())
		if code, text := said(t, "gemfingers config set "+line); code != 0 || strings.Contains(text, "needs a restart") != restart {
			t.Errorf("%q: exit %d, restart %v in %q", line, code, restart, text)
		}
	}
}

// One list of keys: in the code, in the help, and in the document.
func TestEveryConfigKeyIsExplained(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	var help bytes.Buffer
	runHelp([]string{"config"}, &help)
	for _, key := range config.SetKeys {
		if !strings.Contains(help.String(), "\n  "+key[0]+" ") || !strings.Contains(string(raw), "`"+key[0]+"`") {
			t.Errorf("%s is not in the help or in docs/reference.md", key[0])
		}
		_, pairErr := config.ParseSetPairs([]string{key[0] + "=1"})
		if _, cf := splitCloudflareSetPairs([]string{key[0] + "=1"}); len(cf) == 0 && pairErr != nil && strings.Contains(pairErr.Error(), "Unknown") {
			t.Errorf("%s is in the list, but config set does not know it", key[0])
		}
	}
}

// An address of a server is an IP address or localhost, also in the flags. A refused
// command writes nothing and starts nothing.
func TestTheFlagListenHostIsAnIPAddressOrLocalhost(t *testing.T) {
	newHome(t)
	ws := t.TempDir()
	for _, host := range []string{"my-mac.local", "127.0.0.1:80", "http://127.0.0.1"} {
		code, text := said(t, "gemfingers init --connect local --cf-proxy http://127.0.0.1:1 --workspace "+ws+" --listen-host "+host)
		if code != 1 || !strings.Contains(text, "or localhost, not") {
			t.Errorf("init with %s: exit %d, %q", host, code, text)
		}
		if left, _ := os.ReadDir(config.Dir()); len(left) != 0 {
			t.Fatalf("init with %s wrote %v", host, left)
		}
	}
	if code, text := said(t, "gemfingers init --connect local --port 1 --workspace "+ws+" --listen-host [::1]"); code != 0 {
		t.Fatal(text)
	}
	if cfg, err := config.Load(); err != nil || cfg.ListenHost != "::1" {
		t.Fatalf("saved %q, %v", cfg.ListenHost, err)
	}
	if code, text := said(t, "gemfingers serve --listen-host my-mac.local"); code != 1 || !strings.Contains(text, `or localhost, not "my-mac.local"`) {
		t.Errorf("serve: exit %d, %q", code, text)
	}
}
