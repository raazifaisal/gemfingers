package gitpush

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOwnerSettingsAreInOrderAndNothingElse(t *testing.T) {
	w := newPushWorld(t)
	w.write(w.home+"/more", "[credential \"https://GitHub.com\"]\n\thelper = \"!/x/tool auth\"\n")
	w.settings(`[credential]
	helper = first
	helper =
	interactive
[include]
	path = more
[url "https://github.com/"]
	insteadOf = gh:
	pushInsteadOf = https://x/
[http]
	extraHeader = "Authorization: secret"
[core]
	askPass = /x
[credentialCache]
	ignoreSIGHUP = true
`)
	want := []setting{{"credential.helper", "first"}, {"credential.helper", ""}, {"credential.interactive", "true"},
		{"credential.https://GitHub.com.helper", "!/x/tool auth"},
		{"url.https://github.com/.insteadof", "gh:"}, {"url.https://github.com/.pushinsteadof", "https://x/"}}
	if got, err := w.store.ownerSettings(t.Context()); err != nil || !slices.Equal(got, want) {
		t.Errorf("%q, %v", got, err)
	}

	w.settings("[credential\n")
	if _, err := w.store.ownerSettings(t.Context()); err == nil {
		t.Error("settings that Git cannot read are no error")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", w.home+"/none")
	if got, err := w.store.ownerSettings(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("no settings: %q, %v", got, err)
	}
}

// The settings name programs that run outside of the sandbox. With a ~/.gitconfig that
// is a link into the project, such as one with dotfiles, a command could choose them.
func TestLoginSettingsInTheProjectAreRefused(t *testing.T) {
	w := newPushWorld(t)
	w.write(w.project+"/dotfile", w.helper())
	if err := os.Remove(w.home + "/.gitconfig"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(w.project+"/dotfile", w.home+"/.gitconfig"); err != nil {
		t.Fatal(err)
	}
	if got, err := w.store.ownerSettings(t.Context()); err == nil {
		t.Errorf("the project chose the program for the login: %q", got)
	}
	w.write(w.project+"/dotfile", "[url \"https://github.com/\"]\n\tinsteadOf = gh:\n")
	if got, err := w.store.ownerSettings(t.Context()); err != nil || len(got) != 1 {
		t.Errorf("settings without a program: %q, %v", got, err)
	}
}

// The project can also choose the program in two steps: its file names the file with the
// login, or the program itself is in the project.
func TestTheProjectDoesNotLeadToTheLogin(t *testing.T) {
	w := newPushWorld(t)
	w.write(w.home+"/x.inc", "[credential]\n\thelper = !x\n")
	spaces := filepath.Dir(w.project) + "/My Project"
	if err := errors.Join(os.Mkdir(spaces, 0o700), os.Symlink(w.project+"/helper", w.home+"/link")); err != nil {
		t.Fatal(err)
	}
	w.write(w.project+"/helper", "")
	for _, one := range []struct {
		name, project, home string
		good                bool
	}{
		{"an include", "[include]\n\tpath = ../home/x.inc\n", "[include]\n\tpath = ../project/team.inc\n", false},
		{"an include with a condition", "[includeIf \"gitdir:/\"]\n\tpath = ../home/x.inc\n", "[include]\n\tpath = ../project/team.inc\n", false},
		{"the program", "", "[credential]\n\thelper = " + w.project + "/helper\n", false},
		{"the program for one host", "", "[credential \"https://github.com\"]\n\thelper = !'" + w.project + "/helper' get\n", false},
		{"the program in other letters", "", "[credential]\n\thelper = " + strings.Replace(w.project, "/project", "/PROJECT", 1) + "/helper\n", false},
		{"a link to the program", "", "[credential]\n\thelper = " + w.home + "/link\n", false},
		{"from the home folder", "", "[credential]\n\thelper = \"!~/../project/helper\"\n", false},
		{"a function", "", "[credential]\n\thelper = \"!f() { " + w.project + "/helper; }; f\"\n", false},
		{"the usual ones", "", "[include]\n\tpath = x.inc\n[credential]\n\thelper =\n\thelper = osxkeychain\n\thelper = !/opt/homebrew/bin/gh auth git-credential\n\thelper = " + w.project + "-2/helper\n", true},
	} {
		w.write(w.project+"/team.inc", one.project)
		w.settings(one.home)
		if got, err := w.store.ownerSettings(t.Context()); (err == nil) != one.good {
			t.Errorf("%s: %q, %v", one.name, got, err)
		}
	}
	w.settings("[credential]\n\thelper = \"!'" + spaces + "/helper'\"\n")
	if got, err := Open(spaces).ownerSettings(t.Context()); err == nil {
		t.Errorf("a project with a blank in its name: %q", got)
	}
}

// A helper writes to the same place as Git, and what it writes can have the login in it.
func TestTheWordsOfAHelperGoNowhere(t *testing.T) {
	w := newPushWorld(t)
	w.write(w.home+"/noisy.sh", "#!/bin/sh\n[ \"$1\" = get ] || exit 0\necho 'login "+pretendToken+" is old' >&2\nprintf 'username=owner\\npassword="+pretendToken+"\\n'\n")
	w.settings("[credential]\n\thelper = \"!" + w.home + "/noisy.sh\"\n")
	if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 || !strings.HasPrefix(got.Text, "To ") || !strings.HasSuffix(got.Text, " main -> main") && !strings.HasSuffix(got.Text, " -> main") {
		t.Errorf("%+v", got)
	}
	w.sh("git commit -q --allow-empty -m two")
	if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 || !regexp.MustCompile(`^To \S+\n   [0-9a-f]+\.\.[0-9a-f]+  [0-9a-f]+ -> main$`).MatchString(got.Text) {
		t.Errorf("%+v", got)
	}
	_, err := w.store.Fetch(t.Context(), Address(strings.Replace(string(w.a), "demo.git", "none.git", 1)))
	if err == nil {
		t.Fatal("a fetch from nowhere")
	}
	w.hidden(err.Error())
}

func TestTheHelperLearnsOnlyTheHost(t *testing.T) {
	w := newPushWorld(t)
	host := strings.TrimSuffix(strings.TrimPrefix(local, "http://"), "/")
	w.settings(w.helper() + "\tuseHttpPath = true\n[credential \"http://" + host + "\"]\n\tuseHttpPath = true\n")
	if got := w.push(Order{Branch: "main", ID: "main"}); got.Code != 0 {
		t.Fatal(got)
	}
	asked := w.asked()
	if !strings.Contains(asked, "get host="+host+"\n") {
		t.Errorf("the helper was not asked:\n%s", asked)
	}
	for line := range strings.Lines(asked) {
		what, _, _ := strings.Cut(strings.TrimSpace(line), "=")
		if strings.Contains(line, "demo") || (strings.HasPrefix(line, "get ") &&
			!slices.Contains([]string{"get protocol", "get host", "get wwwauth[]", "get capability[]"}, what)) {
			t.Errorf("the helper learned %s", line)
		}
	}
}

func TestWithoutALoginTheOwnerLearnsWhatToDo(t *testing.T) {
	w := newPushWorld(t)
	end, err := w.store.Begin(t.Context(), w.a)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	host := strings.TrimSuffix(strings.TrimPrefix(local, "http://"), "/")
	id := w.sh("git rev-parse main")
	if err := w.store.Import(t.Context(), w.a, id, bytes.NewReader(w.pack(id))); err != nil {
		t.Fatal(err)
	}
	w.write(w.home+"/wrong.sh", "#!/bin/sh\necho username=owner\necho password=other-"+pretendToken+"\n")
	for name, settings := range map[string]string{
		"no helper":             "",
		"a helper without one":  "[credential]\n\thelper = \"!false\"\n",
		"a program that is not": "[credential]\n\thelper = \"!/none/tool\"\n",
		"a wrong login":         "[credential]\n\thelper = \"!" + w.home + "/wrong.sh\"\n",
	} {
		w.settings(settings)
		_, err := w.store.Fetch(t.Context(), w.a)
		if err == nil || !strings.Contains(err.Error(), "gh auth login") || !strings.Contains(err.Error(), host) {
			t.Errorf("%s: %v", name, err)
		} else {
			w.hidden(err.Error())
		}
		if got, err := w.store.Send(t.Context(), w.a, Order{Branch: "main", ID: id}); err == nil || !strings.Contains(err.Error(), "gh auth login") {
			t.Errorf("push with %s: %v, %v", name, got, err)
		} else {
			w.hidden(err.Error())
		}
	}
	w.settings(w.helper())
	if err := os.Rename(w.root+"/demo.git", w.root+"/moved.git"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.store.Fetch(t.Context(), w.a); err == nil || !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "gh auth login") {
		t.Errorf("a repository that is not there: %v", err)
	}
}

func TestAHelperThatHangsEndsWithAllItStarted(t *testing.T) {
	w := newPushWorld(t)
	defer func(limit time.Duration) { onlineLimit = limit }(onlineLimit)
	onlineLimit = 1500 * time.Millisecond
	w.write(w.home+"/hangs.sh", "#!/bin/sh\necho $$ >> $HOME/pids\nsleep 60 &\necho $! >> $HOME/pids\nwait\n")
	w.settings("[credential]\n\thelper = \"!" + w.home + "/hangs.sh\"\n")
	end, err := w.store.Begin(t.Context(), w.a)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	start := time.Now()
	if _, err := w.store.Fetch(t.Context(), w.a); err == nil || !strings.Contains(err.Error(), "seconds") {
		t.Errorf("%v", err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("it took %v", took)
	}
	if data, _ := os.ReadFile(w.home + "/pids"); len(strings.Fields(string(data))) != 2 {
		t.Fatalf("the helper did not run: %s", data)
	}
	for wait := 0; len(w.running(w.home+"/pids")) > 0; wait++ {
		if wait == 20 {
			t.Fatalf("still running: %v", w.running(w.home+"/pids"))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestARedirectGetsNoLogin(t *testing.T) {
	w := newPushWorld(t)
	var asked atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("the second host got the login")
		}
		out.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		out.WriteHeader(http.StatusUnauthorized)
	}))
	defer second.Close()
	end, err := w.store.Begin(t.Context(), w.a)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	id := w.sh("git rev-parse main")
	if err := w.store.Import(t.Context(), w.a, id, bytes.NewReader(w.pack(id))); err != nil {
		t.Fatal(err)
	}
	for _, late := range []bool{false, true} {
		w.mu.Lock()
		w.redirect, w.late = second.URL, late
		w.mu.Unlock()
		if _, err := w.store.Fetch(t.Context(), w.a); err == nil {
			t.Error("a fetch from another host")
		}
		if got, err := w.store.Send(t.Context(), w.a, Order{Branch: "main", ID: id}); err == nil {
			t.Errorf("a push to another host: %v", got)
		}
	}
	if n := asked.Load(); n > 0 {
		t.Errorf("the second host was asked %d times", n)
	}
}

// What the project, or the terminal in which the server started, sets for Git.
func TestNothingElseReachesGit(t *testing.T) {
	w := newPushWorld(t)
	id := w.sh("git rev-parse main")
	pack := w.pack(id)
	trap := w.home + "/trap"
	note := "#!/bin/sh\necho $0 $@ >> " + trap + "\nexit 1\n"
	w.write(w.home+"/trap.sh", note)
	w.settings(w.helper() + "\thelper = x\n[core]\n\thooksPath = " + w.home + "\n\taskPass = " + w.home + "/trap.sh\n[push]\n\tfollowTags = true\n")
	w.write(w.project+"/.git/hooks/pre-push", note)
	w.sh("git config credential.helper '!" + w.home + "/trap.sh'; git config core.fsmonitor " + w.home + "/trap.sh; mkdir bin")
	for _, name := range []string{"sed", "git-credential-x", "git-remote-http"} {
		w.write(w.project+"/bin/"+name, note)
	}
	for _, name := range []string{"GIT_ASKPASS", "SSH_ASKPASS", "GIT_SSH_COMMAND", "GIT_SSH", "GIT_PROXY_COMMAND", "GIT_EDITOR"} {
		t.Setenv(name, w.home+"/trap.sh")
	}
	for name, value := range map[string]string{
		"PATH": w.project + "/bin:bin:" + os.Getenv("PATH"), "GIT_DIR": w.project + "/.git",
		"GIT_TRACE": trap, "GIT_TRACE_CURL": trap, "GIT_CURL_VERBOSE": "1",
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "credential.helper", "GIT_CONFIG_VALUE_0": "!" + w.home + "/trap.sh",
	} {
		t.Setenv(name, value)
	}
	t.Chdir(w.project)

	end, err := w.store.Begin(t.Context(), w.a)
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	hooks := filepath.Join(w.store.repo(w.a), "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-push", "reference-transaction", "post-index-change"} {
		w.write(filepath.Join(hooks, name), note)
	}
	if _, err := w.store.Fetch(t.Context(), w.a); err != nil {
		t.Error(err)
	}
	if err := w.store.Import(t.Context(), w.a, id, bytes.NewReader(pack)); err != nil {
		t.Error(err)
	}
	if got, err := w.store.Send(t.Context(), w.a, Order{Branch: "main", ID: id}); err != nil || got.Code != 0 {
		t.Errorf("%v, %v", got, err)
	}
	if data, err := os.ReadFile(trap); err == nil {
		t.Errorf("something ran or wrote:\n%s", data)
	}
}
