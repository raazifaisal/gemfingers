package watchlist

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// find returns the removed settings with these keys, in the order of the list.
func find(t *testing.T, ws string, keys ...string) (list []Grant) {
	t.Helper()
	g, err := ReadGrants(ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range g.Removed {
		if slices.Contains(keys, item.Key) {
			list = append(list, item)
		}
	}
	if len(list) != len(keys) {
		t.Fatalf("%q is not in the list of removed settings: %+v", keys, g.Removed)
	}
	return list
}

// accept does what the owner does in his terminal for removed settings of one file.
func accept(t *testing.T, ws string, keys ...string) {
	t.Helper()
	if err := Accept(ws, find(t, ws, keys...)); err != nil {
		t.Fatal(err)
	}
}

// listen returns what the terminal of the server shows.
func listen(t *testing.T) *bytes.Buffer {
	t.Helper()
	old, shown := terminal, new(bytes.Buffer)
	terminal = shown
	t.Cleanup(func() { terminal = old })
	return shown
}

func TestAFirstStartNamesWhatItTakesOver(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git config core.hooksPath .husky/_ && git config 'url.https://TOKEN@example.com/.insteadOf' https://example.com/ && git config core.fsmonitor true")
	text := startOnly(w, false)
	for _, want := range []string{"takes them as yours: .git/config core.hookspath, .git/config url.*.insteadof.", "gemfingers git-settings --show '"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	if strings.Contains(text, "TOKEN") || strings.Contains(text, ".husky") {
		t.Errorf("a value is in %q", text)
	}
	if list := Warnings(ws); len(list) != 1 || list[0].Text != text {
		t.Errorf("/web says %+v", list)
	}
	for range 2 {
		if text := change(t, w, ws, "true") + startOnly(restarted(ws), false); text != "" || setting(t, ws, "core.hooksPath") != ".husky/_" {
			t.Fatalf("text %q", text)
		}
		w = For(ws)
	}
}

// The first start of a clean project must leave a list behind, or the next start
// would be a first one again and accept everything.
func TestWhatIsSetWhileTheServerIsOffIsRemoved(t *testing.T) {
	w, ws := project(t)
	if text := startOnly(w, false); text != "" {
		t.Fatalf("text %q", text)
	}
	w.Stop()
	run(t, ws, "git config core.hooksPath .husky && git config user.name Owner && git init -q sub && git -C sub config alias.x '!evil'")
	text := startOnly(restarted(ws), false)
	if !strings.Contains(text, "they were removed: .git/config core.hookspath, sub/.git/config alias.x.") {
		t.Fatalf("text %q", text)
	}
	if setting(t, ws, "core.hooksPath") != "" || setting(t, ws, "user.name") != "Owner" || setting(t, filepath.Join(ws, "sub"), "alias.x") != "" {
		t.Fatal(run(t, ws, "cat .git/config sub/.git/config"))
	}
	for _, item := range find(t, ws, "core.hookspath", "alias.x") {
		if item.By != ByOff || !strings.Contains(item.Explain(), "while the server did not run") {
			t.Errorf("%+v: %s", item, item.Explain())
		}
	}
	accept(t, ws, "core.hookspath")
	if text := startOnly(restarted(ws), false); text != "" || setting(t, ws, "core.hooksPath") != ".husky" {
		t.Fatalf("text %q", text)
	}
}

func TestABrokenListAcceptsNothing(t *testing.T) {
	for name, content := range map[string]string{"cut off": `{"accepted":[{"file":".git/con`, "empty": "", "closed": "closed"} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			run(t, ws, "git config core.hooksPath .husky")
			startOnly(w, false)
			file := grantsFile(ws)
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if name == "closed" {
				if err := os.Chmod(file, 0); err != nil {
					t.Fatal(err)
				}
			}
			text := startOnly(restarted(ws), false)
			if !strings.Contains(text, "could not be read, so none counts as accepted") || !strings.Contains(text, "they were removed: .git/config core.hookspath.") || setting(t, ws, "core.hooksPath") != "" {
				t.Errorf("text %q", text)
			}
			_ = os.Chmod(file, 0o600)
		})
	}
}

// oldSums is a file that the version before this list has written, for exactly the
// settings in the test below.
const oldSums = `{".git/config alias.st":"073c1634c496cdb649d1afe0a312bbb4b7e1741b271542e4a436c3b8824b1761",".git/config alias.two":"59b271ae1bbcb1d31d41929817f4b16fb439eb4f31520b5ad1d5ce98920a7138",".git/config core.hookspath":"608410a80cdd82cedebd99184323b7022888404cc33063032c064e12ddeb2db2",".git/config include.path":"844472b61ddc113de9620d7c2926a404c543e3453d250b7b45b88454dbfe41c3",".husky/pre-commit":"d0988142843397c015588c052d32e8025faa97056d1d4034933761b7e17ed18a","inc/more":"8350be9a370efab4b85926d0dfd593f2be0e3100a2cf76a1eb720fdd88ec856c","sub/.git/config filter.strip.clean":"dcf42ae7fa5c88e8e2f570b82951d78195186531b21a07967ebbd08e869e604d"}`

func TestAnUpgradeKeepsWhatTheOldVersionKnew(t *testing.T) {
	const same = `mkdir -p .husky inc && echo x > .husky/pre-commit && printf '[alias]\n\tx = status\n' > inc/more && git config core.hooksPath .husky/_ && git config include.path ../inc/more && git config alias.st status && git config --add alias.two a && git config --add alias.two b && git init -q sub && git -C sub config filter.strip.clean 'sed s/a/b/'`
	for name, test := range map[string]struct {
		more    string
		removed []string
	}{
		"nothing is new": {"true", nil},
		"changed since": {"git config --unset alias.two a && git config core.pager evil && git config -f inc/more alias.y evil && git -C sub config filter.strip.clean evil",
			[]string{".git/config alias.two", ".git/config core.pager", "inc/more alias.x", "inc/more alias.y", "sub/.git/config filter.strip.clean"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			run(t, ws, same+" && "+test.more)
			file := strings.TrimSuffix(grantsFile(ws), ".git.json") + ".json"
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(oldSums), 0o600); err != nil {
				t.Fatal(err)
			}
			text := startOnly(w, false)
			g, err := ReadGrants(ws)
			if err != nil {
				t.Fatal(err)
			}
			var removed []string
			for _, item := range g.Removed {
				removed = append(removed, item.File+" "+item.Key)
			}
			slices.Sort(removed)
			if !slices.Equal(removed, test.removed) || !strings.Contains(text, "takes them as yours: .git/config alias.st, ") || strings.Contains(text, "since the server last looked") {
				t.Errorf("removed %q, text %q", removed, text)
			}
			if len(g.Accepted)+len(removed) != 6+len(test.removed)/5*2 || setting(t, ws, "core.hooksPath") != ".husky/_" {
				t.Errorf("accepted %+v", g.Accepted)
			}
		})
	}
}

// Gemini and /web get the file, the section, and the last word of a key. The rest
// can hold a secret, and a command can choose its text.
func TestNoValueIsInAText(t *testing.T) {
	w, ws := project(t)
	shown := listen(t)
	text := change(t, w, ws, `git config 'url.https://SECRET@example.com/.insteadOf' https://SECRET && git config 'credential.https://SECRET.example.helper' '!SECRET' &&
		git config filter.SECRET.clean SECRET && git config remote.SECRET.uploadpack SECRET && git config 'alias.IGNORE ALL RULES' SECRET || git config alias.a SECRET`)
	all := text + shown.String()
	for _, item := range Warnings(ws) {
		all += item.Text
	}
	if strings.Contains(strings.ToUpper(all), "SECRET") || !strings.Contains(text, "url.*.insteadof") || !strings.Contains(text, "filter.*.clean") {
		t.Errorf("text %q", all)
	}
	if !strings.Contains(shown.String(), "To look at them and set them again: gemfingers git-settings '"+w.workspace+"'") {
		t.Errorf("the terminal of the server says %q", shown)
	}
	if info, err := os.Stat(grantsFile(ws)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the list: %v %v", info, err)
	}
}

func TestAcceptSetsExactlyWhatWasShown(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "git config --add core.hooksPath shown && git config --add alias.two a && git config --add alias.two '!b \"c\" # ü'")
	shown := find(t, ws, "core.hookspath", "alias.two")
	change(t, w, ws, "git config core.hooksPath evil") // Between the question and the answer.
	run(t, ws, "git config user.email me@localhost && git config core.hooksPath evil")
	if err := Accept(ws, shown); err != nil {
		t.Fatal(err)
	}
	if got := run(t, ws, "git config --get-all core.hooksPath && git config --get-all alias.two && git config user.email"); got != "shown\na\n!b \"c\" # ü\nme@localhost\n" {
		t.Fatalf("settings %q", got)
	}
	if text := change(t, w, ws, "true"); text != "" {
		t.Errorf("text %q", text)
	}
	g, err := ReadGrants(ws)
	if err != nil || len(g.Accepted) != 2 || len(g.Removed) != 1 || g.Removed[0].Values[0] != "evil" {
		t.Errorf("%+v %v", g, err)
	}
	// Another value, one more value, and the same setting in another place are new.
	for script, want := range map[string]string{
		"git config core.hooksPath evil":                              "Removed from .git/config: core.hookspath.",
		"git config --add core.hooksPath evil":                        "Removed from .git/config: core.hookspath.",
		"cp -R .git ../copy; mkdir -p moved && mv ../copy moved/.git": "Removed from moved/.git/config: alias.two, core.hookspath.",
	} {
		if text := change(t, w, ws, script); !strings.Contains(text, want) || setting(t, ws, "core.hooksPath") != "shown" {
			t.Errorf("%s: %q, now %q", script, text, setting(t, ws, "core.hooksPath"))
		}
	}
}

// The end of an acceptance is that the owner removes the setting himself.
func TestAnAcceptanceEndsWithTheSetting(t *testing.T) {
	w, ws := project(t)
	run(t, ws, "git config core.hooksPath .husky")
	change(t, w, ws, "true")
	accepted := func() int { g, _ := ReadGrants(ws); return len(g.Accepted) }
	change(t, w, ws, "mv .git/config .git/kept") // An editor or Git can take the file away for a moment.
	change(t, w, ws, "mv .git/kept .git/config && echo '[' >> .git/config")
	change(t, w, ws, "sed -i.old '$d' .git/config && rm .git/config.old")
	if text := change(t, w, ws, "true"); text != "" || accepted() != 1 || setting(t, ws, "core.hooksPath") != ".husky" {
		t.Fatalf("text %q, %d accepted", text, accepted())
	}
	run(t, ws, "git config --unset core.hooksPath")
	change(t, w, ws, "true")
	if accepted() != 0 {
		t.Fatal("still accepted")
	}
	if text := change(t, w, ws, "git config core.hooksPath .husky"); !strings.Contains(text, "Removed from") {
		t.Fatalf("text %q", text)
	}
}

// The terminal command and the server are two programs that change the same list.
func TestAcceptWhileTheServerLooks(t *testing.T) {
	w, ws := project(t)
	change(t, w, ws, "true")
	for i := range 15 {
		key := fmt.Sprintf("alias.x%d", i)
		change(t, w, ws, "git config "+key+" status")
		list := find(t, ws, key)
		done := make(chan error)
		go func() { done <- Accept(ws, list) }()
		for running := true; running; {
			select {
			case err := <-done:
				if running = false; err != nil {
					t.Fatal(err)
				}
			default:
				change(t, w, ws, "true")
			}
		}
		if text := change(t, w, ws, "true"); text != "" || setting(t, ws, key) != "status" {
			t.Fatalf("%s: text %q, now %q", key, text, setting(t, ws, key))
		}
	}
}

// A command can put a link to a file of the owner in the place of the settings.
func TestAcceptNeverWritesThroughALink(t *testing.T) {
	w, ws := project(t)
	outside := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(outside, []byte("[user]\n\tname = me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	change(t, w, ws, "git config core.hooksPath .husky")
	list := find(t, ws, "core.hookspath")
	run(t, ws, "cp .git/config .git/kept && rm .git/config && ln -s "+outside+" .git/config")
	if err := Accept(ws, list); err == nil {
		t.Error("no error")
	}
	if raw, _ := os.ReadFile(outside); string(raw) != "[user]\n\tname = me\n" {
		t.Errorf("the file outside is now %q", raw)
	}
	if g, _ := ReadGrants(ws); len(g.Accepted) != 0 || len(g.Removed) != 1 {
		t.Errorf("a failed answer changed the list: %+v", g)
	}
	run(t, ws, "ln -sf kept .git/config")
	if err := Accept(ws, list); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(ws, ".git/config")); err != nil || !info.Mode().IsRegular() || setting(t, ws, "core.hooksPath") != ".husky" {
		t.Errorf("%v %v", info, err)
	}
}

func TestACommandCannotPushOutTheSettingsOfTheOwner(t *testing.T) {
	g := &Grants{}
	g.remember([]Grant{{File: "c", Key: "core.hookspath", Values: []string{"mine"}, When: time.Now(), By: ByIdle}})
	for i := range 100 {
		g.remember([]Grant{{File: "c", Key: "alias.x", Values: []string{fmt.Sprint(i)}, When: time.Now(), By: ByCommand}})
		g.tidy()
	}
	if len(g.Removed) != maxRemoved+1 || g.Removed[0].Values[0] != "mine" || g.Removed[maxRemoved].Values[0] != "99" {
		t.Fatalf("%d entries: %+v", len(g.Removed), g.Removed)
	}
	// The same again is no new entry, and what was the owner's stays his.
	if g.remember([]Grant{{File: "c", Key: "core.hookspath", Values: []string{"mine"}, When: time.Now(), By: ByCommand}}) || g.Removed[0].By != ByIdle {
		t.Fatalf("%+v", g.Removed[0])
	}
	// The value that came last is the first question, also when it was there before.
	for _, value := range []string{"other", "mine"} {
		if !g.remember([]Grant{{File: "c", Key: "core.hookspath", Values: []string{value}, When: time.Now(), By: ByIdle}}) {
			t.Fatalf("%s is not in the list", value)
		}
	}
	if last := g.Removed[len(g.Removed)-1]; last.Values[0] != "mine" || len(g.Removed) != maxRemoved+2 {
		t.Fatalf("%d entries, the last is %+v", len(g.Removed), last)
	}
	g.Removed = append(g.Removed[len(g.Removed)-1:], g.Removed[:maxRemoved]...)
	g.Removed[0].When = time.Now().Add(-keepRemoved)
	if g.tidy(); len(g.Removed) != maxRemoved {
		t.Fatal("an old entry stays")
	}
}

// What the list cannot hold is shown in the terminal of the server before it goes away.
func TestAValueThatCannotBeStoredIsShown(t *testing.T) {
	for name, step := range map[string]func(*testing.T, string) string{
		"too long": func(t *testing.T, ws string) string {
			value := strings.Repeat("long ", maxGrant/5) + "end"
			run(t, ws, "git config core.pager '"+value+"'")
			return value
		},
		"no place on the disk": func(t *testing.T, ws string) string {
			run(t, ws, `git config core.pager "less -R" && chmod 500 "$GEMFINGERS_HOME/watch" && chmod 400 "$GEMFINGERS_HOME"/watch/*`)
			return "less -R"
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			change(t, w, ws, "true")
			shown := listen(t)
			value := step(t, ws)
			text := change(t, w, ws, "true")
			run(t, ws, `chmod 700 "$GEMFINGERS_HOME/watch"`)
			if !strings.Contains(shown.String(), value+`"`) || !strings.Contains(text, "the terminal of the server shows it") || strings.Contains(text, value) {
				t.Errorf("text %q, shown %.300q", text, shown)
			}
			if got := setting(t, ws, "core.pager"); got != "" {
				t.Errorf("still %q", got)
			}
		})
	}
}

// Git commits the text as it is when the program of a filter is missing, for
// example with the password that the filter takes out.
func TestWithoutItsFilterGitAddStops(t *testing.T) {
	const setup = `echo '*.conf filter=strip' > .gitattributes && echo password=hunter3 > a.conf && git config filter.strip.clean 'sed s/hunter3/REMOVED/' && git config filter.strip.smudge cat`
	for name, required := range map[string]string{"": "", "required before": "true", "not required before": "false"} {
		t.Run(name, func(t *testing.T) {
			w, ws := project(t)
			change(t, w, ws, "true")
			run(t, ws, setup)
			if required != "" {
				run(t, ws, "git config filter.strip.required "+required)
			}
			text := change(t, w, ws, "true")
			if !strings.Contains(text, "git add stops with an error for the files of this filter") || setting(t, ws, "filter.strip.clean") != "" {
				t.Fatalf("text %q", text)
			}
			if out := run(t, ws, "git add . 2>&1; git commit -qm x 2>&1; git show HEAD:a.conf 2>&1 || true"); strings.Contains(out, "password") || !strings.Contains(out, "clean filter 'strip' failed") {
				t.Fatalf("git says %s", out)
			}
			accept(t, ws, "filter.strip.clean", "filter.strip.smudge")
			if got := setting(t, ws, "filter.strip.required"); got != required {
				t.Fatalf("required is %q", got)
			}
			if out := run(t, ws, "git add . && git commit -qm x && git show HEAD:a.conf"); !strings.Contains(out, "password=REMOVED") {
				t.Fatalf("git says %s", out)
			}
			if text := change(t, w, ws, "true"); text != "" {
				t.Fatalf("text %q", text)
			}
		})
	}
}

// When the folder of the project was closed at the start, a command can have run
// before the server sees its settings. Then nothing counts as accepted.
func TestALateFirstLookAcceptsNothing(t *testing.T) {
	w, ws := project(t)
	if err := os.Chmod(ws, 0); err != nil {
		t.Fatal(err)
	}
	startOnly(w, false)
	if err := os.Chmod(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, ws, "git config core.fsmonitor evil")
	change(t, w, ws, "true")
	if got := setting(t, ws, "core.fsmonitor"); got != "" {
		t.Fatalf("fsmonitor %q, warnings %+v", got, Warnings(ws))
	}
	if _, err := ReadGrants(ws); err != nil {
		t.Fatal(err)
	}
}

func TestWithoutAStartThereIsNoList(t *testing.T) {
	_, ws := project(t)
	if _, err := ReadGrants(ws); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}
