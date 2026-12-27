//go:build darwin

package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/gitpush"
	"gemfingers/internal/i18n"
	"gemfingers/internal/secretfile"
	"gemfingers/internal/toolerr"
)

// fakePusher is the part of a push outside of the sandbox. It writes down every call.
type fakePusher struct {
	mu      sync.Mutex
	calls   []string
	allowed map[gitpush.Address]bool
	heads   map[string]string // What the address has.
	known   []string          // Commits behind them.
	have    map[string]bool
	news    func(id string) gitpush.News
	packs   [][]byte
	sent    []gitpush.Order // Without Dry.
	code    int             // Of the next Send.
	moved   bool            // The branch at the address moves after Fetch, so that a dry push works.
	during  map[string]func(ctx context.Context) error
}

func (f *fakePusher) called(name string, a gitpush.Address) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(name+" "+a.Name()))
}

func (f *fakePusher) wait(ctx context.Context, name string) error {
	f.mu.Lock()
	during := f.during[name]
	f.mu.Unlock()
	if during == nil {
		return ctx.Err()
	}
	return during(ctx)
}

func (f *fakePusher) Final(_ context.Context, raw string, _ bool) (gitpush.Address, error) {
	f.called("Final", gitpush.Address(raw))
	if !strings.HasPrefix(raw, "https://") {
		return "", toolerr.New("Nothing was pushed: only https works here, and this address is for ssh.")
	}
	return gitpush.Address(raw), nil
}

func (f *fakePusher) Allows(a gitpush.Address) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.allowed[a]
}

func (f *fakePusher) Allow(a gitpush.Address) error {
	f.called("Allow", a)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowed[a] = true
	return nil
}

func (f *fakePusher) Begin(ctx context.Context, a gitpush.Address) (func(), error) {
	f.called("Begin", a)
	return func() { f.called("End", a) }, ctx.Err()
}

func (f *fakePusher) Fetch(ctx context.Context, a gitpush.Address) (map[string]string, error) {
	f.called("Fetch", a)
	if err := f.wait(ctx, "Fetch"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.heads), nil
}

func (f *fakePusher) Known(_ context.Context, a gitpush.Address) ([]string, error) {
	f.called("Known", a)
	return f.known, nil
}

func (f *fakePusher) Has(_ context.Context, _ gitpush.Address, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.have[id]
}

func (f *fakePusher) Import(_ context.Context, a gitpush.Address, id string, pack io.Reader) error {
	f.called("Import", a)
	data, err := io.ReadAll(pack)
	if err != nil {
		return fmt.Errorf("the import failed: %w", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.packs, f.have[id] = append(f.packs, data), true
	return nil
}

func (f *fakePusher) Look(_ context.Context, a gitpush.Address, _, id string) (gitpush.News, error) {
	f.called("Look", a)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.news == nil {
		return gitpush.News{Commits: 1}, nil
	}
	return f.news(id), nil
}

func (f *fakePusher) Send(ctx context.Context, a gitpush.Address, o gitpush.Order) (gitpush.Result, error) {
	f.mu.Lock()
	there, moved := f.heads[o.Branch], f.moved
	f.mu.Unlock()
	if o.ID == "" && o.Was == "" { // Like the real one.
		return gitpush.Result{}, errors.New("an order without an exact commit")
	}
	if o.Dry {
		f.called("Dry", a)
		if moved {
			return gitpush.Result{Text: "To " + string(a) + "\n   main -> main"}, nil
		}
		if o.ID != "" && there == o.ID {
			return gitpush.Result{Text: "Everything up-to-date"}, nil
		}
		return gitpush.Result{Code: 1, Text: "To " + string(a) + "\n ! [rejected] " + o.Branch + " -> " + o.Branch + " (fetch first)"}, nil
	}
	f.called("Send", a)
	if err := f.wait(ctx, "Send"); err != nil {
		return gitpush.Result{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, o)
	if f.code != 0 {
		return gitpush.Result{Code: f.code, Text: "fatal: the address said no"}, nil
	}
	if f.heads[o.Branch] = o.ID; o.ID == "" {
		delete(f.heads, o.Branch)
	}
	return gitpush.Result{Text: "To " + string(a) + "\n   " + o.Branch + " -> " + o.Branch}, nil
}

func (f *fakePusher) change(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

func (f *fakePusher) orders() []gitpush.Order {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func (f *fakePusher) count(name string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.HasPrefix(call, name+" ") {
			n++
		}
	}
	return n
}

const demo = "example.com/alice/demo.git"

// pushLab is a project with one commit on main, and an address that has nothing yet.
type pushLab struct {
	*onceLab
	to *fakePusher
}

func newPushLab(t *testing.T) *pushLab {
	t.Helper()
	l := &pushLab{onceLab: newOnceLab(t), to: &fakePusher{allowed: map[gitpush.Address]bool{}, heads: map[string]string{}, have: map[string]bool{}, during: map[string]func(context.Context) error{}}}
	if !l.rt.SandboxActive() {
		t.Skip("no sandbox")
	}
	l.rt.HoldMs = 8000
	l.rt.SetPusher(l.to)
	l.sh(`git init -q -b main . && git remote add origin https://` + demo + ` && echo one > a && git add a && git commit -qm one`)
	return l
}

// sh does something in the project, as if a command of Gemini had done it.
func (l *pushLab) sh(script string) string {
	l.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = l.rt.Root()
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/var/empty", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C",
		"GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@localhost", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@localhost"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *pushLab) commit(name string) (id string) {
	l.Helper()
	return l.sh("echo " + name + " > " + name + " && git add " + name + " && git commit -qm " + name + " && git rev-parse HEAD")
}

// allow is what the owner has approved before.
func (l *pushLab) allow() { l.to.change(func() { l.to.allowed["https://"+demo] = true }) }

func (l *pushLab) push(command string) <-chan reply {
	return l.send(l.Context(), "s1", command, CommandOptions{})
}

func (l *pushLab) good(r reply, want string) {
	l.Helper()
	if r.err != nil || !strings.HasPrefix(r.text, "Command exited with code 0.\n\n") || !strings.Contains(r.text, want) {
		l.Fatalf("want a push with %q, got %q %v", want, r.text, r.err)
	}
}

// asked is the reason of the one request, when a call waits for it.
func (l *pushLab) asked(not string) (id, reason string) {
	l.Helper()
	eventually(l.T, "a new question", func() bool { list := l.rt.PendingApprovals(); return len(list) == 1 && list[0].ID != not })
	id = l.question()
	return id, l.rt.PendingApprovals()[0].Reason
}

func (l *pushLab) onlyLocal() {
	l.Helper()
	for _, name := range []string{"Allow", "Begin", "Fetch", "Import", "Dry", "Send"} {
		if n := l.to.count(name); n != 0 {
			l.Fatalf("%s was called %d times: %q", name, n, l.to.calls)
		}
	}
}

func TestTheFirstPushAsksForTheAddress(t *testing.T) {
	l := newPushLab(t)
	head := l.sh("git rev-parse HEAD")
	call := l.push("git push origin main")
	id, reason := l.asked("")
	if !strings.Contains(reason, demo) {
		t.Fatal(reason)
	}
	l.onlyLocal()
	l.decide(id, true, true)
	l.good(l.get(call), "main -> main")
	if got, want := strings.Join(l.to.calls, ","), strings.ReplaceAll("Final @,Final @,Allow @,Begin @,Fetch @,Import @,Look @,Send @,End @", "@", demo); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if sent := l.to.orders(); len(sent) != 1 || sent[0] != (gitpush.Order{Branch: "main", ID: head}) {
		t.Fatalf("%+v", sent)
	}
	if got := l.sh("git rev-parse refs/remotes/origin/main"); got != head {
		t.Errorf("the project does not know the push: %s", got)
	}

	head = l.commit("two")
	l.good(l.get(l.push("git push origin main 2>&1")), "main -> main")
	l.noQuestion()
	if sent := l.to.orders(); len(sent) != 2 || sent[1].ID != head {
		t.Fatalf("%+v", sent)
	}
	if saved := l.saved.Load(); saved != 0 {
		t.Errorf("%d checkpoints, but a push changes no file", saved)
	}
}

// The new commits really are complete: Git takes them in an empty repository.
func TestThePackOfAPushIsComplete(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	first := l.sh("git rev-parse HEAD")
	l.good(l.get(l.push("git push origin main")), "main -> main")
	l.sh("git switch -qc side")
	head := l.commit("two")
	l.good(l.get(l.push("git push origin side")), "side -> side")
	bare := t.TempDir()
	for i, pack := range l.to.packs {
		cmd := exec.Command("/bin/sh", "-c", "[ -d objects ] || git init -q --bare . ; git index-pack --stdin --fsck-objects")
		cmd.Dir, cmd.Stdin = bare, bytes.NewReader(pack)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=/var/empty", "GIT_CONFIG_NOSYSTEM=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pack %d: %v %s", i, err, out)
		}
	}
	if out := l.sh("git --git-dir='" + bare + "' rev-list --objects " + head + " | wc -l"); out != "6" || objects(l.to.packs[1]) != 3 {
		t.Errorf("%s objects, and %d in the second pack", out, objects(l.to.packs[1]))
	}
	if first == head {
		t.Fatal("one commit")
	}
}

// With a bitmap index, Git leaves out what any old commit at the address has. The
// server has only the names of that, so a file as it was before must be in the pack.
func TestAPackWithAnOldContentAgain(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.sh("echo two > a && git commit -qam two")
	l.good(l.get(l.push("git push origin main")), "main -> main")
	l.sh("git repack -qadb && ls .git/objects/pack/*.bitmap && echo one > a && git commit -qam three")
	l.good(l.get(l.push("git push origin HEAD")), "main -> main")
	if n := objects(l.to.packs[len(l.to.packs)-1]); len(l.to.packs) != 2 || n != 3 { // A commit, its list of files, and a.
		t.Errorf("%d objects", n)
	}
}

// Somebody else has pushed, and the project does not have that commit. The history
// that both have must not come out of the project again.
func TestThePackAfterAPushOfSomebodyElse(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	first := l.sh("git rev-parse HEAD")
	l.commit("two")
	theirs := strings.Repeat("1", 40)
	l.to.heads["main"], l.to.known = theirs, []string{theirs, first}
	l.good(l.get(l.push("git push origin main")), "main -> main")
	if n := objects(l.to.packs[0]); n != 3 || l.to.count("Known") != 1 {
		t.Errorf("%d objects", n)
	}
	l.commit("three")
	l.good(l.get(l.push("git push origin HEAD")), "main -> main")
	if n := objects(l.to.packs[1]); n != 3 || l.to.count("Known") != 1 {
		t.Errorf("%d objects, %q", n, l.to.calls)
	}
}

func objects(pack []byte) int {
	if len(pack) < 12 {
		return 0
	}
	return int(binary.BigEndian.Uint32(pack[8:12]))
}

func secretNews(string) gitpush.News {
	return gitpush.News{Commits: 1, Found: []gitpush.Finding{{What: gitpush.SecretFile, Commit: "abc1234", File: ".env"}}}
}

func TestTwoQuestionsInOnePush(t *testing.T) {
	l := newPushLab(t)
	l.to.news = secretNews
	head := l.sh("git rev-parse HEAD")
	call := l.push("git push origin main")
	id, _ := l.asked("")
	l.decide(id, true, true)
	next, reason := l.asked(id)
	if !strings.Contains(reason, ".env") || !strings.Contains(reason, "abc1234") || !strings.Contains(reason, head) || !strings.Contains(reason, demo) {
		t.Fatal(reason)
	}
	if n := l.to.count("Send"); n != 0 {
		t.Fatal("it was sent before the answer")
	}
	l.decide(next, true, true)
	l.good(l.get(call), "main -> main")
	l.noQuestion()
	if l.to.count("Import") != 1 || l.to.count("Allow") != 1 || len(l.to.orders()) != 1 {
		t.Errorf("%q", l.to.calls)
	}
}

func TestADeniedPush(t *testing.T) {
	l := newPushLab(t)
	call := l.push("git push origin main")
	id, _ := l.asked("")
	l.decide(id, false, true)
	l.refused(l.get(call), "The owner denied this command")
	l.onlyLocal()

	l.allow()
	l.to.news = secretNews
	l.commit("two")
	call = l.push("git push")
	if r := l.get(call); !strings.Contains(r.text, "no upstream branch") { // Of Git itself.
		t.Fatalf("%+v", r)
	}
	call = l.push("git push -u origin main")
	id, _ = l.asked("")
	l.decide(id, false, true)
	l.refused(l.get(call), "The owner denied this command")
	if len(l.to.orders()) != 0 {
		t.Error("it was sent")
	}
}

func TestAPushAfterTheTimeIsOver(t *testing.T) {
	l := newPushLab(t)
	l.rt.HoldMs = 2500
	call := l.push("git push origin main")
	id, _ := l.asked("")
	r := l.get(call)
	l.refused(r, "The owner has not decided yet about the push to "+demo)
	l.onlyLocal()
	l.rt.HoldMs = 8000
	l.decide(id, true, false)
	l.good(l.get(l.push("git push origin main")), "main -> main") // He wrote "go on".
	if len(l.to.orders()) != 1 {
		t.Errorf("%+v", l.to.orders())
	}
	l.noQuestion()
}

func TestTheAddressChangesBeforeTheAnswer(t *testing.T) {
	l := newPushLab(t)
	call := l.push("git push origin main")
	id, _ := l.asked("")
	l.sh("git remote set-url origin https://example.org/other.git")
	l.decide(id, true, true)
	next, reason := l.asked(id)
	if !strings.Contains(reason, "example.org/other.git") || strings.Contains(reason, demo) {
		t.Fatal(reason)
	}
	l.onlyLocal()
	l.decide(next, false, true)
	l.refused(l.get(call), "denied")
	l.onlyLocal()
}

func TestANewCommitBeforeTheAnswer(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.news = secretNews
	call := l.push("git push origin main")
	id, _ := l.asked("")
	head := l.commit("two")
	l.decide(id, true, true)
	next, reason := l.asked(id)
	if !strings.Contains(reason, head) {
		t.Fatal(reason)
	}
	if len(l.to.orders()) != 0 {
		t.Fatal("it was sent")
	}
	l.decide(next, true, true)
	l.good(l.get(call), "main -> main")
	if sent := l.to.orders(); len(sent) != 1 || sent[0].ID != head {
		t.Errorf("%+v", sent)
	}
}

// A command can write .env, and what it writes there is hidden in texts. It must not make
// the question for another commit, or for another branch, the same.
func TestAQuestionHidesNothingOfThePush(t *testing.T) {
	hide := func(l *pushLab, one, two string) {
		l.Helper()
		l.sh("mkdir -p x && echo API_KEY=" + one + " > .env && echo API_KEY=" + two + " > x/.env")
		secretfile.For(l.rt.Workspace).SetSources(secretfile.Sources{Files: func() []string { return []string{".env", "x/.env"} }})
	}
	again := func(l *pushLab, call <-chan reply, id, want string) {
		l.Helper()
		l.decide(id, true, true)
		next, reason := l.asked(id)
		if !strings.Contains(reason, want) || len(l.to.orders()) != 0 {
			l.Fatalf("want a question about %s: %s, sent %+v", want, reason, l.to.orders())
		}
		l.decide(next, true, true)
		l.good(l.get(call), " -> ")
	}
	t.Run("commit", func(t *testing.T) {
		for _, command := range []string{"git push origin main", "git push --force origin main"} {
			l := newPushLab(t)
			l.allow()
			a, b := l.commit("harmless"), l.commit("evil")
			hide(l, a, b)
			l.sh("git reset -q --hard " + a)
			l.to.news = secretNews
			if strings.Contains(command, "force") {
				l.to.heads["main"] = strings.Repeat("1", 40)
				l.to.news = func(string) gitpush.News { return gitpush.News{Commits: 1, Behind: 3} }
			}
			call := l.push(command)
			id, reason := l.asked("")
			if !strings.Contains(reason, a) {
				t.Errorf("the owner does not see the commit: %s", reason)
			}
			l.sh("git reset -q --hard " + b)
			again(l, call, id, b)
			if sent := l.to.orders(); len(sent) != 1 || sent[0].ID != b {
				t.Errorf("%+v", sent)
			}
		}
	})
	t.Run("branch", func(t *testing.T) {
		one, two := randomValue, strings.ToUpper(randomValue)+"9z"
		l := newPushLab(t)
		l.allow()
		hide(l, one, two)
		l.to.news = secretNews
		l.sh("git checkout -q -b " + one + " && git branch " + two)
		call := l.push("git push origin HEAD")
		id, _ := l.asked("")
		l.sh("git checkout -q " + two)
		again(l, call, id, two)
	})
}

func TestTheBranchMovesBeforeAForce(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
	l.to.heads["main"] = one
	l.to.news = func(string) gitpush.News { return gitpush.News{Commits: 1, Behind: 3} }
	head := l.sh("git rev-parse HEAD")

	r := l.get(l.push("git push origin main")) // Without force it is Git's own text, and no question.
	if r.err != nil || !strings.HasPrefix(r.text, "Command exited with code 1.") || !strings.Contains(r.text, "rejected") {
		t.Fatalf("%+v", r)
	}
	l.noQuestion()
	call := l.push("git push --force origin main")
	id, reason := l.asked("")
	if !strings.Contains(reason, one) || !strings.Contains(reason, head) || !strings.Contains(reason, "3") {
		t.Fatal(reason)
	}
	l.to.change(func() { l.to.heads["main"] = two })
	l.decide(id, true, true)
	next, reason := l.asked(id)
	if !strings.Contains(reason, two) || len(l.to.orders()) != 0 {
		t.Fatal(reason, l.to.orders())
	}
	l.decide(next, true, true)
	l.good(l.get(call), "main -> main")
	if sent := l.to.orders(); len(sent) != 1 || sent[0] != (gitpush.Order{Branch: "main", ID: head, Was: two}) {
		t.Errorf("%+v", sent)
	}
}

// A force that takes nothing away is a plain push: no question, and it can only add.
func TestAForceThatOnlyAdds(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.heads["main"] = strings.Repeat("1", 40)
	l.good(l.get(l.push("git push --force origin main")), "main -> main")
	if sent := l.to.orders(); len(sent) != 1 || sent[0].Was != "" {
		t.Errorf("%+v", sent)
	}
}

// What the address has decides what is new, and not what the project says about it.
func TestTheProjectCannotHideNewCommits(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.heads["main"] = l.sh("git rev-parse HEAD")
	head := l.commit("two")
	l.sh("git update-ref refs/remotes/origin/main HEAD")
	var looked string
	l.to.news = func(id string) gitpush.News { looked = id; return secretNews(id) }
	call := l.push("git push origin main")
	id, _ := l.asked("")
	if looked != head || len(l.to.packs) != 1 || objects(l.to.packs[0]) != 3 {
		t.Fatalf("looked at %s, %d packs", looked, len(l.to.packs))
	}
	l.decide(id, true, true)
	l.good(l.get(call), "main -> main")
}

func TestAPushTakesNothingFromOutside(t *testing.T) {
	for name, attack := range map[string]struct{ script, want string }{
		"alternates":     {`echo "$O/.git/objects" > .git/objects/info/alternates; echo $(git -C "$O" rev-parse HEAD) > .git/refs/heads/main`, ""},
		"linked objects": {`rm -rf .git/objects; ln -s "$O/.git/objects" .git/objects; echo $(git -C "$O" rev-parse HEAD) > .git/refs/heads/main`, ""},
		"linked refs":    {`rm -rf .git/refs; ln -s "$O/.git/refs" .git/refs; echo "$O/.git/objects" > .git/objects/info/alternates`, ""},
		"commondir":      {`echo "$O/.git" > .git/commondir`, ""},
		"a file":         {`mv .git real; echo "gitdir: $O/.git" > .git`, "leads to another place"},
		"a link":         {`mv .git real; ln -s "$O/.git" .git`, "leads to another place"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			l.allow()
			outside := t.TempDir()
			l.sh(`O='` + outside + `'; cd "$O"; git init -q -b main .; echo secret > s; git add s; git commit -qm outside; cd "$OLDPWD"; ` + attack.script + `; git cat-file -e HEAD`) // Outside of the sandbox it works.
			r := l.get(l.push("git push origin main"))
			t.Logf("%q %v", r.text, r.err)
			if r.err == nil && strings.HasPrefix(r.text, "Command exited with code 0.") || attack.want != "" && (r.err == nil || !strings.Contains(r.err.Error(), attack.want)) {
				t.Errorf("%+v", r)
			}
			for _, pack := range l.to.packs {
				if len(pack) > 0 {
					t.Errorf("%d objects left the sandbox", objects(pack))
				}
			}
			if len(l.to.orders()) != 0 {
				t.Error("it was sent")
			}
		})
	}
}

func TestAPushStartsNoProgramOfTheProject(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.sh(`P="$PWD/program"; printf '#!/bin/sh\necho x >> "%s/ran"\n' "$PWD" > "$P"; chmod 755 "$P"
for hook in pre-push reference-transaction post-update; do cp "$P" .git/hooks/$hook; done
git config core.fsmonitor "$P"; git config core.pager "$P"; git config pager.push "$P"; git config alias.push "!$P"; git config core.sshCommand "$P"
git config credential.helper "$P"; git config remote.origin.receivepack "$P"; git config push.gpgSign if-asked; git config gpg.program "$P"; rm -f ran`)
	l.good(l.get(l.push("git push -u origin main")), "main -> main")
	l.ran(0)
	if got := l.sh("git -c core.hooksPath=/dev/null -c core.fsmonitor=false rev-parse --abbrev-ref main@{upstream}"); got != "origin/main" {
		t.Error(got)
	}
}

func TestWhatEndsAPush(t *testing.T) {
	until := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	look := func(l *pushLab, _ func()) {
		if err := l.rt.SetLevel(Look, 0); err != nil {
			l.Error(err)
		}
	}
	for name, one := range map[string]struct {
		during string
		end    func(l *pushLab, leave func())
		want   string
	}{
		"look in fetch": {"Fetch", look, "the level is look"},
		"look in send":  {"Send", look, "may have arrived"},
		"a role in send": {"Send", func(l *pushLab, _ func()) {
			l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"src"}})
		}, "may have arrived"},
		"stop in send":  {"Send", func(l *pushLab, _ func()) { l.rt.KillAll() }, "The server is stopping"},
		"stop in fetch": {"Fetch", func(l *pushLab, _ func()) { l.rt.KillAll() }, "The server is stopping"},
		"gone in fetch": {"Fetch", func(_ *pushLab, leave func()) { leave() }, "canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			l.allow()
			begun := make(chan bool, 1)
			l.to.during[one.during] = func(ctx context.Context) error { begun <- true; return until(ctx) }
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			call := l.send(ctx, "s1", "git push origin main", CommandOptions{})
			<-begun
			start := time.Now()
			one.end(l, leave)
			l.refused(l.get(call), one.want)
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("it took %s", took)
			}
			eventually(t, "the end", func() bool { return l.to.count("End") == 1 })
			if len(l.to.orders()) != 0 {
				t.Error("it was sent")
			}
		})
	}
}

// A push that has begun goes on when its client has gone.
func TestAClientThatGoesDuringTheSend(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	begun, end := make(chan bool, 1), make(chan bool)
	l.to.during["Send"] = func(ctx context.Context) error {
		begun <- true
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end:
			return nil
		}
	}
	ctx, leave := context.WithCancel(t.Context())
	call := l.send(ctx, "s1", "git push origin main", CommandOptions{})
	<-begun
	leave()
	time.Sleep(200 * time.Millisecond)
	close(end)
	l.get(call)
	eventually(t, "the push", func() bool { return len(l.to.orders()) == 1 })
	eventually(t, "the note in the project", func() bool {
		_, err := os.Stat(filepath.Join(l.rt.Root(), ".git/refs/remotes/origin/main"))
		return err == nil
	})
}

// He takes the address back, or lowers the level, while Look works: nothing is sent, and
// the approval for the secret file is still there.
func TestTheRightsJustBeforeTheSend(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.news = func(id string) gitpush.News { delete(l.to.allowed, "https://"+demo); return gitpush.News{} }
	l.refused(l.get(l.push("git push origin main")), "took back")
	if len(l.to.orders()) != 0 {
		t.Error("it was sent")
	}
	l.allow()
	l.to.news = secretNews
	call := l.push("git push origin main")
	id, _ := l.asked("")
	l.to.change(func() {
		l.to.news = func(id string) gitpush.News { delete(l.to.allowed, "https://"+demo); return secretNews(id) }
	})
	l.decide(id, true, true)
	l.refused(l.get(call), "took back")
	l.allow()
	l.to.change(func() { l.to.news = secretNews })
	l.good(l.get(l.push("git push origin main")), "main -> main")
	if len(l.to.orders()) != 1 {
		t.Errorf("%+v", l.to.orders())
	}
}

// The context of a script does not end with the connection.
func TestAPushOfAScriptWhoseConnectionEnds(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.rt.Session("s1", owner)
	l.to.news = func(string) gitpush.News { l.rt.EndClient(owner); return gitpush.News{Commits: 1} }
	_, _ = l.rt.Once(t.Context(), "s1", Call{Tool: "execute", Text: "script"}, func(ctx context.Context) (string, error) {
		text, err := RunCommandWith(InScript(ctx), l.rt, l.rt.Session("s1"), "git push origin main", CommandOptions{})
		if err == nil {
			t.Errorf("it ran: %s", text)
		}
		return text, err
	})
	if l.to.count("Look") != 1 || len(l.to.orders()) != 0 {
		t.Errorf("%q", l.to.calls)
	}
}

// Less was allowed for a moment while he was asked, and then more again.
func TestAnApprovalOfAPushEndsWithALowerLevel(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.news = secretNews
	const command = "git push origin main"
	call := l.push(command)
	id, _ := l.asked("")
	l.to.change(func() {
		l.to.news = func(id string) gitpush.News { delete(l.to.allowed, "https://"+demo); return secretNews(id) }
	})
	l.decide(id, true, true)
	l.refused(l.get(call), "took back") // The approval is still there.
	for _, level := range []Level{Look, Build} {
		if err := l.rt.SetLevel(level, 0); err != nil {
			t.Fatal(err)
		}
	}
	l.allow()
	l.to.change(func() { l.to.news = secretNews })
	call = l.push(command)
	next, _ := l.asked(id)
	l.decide(next, false, true)
	l.refused(l.get(call), "denied")
	if len(l.to.orders()) != 0 {
		t.Error("it was sent")
	}
}

func TestTwoEqualPushesAreOne(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	doubleTime = 3 * time.Second
	first := l.push("git push origin main")
	time.Sleep(300 * time.Millisecond)
	second := l.send(t.Context(), "s2", "git push origin main", CommandOptions{})
	l.good(l.get(first), "main -> main")
	l.good(l.get(second), "main -> main")
	if len(l.to.orders()) != 1 {
		t.Errorf("%+v", l.to.orders())
	}
}

func TestARejectedPushRunsAgainAfterAPull(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	keepTime = 30 * time.Second
	l.to.code = 1
	const command = "git push origin main"
	if r := l.get(l.push(command)); r.err != nil || r.text != "Command exited with code 1.\n\nfatal: the address said no" {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(l.rt.Root(), ".git/refs/remotes")); err == nil && l.sh("git for-each-ref refs/remotes") != "" {
		t.Error("the project believes in a push that failed")
	}
	if r := l.get(l.push(command)); !strings.Contains(r.text, "Not run again") {
		t.Fatalf("a double: %+v", r)
	}
	l.to.change(func() { l.to.code = 0 })
	if r := l.get(l.send(t.Context(), "s1", "echo pulled", CommandOptions{})); r.err != nil {
		t.Fatal(r.err)
	}
	l.good(l.get(l.push(command)), "main -> main")
}

func TestWhatGitItselfRefuses(t *testing.T) {
	for name, one := range map[string]struct{ script, command, want string }{
		"no upstream":         {"true", "git push", "fatal: The current branch main has no upstream branch."},
		"detached":            {"git checkout -q --detach", "git push", "fatal: You are not currently on a branch."},
		"detached, by HEAD":   {"git checkout -q --detach", "git push origin HEAD", "fatal: You are not currently on a branch."},
		"no remote":           {"git remote remove origin", "git push", "fatal: No configured push destination."},
		"no such remote":      {"true", "git push nowhere main", "No such remote 'nowhere'"},
		"no commit":           {"rm -rf .git && git init -q -b main . && git remote add origin https://" + demo, "git push origin main", "error: src refspec main does not match any"},
		"no such branch":      {"true", "git push origin other", "error: src refspec other does not match any"},
		"no repository":       {"rm -rf .git", "git push", "fatal: not a git repository (or any of the parent directories): .git"},
		"a broken repository": {"rm .git/HEAD", "git push", "fatal: not a git repository"},
		"broken settings":     {"echo '[x' >> .git/config", "git push origin main", "fatal: bad config line"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			l.allow()
			l.sh(one.script)
			r := l.get(l.push(one.command))
			if r.err != nil || !strings.HasPrefix(r.text, "Command exited with code ") || strings.HasPrefix(r.text, "Command exited with code 0.") || !strings.Contains(r.text, one.want) {
				t.Errorf("want %q, got %q %v", one.want, r.text, r.err)
			}
			l.noQuestion()
			l.onlyLocal()
		})
	}
}

// What the server does not guess, it refuses before a question.
func TestWhatTheServerDoesNotPush(t *testing.T) {
	for name, one := range map[string]struct{ script, command, want string }{
		"another command":    {"true", "git add . && git commit -m x && git push", "Send git push alone"},
		"a tag":              {"true", "git push --tags origin", "Send git push alone"},
		"its own refspec":    {"git config remote.origin.push refs/heads/main:refs/heads/x && git config branch.main.merge refs/heads/main && git config branch.main.remote origin", "git push", "Name the remote and the branch"},
		"another upstream":   {"git config push.default upstream && git config branch.main.merge refs/heads/x && git config branch.main.remote origin", "git push", "Name the remote and the branch"},
		"mapped, by name":    {"git config remote.origin.push refs/heads/main:refs/heads/review", "git push origin main", "only under its own name"},
		"mapped, by pattern": {"git config remote.origin.push '+refs/heads/*:refs/for/*'", "git push -u origin main", "only under its own name"},
		"upstream, by name":  {"git config push.default upstream && git config branch.main.remote origin && git config branch.main.merge refs/heads/develop", "git push --force origin main", "only under its own name"},
		"two push addresses": {"git config --add remote.origin.pushurl https://a.example/x && git config --add remote.origin.pushurl https://b.example/x", "git push origin main", "more than one address"},
		"ssh":                {"git remote set-url origin git@example.com:alice/demo.git", "git push origin main", "only https"},
		"a strange name":     {`git symbolic-ref HEAD 'refs/heads/a$b' && git commit -qm x --allow-empty && git config push.default current`, "git push", "Only letters"},
		"a long name":        {"git branch " + strings.Repeat("a", 101), "git push origin " + strings.Repeat("a", 101), "at most 100"},
		"no folder":          {"true", "cd nowhere && git push", "Nothing "},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			l.allow()
			l.sh(one.script)
			before := l.sh("git log --oneline --all")
			l.refused(l.get(l.push(one.command)), one.want)
			l.noQuestion()
			l.onlyLocal()
			if l.sh("git log --oneline --all") != before {
				t.Error("something ran")
			}
		})
	}
}

// Settings that change nothing for a push with the name of a branch. Git does the same.
func TestSettingsThatDoNotMoveABranch(t *testing.T) {
	const upstream = "git config push.default upstream && git config branch.main.remote origin && git config branch.main.merge refs/heads/"
	for name, one := range map[string]struct{ script, command string }{
		"its own name":    {"git config remote.origin.push refs/heads/main && git config --add remote.origin.push '+refs/heads/*:refs/heads/*' && git config --add remote.origin.push HEAD", "git push origin main"},
		"upstream":        {upstream + "main", "git push origin main"},
		"HEAD":            {upstream + "develop", "git push origin HEAD"},
		"delete":          {upstream + "develop", "git push --delete origin main"},
		"another default": {"git config push.default matching && git config branch.main.merge refs/heads/develop", "git push origin main"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			l.allow()
			l.sh(one.script)
			// Git itself, in a copy with an address on the disk.
			bare := t.TempDir()
			before := "main"
			if name == "delete" {
				l.sh("git init -q --bare -b none '" + bare + "' && git push -q '" + bare + "' main:main main:develop")
				l.to.heads["main"], before = l.sh("git rev-parse HEAD"), "develop"
			} else {
				l.sh("git init -q --bare -b none '" + bare + "'")
			}
			l.sh("git config remote.origin.pushurl '" + bare + "' && " + one.command + " 2>&1 && git config --unset remote.origin.pushurl")
			if got := l.sh("git --git-dir='" + bare + "' for-each-ref --format='%(refname:short)'"); got != before {
				t.Fatalf("Git itself has %q", got)
			}
			call := l.push(one.command)
			if name == "delete" {
				id, _ := l.asked("")
				l.decide(id, true, true)
			}
			l.good(l.get(call), "main -> main")
			if sent := l.to.orders(); len(sent) != 1 || sent[0].Branch != "main" {
				t.Errorf("%+v", sent)
			}
		})
	}
}

func TestAPushThatGoesTheUsualWay(t *testing.T) {
	const plain = "git push origin main"
	for name, one := range map[string]struct {
		set     func(l *pushLab)
		command string
		opt     CommandOptions
	}{
		"something else": {func(*pushLab) {}, "echo git push", CommandOptions{}},
		"no pusher":      {func(l *pushLab) { l.rt.SetPusher(nil) }, plain, CommandOptions{}},
		"local":          {func(l *pushLab) { l.rt.SetWebApproval(false, "") }, plain, CommandOptions{}},
		"yolo":           {func(l *pushLab) { l.rt.SetYolo(true) }, plain, CommandOptions{}},
		"look":           {func(l *pushLab) { _ = l.rt.SetLevel(Look, 0) }, plain, CommandOptions{}},
		"look and more":  {func(l *pushLab) { _ = l.rt.SetLevel(Look, 0) }, "true && git push", CommandOptions{}},
		"no sandbox":     {func(l *pushLab) { l.rt.SetSandbox(false) }, plain, CommandOptions{}},
		"a check":        {func(*pushLab) {}, plain, CommandOptions{Check: &Check{}}},
		"more, with ssh": {func(l *pushLab) { l.rt.SetPolicy(config.Policy{AllowSSH: true}) }, "true && git push", CommandOptions{}},
		"an ssh address, allow": {func(l *pushLab) {
			l.rt.SetPolicy(config.Policy{AllowSSH: true})
			l.sh("git remote set-url origin git@example.com:x/y.git")
		}, plain, CommandOptions{}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPushLab(t)
			one.set(l)
			if text, done, err := l.rt.serverPush(t.Context(), l.rt.Session("s1", owner), one.command, one.opt); done || err != nil {
				t.Errorf("%q %v", text, err)
			}
			l.onlyLocal()
		})
	}
}

func TestUpstreamAndDelete(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.good(l.get(l.push("git push origin main")), "main -> main")
	l.good(l.get(l.push("git push -u origin HEAD")), "Everything up-to-date") // Git sets the upstream then too.
	if got := l.sh("git rev-parse --abbrev-ref main@{upstream}"); got != "origin/main" {
		t.Fatal(got)
	}
	head := l.commit("two")
	l.good(l.get(l.push("git push")), "main -> main")
	l.noQuestion()

	call := l.push("git push --delete origin main")
	id, reason := l.asked("")
	if !strings.Contains(reason, head) {
		t.Fatal(reason)
	}
	l.decide(id, true, true)
	l.good(l.get(call), "main -> main")
	if sent := l.to.orders(); len(sent) != 3 || sent[2] != (gitpush.Order{Branch: "main", Was: head}) {
		t.Errorf("%+v", sent)
	}
	if got := l.sh("git for-each-ref refs/remotes"); got != "" {
		t.Error(got)
	}
	r := l.get(l.push("git push --delete origin gone"))
	if r.err != nil || !strings.HasPrefix(r.text, "Command exited with code 1.\n\nerror: unable to delete 'gone': remote ref does not exist\n") {
		t.Errorf("%+v", r)
	}
	l.noQuestion()
	if len(l.to.orders()) != 3 {
		t.Error("it was sent")
	}
}

// A dry push that works says nothing about a real one.
func TestADryPushIsNoPush(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.heads["main"], l.to.moved = strings.Repeat("1", 40), true
	l.to.news = func(string) gitpush.News { return gitpush.News{Commits: 1, Behind: 1} }
	l.refused(l.get(l.push("git push origin main")), "Send git push again")
	if got := l.sh("git for-each-ref refs/remotes"); got != "" || len(l.to.orders()) != 0 {
		t.Error("the project believes in a push that was none:", got)
	}
}

func TestAPushInARole(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Folders: []string{"src"}})
	l.refused(l.get(l.push("git push origin main")), `the role "r"`)
	l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Tools: []string{"read_file"}})
	l.refused(l.get(l.push("git push origin main")), "does not have the tool run_command")
	l.onlyLocal()
	l.rt.SetRoleLimits(&RoleLimits{Name: "r", Level: Build, Keep: []string{".git"}})
	l.good(l.get(l.push("git push origin main")), "main -> main")
	if got := l.sh("git for-each-ref refs/remotes"); got != "" {
		t.Error("it changed what the role keeps:", got)
	}
}

// Without an id, Send deletes the branch. A step that ends too early must not lead there.
func TestAStepThatEndsTooEarlyDeletesNothing(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.to.heads["main"] = strings.Repeat("1", 40)
	p := &onePush{rt: l.rt, to: l.to, session: l.rt.Session("s1", owner), branch: "main", before: l.rt.rights()}
	if err := p.mayStart(t.Context(), "https://"+demo, gitpush.Order{Branch: "main"}); err == nil {
		t.Error("a delete that nobody asked for")
	}
	old := localTime
	localTime = time.Millisecond
	defer func() { localTime = old }()
	l.refused(l.get(l.push("git push origin main")), "too long")
	l.onlyLocal()
}

// The approval is for the text that he read, so the same push must give the same text.
func TestTheReasonOfAQuestion(t *testing.T) {
	const evil = "{commit}/{branch}{id}\n\u202eaddress{address}"
	a, id := gitpush.Address("https://"+demo), strings.Repeat("a", 40)
	many := []gitpush.Finding{{What: gitpush.Workflow, Commit: "abc", File: "ci.yml"}}
	for i := range 5 {
		many = append(many, gitpush.Finding{What: gitpush.SecretFile, Commit: "abc", File: strings.Repeat("long/", 100) + fmt.Sprintf(".env%d", i)})
	}
	many = append(many, gitpush.Finding{What: gitpush.SecretValue, Commit: "abc"}, gitpush.Finding{What: gitpush.TooMuch})
	for _, one := range []struct {
		found     []gitpush.Finding
		want, not []string
	}{
		{[]gitpush.Finding{{What: gitpush.Workflow, Commit: "abc", File: evil}}, []string{"abc", "?commit?/?branch??id???address?address?"}, nil},
		{many, []string{i18n.T("push.too_much", nil), i18n.T("push.secret_message", map[string]any{"commit": "abc"}), ".env0", ".env1", ".env2", "And 2 more secret file(s)", "ci.yml"}, []string{".env3", "more workflow"}},
	} {
		first := lookText(a, "main", id, one.found)
		for range 50 {
			if again := lookText(a, "main", id, one.found); again != first {
				t.Fatalf("%q\n%q", first, again)
			}
		}
		if strings.ContainsAny(first, "\n\u202e{}") || strings.Count(first, demo) != 1 || strings.Count(first, id) != 1 || len(first) > 1500 ||
			slices.ContainsFunc(one.want, func(s string) bool { return !strings.Contains(first, s) }) || slices.ContainsFunc(one.not, func(s string) bool { return strings.Contains(first, s) }) {
			t.Errorf("%q", first)
		}
	}
	if many[0].File != "ci.yml" {
		t.Error("it changed the list of Look")
	}
}

// Harmless findings must not push another one out of the question without a word.
func TestTheQuestionHidesNoKind(t *testing.T) {
	list := func(what gitpush.What, form string, n int) (found []gitpush.Finding) {
		for i := range n {
			found = append(found, gitpush.Finding{What: what, Commit: "abc", File: fmt.Sprintf(form, i)})
		}
		return found
	}
	keys, flows := list(gitpush.SecretFile, "k%d.pem", 5), list(gitpush.Workflow, ".github/workflows/a%d.yml", 5)
	evil := gitpush.Finding{What: gitpush.Workflow, Commit: "def", File: ".github/workflows/evil.yml"}
	for name, one := range map[string]struct {
		found []gitpush.Finding
		want  []string
	}{
		"five secret files": {append(keys, evil), []string{"k0.pem", "evil.yml", "And 2 more secret file(s)"}},
		"five workflows":    {append(flows, evil), []string{"a0.yml", "a4.yml", "evil.yml"}},
		"secret values":     {append(list(gitpush.SecretValue, "v%d.txt", 9), keys[0], evil), []string{"k0.pem", "evil.yml", "And 6 more secret value(s)"}},
		"many workflows":    {append(list(gitpush.Workflow, ".github/workflows/a%d.yml", 100), evil), []string{"a19.yml", "And 81 more changed workflow(s)"}},
	} {
		text := lookText("https://"+demo, "main", strings.Repeat("c", 40), one.found)
		for _, want := range one.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: no %q in %s", name, want, text)
			}
		}
	}
}

// Marks stand above and below their letter. Many of them cover the lines around it.
func TestTheMarksInAShownName(t *testing.T) {
	for name, want := range map[string]string{
		"cafe\u0301.pem":                                  "cafe\u0301.pem", // As a Mac writes it.
		"\u0930\u093e\u091c\u093c\u0940.env":              "\u0930\u093e\u091c\u093c\u0940.env",
		"a" + strings.Repeat("\u0301", 5) + "b\u0301.pem": "a" + strings.Repeat("\u0301", maxMarks) + "??b\u0301.pem",
		"a\u0489\u20dd.pem":                               "a??.pem", // These go around the letters beside them too.
	} {
		if got := shownName(name); got != want {
			t.Errorf("%+q: %+q", name, got)
		}
	}
	marks := 0
	for _, c := range shownName(strings.Repeat("\u0301\u0302\u0308", 100) + ".pem") {
		if marks++; c != '\u0301' && c != '\u0302' && c != '\u0308' {
			marks = 0
		}
		if marks > maxMarks {
			t.Fatal("too many marks on one letter")
		}
	}
}

// Git treats HEAD as a name, and ReadPush leaves it out.
func TestAPushThatNamesHEAD(t *testing.T) {
	for command, want := range map[string]bool{
		"git push origin HEAD": true, "git push -u origin HEAD 2>&1": true, `cd a && git push origin "HEAD" -u`: true, "git push -f origin HEAD": true,
		"git push": false, "git push origin": false, "git push origin main": false, "cd HEAD && git push origin": false, "git -C HEAD push": false,
	} {
		remote := "origin"
		if !strings.Contains(command, remote) {
			remote = ""
		}
		if got := namesHead(command, remote); got != want {
			t.Errorf("%s: %v", command, got)
		}
	}
	if namesHead("git push HEAD", "HEAD") {
		t.Error("a remote with this name")
	}
}

// A secret value of the project reaches Gemini neither in the text of Git nor in an error.
func TestTheTextOfAPushHidesSecretValues(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.sh("echo API_KEY=" + randomValue + " > .env && git remote set-url origin https://example.com/" + randomValue + "/x.git")
	secretfile.For(l.rt.Workspace).SetSources(secretfile.Sources{Files: func() []string { return []string{".env"} }})
	l.to.allowed["https://example.com/"+randomValue+"/x.git"] = true
	r := l.get(l.push("git push origin main"))
	l.good(r, "main -> main")
	if strings.Contains(r.text, randomValue) {
		t.Error(r.text)
	}
	l.sh("git config remote.origin.mirror " + randomValue)
	if r = l.get(l.push("git push origin main 2>&1")); r.err != nil || !strings.Contains(r.text, "fatal: ") || strings.Contains(r.text, randomValue) {
		t.Errorf("%+v", r)
	}
	l.sh("git config --unset remote.origin.mirror")

	// The names of a branch and of an address that nobody has approved.
	hides := func(r reply, want string) {
		t.Helper()
		if text := fmt.Sprint(r.text, r.err); !strings.Contains(text, want) || !strings.Contains(text, "[HIDDEN") || strings.Contains(text, randomValue) {
			t.Errorf("want %q, got %s", want, text)
		}
	}
	l.sh("git symbolic-ref HEAD refs/heads/" + randomValue)
	hides(l.get(l.push("git push origin HEAD")), "does not match any")
	l.sh("git symbolic-ref HEAD refs/heads/main && git config --add remote.origin.pushurl https://a.example/x && git remote rename origin " + randomValue + " && git config --add remote." + randomValue + ".pushurl https://b.example/x && git config branch.main.remote " + randomValue + " && git config push.default current")
	hides(l.get(l.push("git push")), "more than one address")
	l.sh("git remote add other https://example.com/" + randomValue + "/y.git")
	l.rt.HoldMs = 2500
	call := l.push("git push other main")
	if _, reason := l.asked(""); !strings.Contains(reason, randomValue) {
		t.Error("the owner must read the real address: " + reason)
	}
	hides(l.get(call), "has not decided yet about the push to example.com/")
	l.rt.SetPhonePage(false)
	hides(l.get(l.push("git push other main")), "only the owner can allow the push to example.com/")
}

func TestAnExportThatFailsEndsTheImport(t *testing.T) {
	l := newPushLab(t)
	l.allow()
	l.commit("two")
	l.sh(`f=.git/objects/$(git rev-parse HEAD:two | sed 's|..|&/|'); chmod 600 $f; rm $f`)
	r := l.get(l.push("git push origin main"))
	if r.err == nil || errors.Is(r.err, context.Canceled) || !strings.Contains(r.err.Error(), "fatal: ") {
		t.Errorf("%+v", r)
	}
	if len(l.to.packs) != 0 || len(l.to.orders()) != 0 {
		t.Error("a part of the commits was taken")
	}
}
