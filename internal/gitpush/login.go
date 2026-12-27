package gitpush

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gemfingers/internal/gitcmd"
	"gemfingers/internal/pathid"
	"gemfingers/internal/redact"
	"gemfingers/internal/toolerr"
)

// setting is one line of the Git settings of the owner, in their order.
type setting struct{ key, value string }

// settingsPlaces say where Git finds the settings of the owner and the system.
var settingsPlaces = []string{"HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM"}

// ownerSettings reads the settings of the owner and the system that a push needs:
// credential.* and url.*.insteadof and .pushinsteadof. Git reads them itself, outside
// of every repository. Nothing here is a login, but it goes into no log and no text.
func (s *Store) ownerSettings(ctx context.Context) ([]setting, error) {
	program, err := gitcmd.Find(s.workspace, "/")
	if err != nil {
		return nil, err
	}
	cmd := program.Command(ctx, "config", "--includes", "--show-origin", "-z", "--list")
	cmd.Env = append(withoutNames(cmd.Env, settingsPlaces...), "GIT_DIR="+filepath.Join(os.DevNull, "none"))
	for _, name := range settingsPlaces {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, toolerr.New("Git cannot read the Git settings of the owner (~/.gitconfig), so it cannot push. Tell the owner.")
	}
	var found []setting
	for fields := bytes.Split(out, []byte{0}); len(fields) >= 2; fields = fields[2:] { // file:PATH, then KEY\nVALUE
		key, value, given := strings.Cut(string(fields[1]), "\n")
		if !given {
			value = "true" // For Git, a name alone is a yes. An empty value is something else.
		}
		login := strings.HasPrefix(key, "credential.")
		leads := key == "include.path" || strings.HasPrefix(key, "includeif.") && strings.HasSuffix(key, ".path") // To more settings.
		// These settings name programs, which run outside of the sandbox.
		if (login || leads) && s.inProject(strings.TrimPrefix(string(fields[0]), "file:")) || login && strings.HasSuffix(key, ".helper") && s.startsInProject(value) {
			return nil, toolerr.New("The owner's Git login settings lead to a file of this project, which commands can change, so there is no push with his login. Tell the owner.")
		}
		if !login && !(strings.HasPrefix(key, "url.") && (strings.HasSuffix(key, ".insteadof") || strings.HasSuffix(key, ".pushinsteadof"))) {
			continue
		}
		found = append(found, setting{key, value})
	}
	return found, nil
}

func (s *Store) inProject(path string) bool {
	return pathid.MaybeWithin(pathid.Canonical(path), s.workspace)
}

// startsInProject reports whether a helper is a program of the project: a path, or a line
// for the shell with one in it.
func (s *Store) startsInProject(helper string) bool {
	home, _ := os.UserHomeDir()
	helper = strings.NewReplacer("~/", home+"/", "$HOME", home, "${HOME}", home).Replace(helper)
	return strings.Contains(pathid.Key(helper), pathid.Key(s.workspace)+"/") || // With a blank in it, it is more than one word.
		slices.ContainsFunc(strings.FieldsFunc(helper, func(r rune) bool { return strings.ContainsRune(" \t\n!\"'`;|&(){}<>=", r) }), func(word string) bool {
			return filepath.IsAbs(word) && s.inProject(word)
		})
}

func withoutNames(env []string, names ...string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(line string) bool {
		name, _, _ := strings.Cut(line, "=")
		return slices.Contains(names, name)
	})
}

// onlineLimit is the time for one call to an address.
var onlineLimit = 60 * time.Second

var errOnlineLate = errors.New("the address did not answer in time")

// online runs Git in our repository with the network and the login of the owner. It
// returns the end of what Git said, and its exit code. The settings go in through the
// environment, because everybody can read the arguments of a program. load lets Git
// fetch old contents of files from the address when it needs them.
func (s *Store) online(ctx context.Context, a Address, load bool, args ...string) (said string, code int, err error) {
	owner, err := s.ownerSettings(ctx)
	if err != nil {
		return "", 0, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", 0, err
	}
	limited, cancel := context.WithTimeout(ctx, onlineLimit)
	defer cancel()
	cmd, err := s.git(limited, a, args...)
	if err != nil {
		return "", 0, err
	}

	var settings []setting
	for _, one := range owner {
		// Git prefers a useHttpPath for one host to ours, so those must not be there.
		if strings.HasPrefix(one.key, "credential.") && !strings.HasSuffix(one.key, ".usehttppath") && !strings.HasSuffix(one.key, ".interactive") {
			settings = append(settings, one)
		}
	}
	settings = append(settings, setting{"credential.useHttpPath", "false"}, setting{"credential.interactive", "false"},
		setting{"maintenance.auto", "false"}) // It would go on after the end of Git.
	protocols, drop := "https", []string{"HOME", "XDG_CONFIG_HOME", "PATH", "GIT_ALLOW_PROTOCOL"}
	if local != "" {
		protocols = "https:http"
	}
	if load {
		drop = append(drop, "GIT_NO_LAZY_FETCH")
		settings = append(settings, setting{"remote.gf.url", string(a)}, setting{"promisor.quiet", "true"})
	}
	cmd.Env = append(withoutNames(cmd.Env, drop...), "HOME="+home, "XDG_CONFIG_HOME="+cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config")),
		"PATH="+s.ownerPath(), "GIT_ALLOW_PROTOCOL="+protocols, "GIT_CONFIG_COUNT="+strconv.Itoa(len(settings)))
	for i, one := range settings {
		n := strconv.Itoa(i)
		cmd.Env = append(cmd.Env, "GIT_CONFIG_KEY_"+n+"="+one.key, "GIT_CONFIG_VALUE_"+n+"="+one.value)
	}
	for _, name := range []string{"USER", "LOGNAME"} {
		if value := os.Getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}

	words := &lastWords{}
	cmd.Stderr = words
	endsWithAll(cmd)
	err = cmd.Run()
	if cmd.ProcessState == nil {
		return "", 0, err
	}
	if code = cmd.ProcessState.ExitCode(); code < 0 { // A signal ended it.
		if limited.Err() != nil {
			err = cmp.Or(ctx.Err(), errOnlineLate)
		}
		return "", 0, err
	}
	return string(words.text), code, nil
}

// ownerPath is the PATH of the server without the folders that a command can fill.
func (s *Store) ownerPath() string {
	return strings.Join(slices.DeleteFunc(filepath.SplitList(os.Getenv("PATH")), func(dir string) bool {
		return !filepath.IsAbs(dir) || s.inProject(dir)
	}), string(os.PathListSeparator))
}

// endsWithAll gives cmd a session of its own: a helper has no terminal to ask in, and
// the end of the context ends also what Git started, such as a helper that hangs.
// Windows has no sessions, and there is no push by the server. The package must still
// compile there, so the name of the field is looked up.
func endsWithAll(cmd *exec.Cmd) {
	attr := &syscall.SysProcAttr{}
	session := reflect.ValueOf(attr).Elem().FieldByName("Setsid")
	if !session.IsValid() {
		return
	}
	session.SetBool(true)
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error {
		all, err := os.FindProcess(-cmd.Process.Pid) // The group of the process.
		if err != nil {
			return err
		}
		return all.Kill()
	}
}

// lastWords keeps the end of what Git writes: an address can send any amount.
type lastWords struct{ text []byte }

func (l *lastWords) Write(p []byte) (int, error) {
	l.text = append(l.text, p...)
	if more := len(l.text) - 8192; more > 0 {
		l.text = slices.Delete(l.text, 0, more)
	}
	return len(p), nil
}

// ofGit has the forms of the lines that Git itself writes about a push. A login helper
// writes to the same place, and its words can have the login in them.
var ofGit = regexp.MustCompile(`^(?:To |Everything up-to-date|(?:remote|error|fatal|hint):| [-+*!=] |   [0-9a-f]+\.\.[0-9a-f]+ )`)

// sayShort makes the text of Git ready for Gemini: only the lines of ofGit, without a
// secret, and at most limit bytes, from the start of a line.
func sayShort(said string, limit int) string {
	var lines []string
	for line := range strings.Lines(strings.ToValidUTF8(said, "?")) {
		if ofGit.MatchString(line) {
			lines = append(lines, strings.TrimRight(line, " \r\n"))
		}
	}
	text := strings.TrimSpace(redact.Text(strings.Join(lines, "\n")))
	if more := len(text) - limit; more > 0 {
		text = text[more:]
		_, text, _ = strings.Cut(text, "\n")
	}
	return text
}

// noAnswer is the error for a call that Git could not do at the address.
func noAnswer(a Address, said string) error {
	host := a.Name()
	if u, err := url.Parse(string(a)); err == nil {
		host = u.Host
	}
	for _, text := range []string{"could not read Username", "could not read Password", "unable to get password", "Authentication failed"} {
		if strings.Contains(said, text) {
			return toolerr.Newf("Git on this Mac has no login that works for %s: the owner should run `gh auth login` in a terminal.", host)
		}
	}
	return toolerr.New("Git: " + cmp.Or(sayShort(said, 600), "no answer from "+host))
}
