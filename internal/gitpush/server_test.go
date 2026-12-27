package gitpush

import (
	"bytes"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	pretendToken = "pretend-token"
	pretendLogin = "b3duZXI6cHJldGVuZC10b2tlbg==" // owner:pretend-token
)

// pushWorld is an owner with a pretend login, a project of his, and a Git server on
// this computer that wants the login. Nothing in it knows the real owner.
type pushWorld struct {
	t       *testing.T
	home    string
	project string
	root    string // Of the server: demo.git is in it.
	backend string // The program of Git that answers there.
	store   *Store
	a       Address

	mu       sync.Mutex
	redirect string // The server sends everybody to this host.
	late     bool   // But only after the login.
	busy     func() // Called before a push is taken.
}

func newPushWorld(t *testing.T) *pushWorld {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &pushWorld{t: t, home: dir + "/home", project: dir + "/project", root: dir + "/server"}
	for _, folder := range []string{w.home + "/.config/gh", w.project, w.root} {
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", w.home)
	t.Setenv("USERPROFILE", w.home) // The same on Windows.
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", w.home+"/.gitconfig")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1") // The settings of the system name osxkeychain.
	t.Setenv("GEMFINGERS_HOME", dir+"/data")
	t.Setenv("PATH", filepath.Dir(git)+":/usr/bin:/bin") // As package gitcmd does it.

	// The login is there only for a program that finds the home folder of the owner.
	w.write(w.home+"/.config/gh/hosts.yml", "")
	w.write(w.home+"/helper.sh", `#!/bin/sh
sed "s/^/$1 /" >> "$HOME/asked"
[ -e "$HOME/.config/gh/hosts.yml" ] || exit 1
[ "$1" = get ] && printf 'username=owner\npassword=`+pretendToken+`\n'
exit 0
`)
	w.settings(w.helper())
	w.store = Open(w.project)
	owner, err := w.store.ownerSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range owner {
		if regexp.MustCompile(`osxkeychain|/opt/homebrew|\bgh\b`).MatchString(one.value) {
			t.Fatal("this is the login of the real owner")
		}
	}

	w.sh("git init -q -b main . && echo one > a && git add . && git commit -qm one")
	w.sh("git init -q --bare -b main " + w.root + "/demo.git && cd " + w.root + "/demo.git && git config http.receivepack true && git config uploadpack.allowFilter true && git config receive.autogc false")
	w.backend = w.sh("git --exec-path") + "/git-http-backend"
	server := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(server.Close)
	local = server.URL + "/"
	t.Cleanup(func() { local = "" })
	w.a = Address(server.URL + "/demo.git")
	return w
}

func (w *pushWorld) helper() string {
	return "[credential]\n\thelper = \"!" + w.home + "/helper.sh\"\n"
}

// settings replaces ~/.gitconfig.
func (w *pushWorld) settings(text string) {
	w.write(w.home+"/.gitconfig", "[user]\n\tname = owner\n\temail = owner@localhost\n"+text)
}

func (w *pushWorld) write(path, text string) {
	w.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pushWorld) serve(out http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	redirect, late, busy := w.redirect, w.late, w.busy
	w.mu.Unlock()
	known := r.Header.Get("Authorization") == "Basic "+pretendLogin
	if redirect != "" && (known || !late) {
		http.Redirect(out, r, redirect+r.URL.RequestURI(), http.StatusFound)
		return
	}
	if !known {
		out.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		out.WriteHeader(http.StatusUnauthorized)
		return
	}
	if busy != nil && r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
		busy()
	}
	body, err := io.ReadAll(r.Body) // CGI wants to know the size.
	if err != nil {
		return
	}
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
	(&cgi.Handler{Path: w.backend, Dir: w.root, Env: []string{
		"GIT_PROJECT_ROOT=" + w.root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=owner", "GIT_PROTOCOL=" + r.Header.Get("Git-Protocol"),
		"HOME=" + w.root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
	}}).ServeHTTP(out, r)
}

// sh runs a script in the project, as a command of Gemini.
func (w *pushWorld) sh(script string) string {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), "/bin/sh", "-ec", script)
	cmd.Dir = w.project
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// there is the commit of a branch at the address, or "none".
func (w *pushWorld) there(branch string) string {
	w.t.Helper()
	return w.sh("git -C " + w.root + "/demo.git rev-parse -q --verify refs/heads/" + branch + " || echo none")
}

// other is a push by somebody else, who has all branches of the address.
func (w *pushWorld) other(script string) {
	w.t.Helper()
	w.sh("rm -rf ../other && git clone -q " + w.root + "/demo.git ../other && cd ../other && " + script)
}

// pack is what the sandbox gives: all of id that the commits in known do not have.
func (w *pushWorld) pack(id string, known ...string) []byte {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), "git", "pack-objects", "--revs", "--stdout", "--no-sparse", "--delta-base-offset", "-q")
	cmd.Dir = w.project
	want := id + "\n"
	for _, one := range known {
		want += "^" + one + "\n"
	}
	cmd.Stdin = strings.NewReader(want)
	out, err := cmd.Output()
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

// begin takes the turn for the rest of the test, and fetches.
func (w *pushWorld) begin() (heads map[string]string, end func()) {
	w.t.Helper()
	end, err := w.store.Begin(w.t.Context(), w.a)
	if err != nil {
		w.t.Fatal(err)
	}
	if heads, err = w.store.Fetch(w.t.Context(), w.a); err != nil {
		w.t.Fatal(err)
	}
	return heads, end
}

// push is all steps of a push. order.ID can be a name in the project.
func (w *pushWorld) push(order Order) Result {
	w.t.Helper()
	heads, end := w.begin()
	defer end()
	if order.ID != "" {
		order.ID = w.sh("git rev-parse " + order.ID)
		if !w.store.Has(w.t.Context(), w.a, order.ID) {
			var known []string
			for _, id := range heads {
				if exec.Command("git", "-C", w.project, "cat-file", "-e", id).Run() == nil {
					known = append(known, id)
				}
			}
			if err := w.store.Import(w.t.Context(), w.a, order.ID, bytes.NewReader(w.pack(order.ID, known...))); err != nil {
				w.t.Fatal(err)
			}
		}
	}
	result, err := w.store.Send(w.t.Context(), w.a, order)
	if err != nil {
		w.t.Fatal(err)
	}
	w.hidden(result.Text)
	return result
}

// inRepo is a call of Git in the clean repository.
func (w *pushWorld) inRepo(args ...string) (string, error) {
	w.t.Helper()
	cmd, err := w.store.git(w.t.Context(), w.a, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (w *pushWorld) packs() []string {
	w.t.Helper()
	names, err := filepath.Glob(filepath.Join(w.store.repo(w.a), "objects/pack/*"))
	if err != nil {
		w.t.Fatal(err)
	}
	return names
}

// hidden checks that no login is in a text, nor in a file of the data folder.
func (w *pushWorld) hidden(text string) {
	w.t.Helper()
	bad := func(s string) bool { return strings.Contains(s, pretendToken) || strings.Contains(s, pretendLogin) }
	if bad(text) {
		w.t.Errorf("the login is in a text: %s", text)
	}
	err := filepath.WalkDir(os.Getenv("GEMFINGERS_HOME"), func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bad(string(data)) {
			w.t.Errorf("the login is in %s", path)
		}
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		w.t.Error(err)
	}
}

// asked is what the helper was asked and told.
func (w *pushWorld) asked() string {
	data, _ := os.ReadFile(w.home + "/asked")
	return string(data)
}

// running reports the processes whose ids are in a file.
func (w *pushWorld) running(file string) (pids []int) {
	data, _ := os.ReadFile(file)
	for _, field := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			w.t.Fatal(err)
		}
		if exec.Command("/bin/kill", "-0", field).Run() == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}
