package runtime

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"gemfingers/internal/gitcmd"
	"gemfingers/internal/gitpush"
	"gemfingers/internal/guard"
	"gemfingers/internal/i18n"
	"gemfingers/internal/toolerr"
)

// Tests replace these.
var (
	localTime = 20 * time.Second // For one step of Git in the project.
	packTime  = 2 * time.Minute  // For the new commits to come out of it.
	askTime   = 3 * time.Minute  // From the turn of this push until all of it is looked at.
	sendTime  = time.Minute      // For the push itself.
)

// Pusher does the part of a push that is outside of the sandbox. See gitpush.Store.
type Pusher interface {
	Final(ctx context.Context, raw string, isPushURL bool) (gitpush.Address, error)
	Allows(a gitpush.Address) bool
	Allow(a gitpush.Address) error
	Begin(ctx context.Context, a gitpush.Address) (end func(), err error)
	Fetch(ctx context.Context, a gitpush.Address) (heads map[string]string, err error)
	Known(ctx context.Context, a gitpush.Address) ([]string, error)
	Has(ctx context.Context, a gitpush.Address, id string) bool
	Import(ctx context.Context, a gitpush.Address, id string, pack io.Reader) error
	Look(ctx context.Context, a gitpush.Address, branch, id string) (gitpush.News, error)
	Send(ctx context.Context, a gitpush.Address, o gitpush.Order) (gitpush.Result, error)
}

var _ Pusher = (*gitpush.Store)(nil)

// SetPusher lets the server do "git push" itself, with the login of the owner. Without
// it, a push is a command like any other: it asks, and it has no login.
func (rt *Runtime) SetPusher(p Pusher) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pusher = p
}

// pushes reports whether this server does a push itself: not without the approval of
// the owner (local mode, YOLO), and only with the sandbox of macOS.
func (rt *Runtime) pushes() bool {
	required, _ := rt.WebApproval()
	rt.mu.Lock()
	to := rt.pusher
	rt.mu.Unlock()
	return to != nil && required && !rt.Yolo() && rt.SandboxActive() && sandboxSharesLocalhost
}

// serverPush does a command that is a push. It is not done when the command is
// something else, when this server does not push itself, at the level look, and for a
// check. Then the command goes the usual way.
//
// The order: Git in the sandbox (confined) says what it would push and to where; Final;
// the approval for the address, before anything goes over the network; Begin and Fetch;
// Has or Import; Look; one question for what Look found, a force, or a delete; the
// rights and the approval once more; Send. After it, Git in the sandbox notes the new
// state in the project. A question is an error that ends all this, and after the
// answer it starts again from the beginning.
func (rt *Runtime) serverPush(ctx context.Context, session *Session, command string, opt CommandOptions) (text string, done bool, err error) {
	_, where := rt.WebApproval()
	rt.mu.Lock()
	to, before := rt.pusher, rt.rightsLocked()
	rt.mu.Unlock()
	if !rt.pushes() || opt.Check != nil || before.level == Look {
		return "", false, nil
	}
	want, ok := guard.ReadPush(command, rt.Root())
	if !ok {
		if reason, _ := guard.Judge(command, rt.Workspace, rt.SandboxHome()); guard.IsPush(reason) && !rt.Policy().AllowSSH {
			return "", true, toolerr.New("Nothing ran. Send git push alone, as a command of its own: then GemFingers pushes with the owner's login. " +
				"Possible: git push [-u] [REMOTE BRANCH], --force, --delete REMOTE BRANCH. No tags, other options or refspecs.")
		}
		return "", false, nil
	}
	if err := rt.MayUse("run_command"); err != nil {
		return "", true, err
	}
	if before.role != nil && len(before.role.Folders) > 0 {
		return "", true, toolerr.Newf("git push was refused: the role %q changes only some folders, and a push sends the whole project. Leave the role first.", before.role.Name)
	}
	if where == "" {
		where = "/web"
	}
	before.level = Build  // The end of Wide takes nothing from a push.
	rt.values().Refresh() // For what Git says.
	p := &onePush{rt: rt, to: to, session: session, command: command, where: where, before: before, want: want}
	text, err = p.run(ctx)
	if errors.Is(err, errUsualWay) {
		return "", false, nil
	}
	// The names of branches, remotes and addresses come from the project, and one of them
	// can be a secret value.
	if said, ok := err.(*toolerr.Error); ok {
		err = toolerr.New(p.hidden(said.Msg))
	}
	return p.hidden(text), true, err
}

var errUsualWay = errors.New("this push goes the usual way")

// onePush is one push that the server does itself.
type onePush struct {
	rt             *Runtime
	to             Pusher
	session        *Session
	command, where string
	before         rights
	want           guard.Push

	program            *gitcmd.Program
	repo               string // The folder with .git in it.
	remote, branch, id string
}

func (p *onePush) run(ctx context.Context) (text string, err error) {
	raw, isPushURL, text, err := p.target(ctx)
	if text != "" || err != nil {
		return text, err
	}
	a, err := p.to.Final(ctx, raw, isPushURL)
	if err != nil {
		if p.rt.Policy().AllowSSH && (isSSH(raw) || strings.Contains(err.Error(), "ssh")) { // Also after an insteadOf of the owner.
			return "", errUsualWay
		}
		return "", err
	}
	if !p.to.Allows(a) {
		approval, err := p.ask(ctx, a, i18n.T("push.address", map[string]any{"address": a.Name()}))
		if err != nil {
			return "", err
		}
		if err := p.to.Allow(a); err != nil {
			p.rt.giveBack(ctx, approval, "run_command")
			return "", err
		}
	}
	return p.transfer(ctx, a)
}

// target asks Git in the project what the command means: the remote, the branch, the
// commit, and the address as the project has it. With a text, Git itself does not push.
func (p *onePush) target(ctx context.Context) (raw string, isPushURL bool, text string, err error) {
	if text, err = p.findRepo(); text != "" || err != nil {
		return
	}
	if p.program, err = gitcmd.Find(p.rt.Workspace, p.repo); err != nil {
		return "", false, "", toolerr.New(err.Error())
	}

	// Git tries it. It stops where it would start the program for the network.
	words := []string{"push", "--recurse-submodules=no"}
	for word, on := range map[string]bool{"-u": p.want.Upstream, "--force": p.want.Force, "--delete": p.want.Delete} {
		if on {
			words = append(words, word)
		}
	}
	named := p.want.Branch
	if named == "" && namesHead(p.command, p.want.Remote) {
		named = "HEAD"
	}
	for _, name := range []string{p.want.Remote, named} {
		if name != "" {
			words = append(words, name)
		}
	}
	try, err := p.git(ctx, localTime, "", "", words...)
	if err != nil {
		return "", false, "", err
	}
	if try.code != 0 && !strings.Contains(try.problems, "cannot fork") {
		return "", false, says(try.code, p.said(try.problems)), nil
	}

	list, err := p.git(ctx, localTime, "", "", "config", "-z", "--list")
	if err != nil {
		return "", false, "", err
	}
	if list.code != 0 {
		return "", false, says(list.code, p.said(list.problems)), nil
	}
	set := settingsOf(list.out)
	if p.branch = p.want.Branch; p.branch == "" {
		head, err := p.git(ctx, localTime, "", "", "symbolic-ref", "--quiet", "HEAD")
		if err != nil {
			return "", false, "", err
		}
		var ok bool
		if p.branch, ok = strings.CutPrefix(strings.TrimSuffix(head.out, "\n"), "refs/heads/"); head.code != 0 || !ok {
			return "", false, says(128, "fatal: You are not currently on a branch."), nil
		}
	}
	if p.remote = p.want.Remote; p.remote == "" {
		p.remote = remoteOf(set, p.branch)
	}
	// Both can come from the settings, which a command can write. A long branch would hide
	// the commit that comes after it in the question.
	if again, ok := guard.ReadPush("git push "+p.remote+" "+p.branch, p.rt.Root()); !ok || again.Remote != p.remote || again.Branch != p.branch || max(len(p.remote), len(p.branch)) > 100 {
		return "", false, "", toolerr.New("Nothing was pushed: the server cannot push a remote or a branch with this name. Only letters, digits and . _ / - are possible, and at most 100 of them.")
	}
	own := last(set["push.default"])
	if named == "" && (len(set["remote."+p.remote+".push"]) > 0 || last(set["remote."+p.remote+".mirror"]) != "" || own != "" && own != "simple" && own != "current") {
		return "", false, "", toolerr.New("Nothing was pushed: the settings of this project can send it to another branch. Name the remote and the branch: git push REMOTE BRANCH")
	}

	if p.want.Branch != "" && !p.want.Delete && movesBranch(set, p.remote, p.branch) {
		return "", false, "", toolerr.Newf("Nothing was pushed: the settings of this project (remote.%s.push or push.default) send %s to another branch, and the server pushes a branch only under its own name. Ask the owner.", p.remote, p.branch)
	}

	url, err := p.git(ctx, localTime, "", "", "remote", "get-url", "--push", "--all", p.remote)
	if err != nil {
		return "", false, "", err
	}
	if url.code != 0 {
		return "", false, says(url.code, p.said(url.problems)), nil
	}
	raw = strings.TrimSuffix(url.out, "\n")
	if strings.Contains(raw, "\n") {
		return "", false, "", toolerr.Newf("Nothing was pushed: the remote %s has more than one address for a push, and the server pushes to one.", p.remote)
	}
	if !p.want.Delete { // A branch that only the address has can go too.
		commit, err := p.git(ctx, localTime, "", "", "rev-parse", "--verify", "--quiet", "refs/heads/"+p.branch+"^{commit}")
		if err != nil {
			return "", false, "", err
		}
		if p.id = strings.TrimSuffix(commit.out, "\n"); commit.code != 0 || !fullID.MatchString(p.id) {
			return "", false, says(1, "error: src refspec "+p.branch+" does not match any"), nil
		}
	}
	return raw, len(set["remote."+p.remote+".pushurl"]) > 0, "", nil
}

var fullID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// findRepo looks for .git as Git does, but not above the workspace, and only a real folder counts.
func (p *onePush) findRepo() (text string, err error) {
	root, dir := p.rt.Root(), p.want.Dir
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", toolerr.New("Nothing was pushed: the folder of the command does not exist.")
	}
	for ; SamePath(dir, root) || Within(dir, root); dir = filepath.Dir(dir) {
		switch info, err := os.Lstat(filepath.Join(dir, ".git")); {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return "", err
		case !info.IsDir():
			return "", toolerr.New("Nothing was pushed: .git is not a folder here. It leads to another place, and the server does not follow it.")
		default:
			p.repo = dir
			return "", nil
		}
	}
	return says(128, "fatal: not a git repository (or any of the parent directories): .git"), nil
}

// transfer does everything that needs the network. The address is approved.
func (p *onePush) transfer(ctx context.Context, a gitpush.Address) (string, error) {
	leave, err := p.rt.enter() // The stop of the server and a lower level wait until this has ended.
	if err != nil {
		return "", err
	}
	defer leave()
	_, end, err := p.rt.beginChange("run_command")
	if err != nil {
		return "", err
	}
	defer end()
	work, stop := p.rt.watched(ctx, p.before, askTime)
	defer stop()
	done, err := p.to.Begin(work, a)
	if err != nil {
		return "", endOf(work, err)
	}
	defer done()
	heads, err := p.to.Fetch(work, a)
	if err != nil {
		return "", endOf(work, err)
	}

	o := gitpush.Order{Branch: p.branch, ID: p.id}
	there := heads[p.branch]
	about := map[string]any{"address": a.Name(), "branch": p.branch, "old": there, "id": p.id}
	var reasons []string
	switch {
	case p.want.Delete:
		if there == "" { // As Git says it. Without an id, nothing goes to Send.
			return says(1, "error: unable to delete '"+p.branch+"': remote ref does not exist\nerror: failed to push some refs to '"+string(a)+"'"), nil
		}
		o.Was, reasons = there, []string{i18n.T("push.delete", about)}
	case there == p.id:
		o.Dry = true // Nothing is new.
	default:
		if err := p.bring(work, a, heads); err != nil {
			return "", err
		}
		news, err := p.to.Look(work, a, p.branch, p.id)
		if err != nil {
			return "", endOf(work, err)
		}
		if news.Behind > 0 && !p.want.Force {
			o.Dry = true // Git rejects it, and says so.
			break
		}
		if news.Behind > 0 {
			about["n"] = news.Behind
			o.Was, reasons = there, append(reasons, i18n.T("push.force", about))
		}
		if len(news.Found) > 0 {
			reasons = append(reasons, lookText(a, p.branch, p.id, news.Found))
		}
	}
	if o.Dry {
		result, err := p.to.Send(work, a, o)
		if err != nil {
			return "", endOf(work, err)
		}
		if result.Code == 0 && there != p.id { // Git would take it now, but nothing was sent.
			return "", toolerr.New("Nothing was pushed: the branch at the address has changed at this moment. Send git push again.")
		}
		return p.result(ctx, result), nil
	}

	var approval Approval
	if len(reasons) > 0 {
		if approval, err = p.ask(ctx, a, strings.Join(reasons, " ")); err != nil {
			return "", err
		}
	}
	// From here on, a client that goes away ends nothing.
	sending, stop := p.rt.watched(context.WithoutCancel(ctx), p.before, sendTime)
	defer stop()
	if err := p.mayStart(ctx, a, o); err != nil {
		p.rt.giveBack(ctx, approval, "run_command")
		return "", err
	}
	result, err := p.to.Send(sending, a, o)
	if cause := context.Cause(sending); err != nil && cause != nil {
		return "", toolerr.Newf("The push was stopped before Git said that it was done, so it may have arrived. %s", cause)
	}
	if err != nil {
		return "", err
	}
	return p.result(ctx, result), nil
}

// ask uses up the approval of the owner for this push and this reason, or asks for it.
// Only the reason ties the approval to one commit. So it has the full ids, because another
// commit could be made to fit a short one, and it hides neither them nor the address and
// the branch: a command chooses what is hidden, with a line in .env. Only he reads it.
func (p *onePush) ask(ctx context.Context, a gitpush.Address, reason string) (Approval, error) {
	if err := ctx.Err(); err != nil {
		return Approval{}, err
	}
	if approval, ok := p.rt.useApproval(ctx, p.session.ID, KindCommand, p.command, reason); ok {
		return approval, nil
	}
	if err := p.rt.denial(p.session.ID, KindCommand, p.command); err != nil {
		return Approval{}, err
	}
	item, err := p.rt.request(ctx, p.session.ID, KindCommand, p.command, reason)
	if err != nil {
		return Approval{}, err
	}
	name := p.hidden(a.Name()) // The owner reads the real one in the reason.
	return Approval{}, p.rt.needsOwner(item.ID, p.where, "command", "the push to "+name,
		"Nothing was pushed: only the owner can allow the push to "+name+".", "")
}

// mayStart looks once more, just before the push, and then notes that it runs.
func (p *onePush) mayStart(ctx context.Context, a gitpush.Address, o gitpush.Order) error {
	if err := cmp.Or(ctx.Err(), p.rt.Gone(ctx)); err != nil { // The client has gone. For a script, only Gone knows it.
		return err
	}
	if o.Branch == "" || !fullID.MatchString(o.ID) && !(p.want.Delete && o.ID == "" && o.Was != "") {
		return toolerr.New("Nothing was pushed: Git did not say which commit it is.")
	}
	if !p.to.Allows(a) {
		return toolerr.Newf("Nothing was pushed: the owner took back the approval for %s.", a.Name())
	}
	p.rt.mu.Lock()
	err := p.rt.pushEndLocked(p.before)
	if err == nil {
		key, _ := p.rt.scopeKeyLocked(p.session.ID)
		p.rt.clientLocked(key).did.commands++
	}
	p.rt.mu.Unlock()
	if err == nil {
		p.rt.noteRun(ctx, nil, true) // Also without a question: a double that comes after the end gets this result.
	}
	return err
}

// bring takes the commits that the address does not have out of the project. What the
// project says about the address does not count, because a command can write it. With
// a bitmap index, Git would leave out old contents that our repository does not have.
func (p *onePush) bring(ctx context.Context, a gitpush.Address, heads map[string]string) error {
	if p.to.Has(ctx, a, p.id) {
		return nil
	}
	ids := slices.Compact(slices.Sorted(maps.Values(heads)))
	both, err := p.present(ctx, ids)
	if err == nil && len(both) < len(ids) { // Somebody else has pushed. Older commits are in both, so not all of the project comes out.
		if ids, err = p.to.Known(ctx, a); err == nil {
			ids, err = p.present(ctx, ids)
			both = append(both, ids...)
		}
	}
	if err != nil {
		return endOf(ctx, err)
	}
	want := strings.Join(append([]string{p.id}, both...), "\n^") + "\n"
	from, to := io.Pipe()
	ended := make(chan error, 1)
	go func() {
		cmd := p.program.Reading(ctx, p.repo, filepath.Join(p.repo, ".git"), "-c", "pack.useBitmaps=false", "pack-objects", "--revs", "--stdout", "--no-sparse", "--delta-base-offset", "-q")
		cmd.Stdin = strings.NewReader(want)
		problems, late, err := p.rt.confined(ctx, cmd, to, packTime, "")
		var exit *exec.ExitError
		switch {
		case late, errors.Is(err, context.DeadlineExceeded): // late has no error of its own, and the pack is not complete.
			err = errTooLong
		case errors.As(err, &exit):
			err = toolerr.New("Nothing was pushed. " + p.said(string(problems)))
		}
		_ = to.CloseWithError(err)
		ended <- err
	}()
	err = p.to.Import(ctx, a, p.id, from)
	_ = from.CloseWithError(errTaken)
	if failed := <-ended; failed != nil && !errors.Is(failed, errTaken) {
		return endOf(ctx, failed) // This is why the import failed too.
	}
	return endOf(ctx, err)
}

// present returns those of the commits ids that the project has too.
func (p *onePush) present(ctx context.Context, ids []string) (both []string, err error) {
	if len(ids) == 0 {
		return nil, nil
	}
	here, err := p.git(ctx, localTime, "", strings.Join(ids, "\n")+"\n", "cat-file", "--batch-check")
	if err != nil {
		return nil, err
	}
	if here.code != 0 {
		return nil, toolerr.New("Nothing was pushed. " + p.said(here.problems))
	}
	asked := map[string]bool{}
	for _, id := range ids {
		asked[id] = true
	}
	for line := range strings.Lines(here.out) {
		if id, kind, _ := strings.Cut(line, " "); asked[id] && strings.HasPrefix(kind, "commit ") {
			both = append(both, id)
		}
	}
	return both, nil
}

var (
	errTaken   = errors.New("the import has ended")
	errTooLong = toolerr.New("Nothing was pushed: Git needed too long to read the project.")
)

// result is the answer for what Git said. After a good push, Git in the project notes
// what the address has now. The server has just seen it, so nothing else is asked.
func (p *onePush) result(ctx context.Context, r gitpush.Result) string {
	text := says(r.Code, r.Text)
	if r.Code != 0 || p.before.role.hasPlaces() {
		return text
	}
	ref := "refs/remotes/" + p.remote + "/" + p.branch
	steps := [][]string{{"update-ref", "--no-deref", ref, p.id}}
	if p.want.Delete {
		steps = [][]string{{"update-ref", "--no-deref", "-d", ref}}
	} else if p.want.Upstream {
		steps = append(steps, []string{"config", "--replace-all", "branch." + p.branch + ".remote", p.remote},
			[]string{"config", "--replace-all", "branch." + p.branch + ".merge", "refs/heads/" + p.branch})
	}
	for _, step := range steps {
		// Nothing but the time ends it: a Git that is killed leaves its lock file.
		done, err := p.git(context.WithoutCancel(ctx), 5*time.Second, filepath.Join(p.repo, ".git"), "", step...)
		if err == nil && done.code != 0 {
			err = errors.New(p.said(done.problems))
		}
		if err != nil {
			return joinNotes(text, "[GemFingers] The push is done, but the project could not note it: "+err.Error())
		}
	}
	return text
}

// watched returns a context that ends when a push must stop: at a lower level, a role
// that allows less, the stop of the server, or after limit. Its cause says why.
func (rt *Runtime) watched(ctx context.Context, before rights, limit time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	look, over := time.NewTicker(lookTime), time.NewTimer(limit)
	go func() {
		defer look.Stop()
		defer over.Stop()
		for {
			rt.mu.Lock()
			err := rt.pushEndLocked(before)
			news := rt.newsLocked()
			rt.mu.Unlock()
			if err != nil {
				cancel(err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-over.C:
				cancel(toolerr.Newf("The address of the push did not finish in %s.", limit))
				return
			case <-news:
			case <-look.C:
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// pushEndLocked is why a push that began with the rights before must not go on.
func (rt *Runtime) pushEndLocked(before rights) error {
	if rt.stopping {
		return errStopping()
	}
	return rt.lessLocked("run_command", before)
}

// endOf is why something ended with err: what ended ctx, or err itself.
func endOf(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); err != nil && cause != nil {
		return cause
	}
	return err
}

type gitAnswer struct {
	out, problems string
	code          int
}

// git runs Git in the project, in the sandbox that starts no other program. An end
// before its time is an error and never an empty answer: without an id, a push deletes.
func (p *onePush) git(ctx context.Context, limit time.Duration, writable, input string, args ...string) (gitAnswer, error) {
	cmd := p.program.Reading(ctx, p.repo, filepath.Join(p.repo, ".git"), args...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	out := &shortOutput{left: 8 << 20}
	problems, late, err := p.rt.confined(ctx, cmd, out, limit, writable)
	code := exitCode(err)
	switch {
	case ctx.Err() != nil:
		return gitAnswer{}, context.Cause(ctx)
	case late, errors.Is(err, context.DeadlineExceeded): // The second one before Git began.
		return gitAnswer{}, errTooLong
	case code < 0 && err != nil: // Git did not run, or did not come to its end.
		return gitAnswer{}, err
	}
	return gitAnswer{out.String(), string(problems), code}, nil
}

// shortOutput ends a program that writes too much.
type shortOutput struct {
	bytes.Buffer
	left int
}

func (s *shortOutput) Write(b []byte) (int, error) {
	if s.left -= len(b); s.left < 0 {
		return 0, toolerr.New("Nothing was pushed: the settings of this project are too large.")
	}
	return s.Buffer.Write(b)
}

// says is the answer in the form of a command that has run.
func says(code int, text string) string {
	return joinNotes(fmt.Sprintf("Command exited with code %d.", code), text)
}

func (p *onePush) hidden(text string) string { return p.rt.values().Hide(text) }

// said is what Git in the project says about its end, short. The lines before can come
// from Apple's launcher for git.
func (p *onePush) said(problems string) string {
	at := 0
	for line := range strings.Lines(problems) {
		if strings.HasPrefix(line, "fatal: ") || strings.HasPrefix(line, "error: ") {
			problems = problems[at:]
			break
		}
		at += len(line)
	}
	return clip(p.hidden(strings.TrimSpace(strings.ToValidUTF8(problems, "?"))), 600) // First hide, then cut.
}

// namesHead reports whether a push names HEAD as its branch. ReadPush gives no branch
// then, but without a name Git wants an upstream.
func namesHead(command, remote string) bool {
	var words []string
	for _, word := range strings.Fields(strings.TrimSuffix(strings.TrimSpace(command), "2>&1")) {
		if word = strings.Trim(word, `"'`); !strings.HasPrefix(word, "-") {
			words = append(words, word)
		}
	}
	n := len(words)
	return n > 2 && remote != "" && words[n-1] == "HEAD" && words[n-2] == remote
}

// settingsOf reads the output of "git config -z --list".
func settingsOf(text string) map[string][]string {
	set := map[string][]string{}
	for item := range strings.SplitSeq(text, "\x00") {
		key, value, _ := strings.Cut(item, "\n")
		set[key] = append(set[key], value)
	}
	return set
}

// movesBranch reports whether Git sends a branch to another one, although the push names
// it. This is so with a refspec in remote.*.push, and with push.default=upstream. Git does
// not do it for HEAD, nor for a delete.
func movesBranch(set map[string][]string, remote, branch string) bool {
	for _, spec := range set["remote."+remote+".push"] {
		if from, to, mapped := strings.Cut(strings.TrimPrefix(spec, "+"), ":"); mapped && from != to {
			return true
		}
	}
	own, to := last(set["push.default"]), last(set["branch."+branch+".merge"])
	return (own == "upstream" || own == "tracking") && to != "" && to != "refs/heads/"+branch
}

func last(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}

// remoteOf is the remote that Git takes for a push of branch without a name.
func remoteOf(set map[string][]string, branch string) string {
	for _, key := range []string{"branch." + branch + ".pushremote", "remote.pushdefault", "branch." + branch + ".remote"} {
		if name := last(set[key]); name != "" {
			return name
		}
	}
	only := map[string]bool{}
	for key := range set {
		if key, ok := strings.CutPrefix(key, "remote."); ok {
			if dot := strings.LastIndexByte(key, '.'); dot > 0 {
				only[key[:dot]] = true
			}
		}
	}
	if len(only) == 1 {
		for name := range only {
			return name
		}
	}
	return "origin"
}

// isSSH reports whether an address is one for ssh: ssh://... or host:path.
func isSSH(raw string) bool {
	if scheme, _, ok := strings.Cut(raw, "://"); ok {
		return strings.Contains(strings.ToLower(scheme), "ssh")
	}
	host, _, ok := strings.Cut(raw, ":")
	return ok && !strings.Contains(host, "/")
}

// worstFirst is the order in which the owner reads what Look found, and how many of each
// kind the question names. Each kind has places of its own and says how many more there
// are, so harmless things never push out another one without a word.
var worstFirst = []struct {
	what gitpush.What
	most int
	more string
}{
	{gitpush.TooMuch, 1, ""}, // There is only one.
	{gitpush.SecretValue, 3, "push.more_values"},
	{gitpush.SecretFile, 3, "push.more_files"},
	{gitpush.Workflow, 20, "push.more_workflows"}, // Each one runs with the secrets.
}

// lookText is the question about what Look found.
func lookText(a gitpush.Address, branch, id string, found []gitpush.Finding) string {
	var list []string
	for _, kind := range worstFirst {
		n := 0
		for _, f := range found {
			if f.What != kind.what {
				continue
			}
			if n++; n > kind.most {
				continue
			}
			key := "push." + string(f.What)
			if f.What == gitpush.SecretValue && f.File == "" {
				key = "push.secret_message"
			}
			// The name of the file comes last: it can hold the form of a placeholder.
			text := i18n.T(key, map[string]any{"commit": f.Commit})
			list = append(list, strings.Replace(text, "{file}", shownName(f.File), 1))
		}
		if n > kind.most && kind.more != "" {
			list = append(list, i18n.T(kind.more, map[string]any{"n": n - kind.most}))
		}
	}
	text := i18n.T("push.look", map[string]any{"address": a.Name(), "branch": branch, "id": id})
	return strings.Replace(text, "{list}", strings.Join(list, ". "), 1)
}

// shownName is the name of a file as the owner reads it: on one line, with nothing that
// he cannot see, and nothing that draws over other lines. Of a long one, the end matters most.
func shownName(name string) string {
	marks := 0
	runes := []rune(strings.Map(func(r rune) rune {
		if marks++; !unicode.Is(unicode.M, r) {
			marks = 0
		}
		if unseen(r) || r == '{' || r == '}' || marks > maxMarks || unicode.Is(unicode.Me, r) { // Me goes around other letters.
			return '?'
		}
		return r
	}, name))
	if len(runes) > 120 {
		return string(runes[:40]) + "…" + string(runes[len(runes)-79:])
	}
	return string(runes)
}
