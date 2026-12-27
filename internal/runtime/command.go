package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/census"
	"gemfingers/internal/guard"
	"gemfingers/internal/toolerr"
)

const (
	maxDoneTasks = 20
	maxRunning   = 16 // More at the same time only slow each other down.
	// detachGrace is how long the output may stay open after the shell ended
	// before we say that a program it started still uses it.
	detachGrace = 500 * time.Millisecond
	// tailChars is how much output of a running command a reply shows.
	tailChars = 1000
	// pauseTime without output means that a command with NeedsInput has probably
	// asked something.
	pauseTime = time.Second
	// replyMs is how long send_input waits for output, because many answers cause
	// none.
	replyMs = 3000
	// inputWait is how long send_input waits for a program that does not read.
	inputWait = 5 * time.Second
)

// Task is one run_command process, or the programs that one left running.
type Task struct {
	ID      string
	Command string
	seq     int
	rt      *Runtime
	client  *client
	session string   // the session that started it, for the change hooks
	box     *sandbox // what it may reach; nil without a sandbox
	asks    bool     // it was started with NeedsInput

	detached chan struct{} // closed when the shell ended but its output is still in use
	canceled chan struct{} // closed when kill is done
	done     chan struct{} // closed when result is final

	mu         sync.Mutex
	Status     string
	ExitCode   int
	background bool
	leftover   bool
	output     outputLog
	full       *outLog // the whole output; nil for a leftover
	result     string  // set once, at the end
	keep       bool    // the result names this task, because it shows only a part of the output
	check      *Check  // it runs tests
	report     *os.File
	late       bool   // the time limit of the check stopped it
	own        string // the result that the check made
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	family     *family
	started    time.Time
	shown      int           // how much output Gemini has seen
	printed    time.Time     // when the last output came; only for a task that asks
	more       chan struct{} // closed at the next output, if somebody waits for it
	silent     bool          // its output has ended, and only the result is missing
	answered   int           // how much output there was at the last input
	secret     bool          // its last question was for a password or the like
}

func (t *Task) finished() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func (t *Task) state() (status, command string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status, t.Command
}

// wasStopped reports whether somebody has stopped the task, and not its time limit.
func (t *Task) wasStopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status == "CANCELED" && !t.late
}

// outputTail returns the last output after byte from, and marks it as shown. If
// the task has ended, it returns the result: finish drops the output, so byte
// from is gone. One lock covers both, because a task can end at any moment.
func (t *Task) outputTail(from int) (text string, ended bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.result != "" {
		return t.result, true
	}
	if t.leftover {
		return t.Command + ". Its output is not captured here.", false
	}
	t.shown = t.output.total
	return t.tail(tailChars, from), false
}

// progress is what a reply shows of a task: the output after byte from, hints,
// and how to answer, or the result if the task has ended.
func (t *Task) progress(from int) (text string, ended bool) {
	t.rt.values().Refresh() // It can have made a secret file, and no hook runs before it ends.
	text, ended = t.outputTail(from)
	if ended {
		<-t.done // Then its notice exists, and the caller can drop it.
		return text, true
	}
	next := ""
	if t.asks {
		if text == "" {
			text = "It has printed nothing new."
		}
		next = fmt.Sprintf("To answer, call manage_task with Action \"send_input\" and TaskId \"%s\", and end the Input with a line break. If it still works, use Action \"status\".", t.ID)
	}
	parts := []string{text, t.hints(outcome{}), next}
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n"), false
}

// RunCommand starts a shell command in the workspace.
func RunCommand(rt *Runtime, session *Session, command string, daemon bool, waitMs int, confirm bool) (string, error) {
	return RunCommandContext(context.Background(), rt, session, command, daemon, waitMs, confirm)
}

// CommandOptions says how to run a command.
type CommandOptions struct {
	Daemon     bool // The command stays running, such as a dev server.
	NeedsInput bool // The command asks questions that send_input will answer.
	WaitMs     int
	Confirm    bool
	Check      *Check // The command runs tests.
}

// RunCommandContext is RunCommand with a context.
func RunCommandContext(ctx context.Context, rt *Runtime, session *Session, command string, daemon bool, waitMs int, confirm bool) (string, error) {
	return RunCommandWith(ctx, rt, session, command, CommandOptions{Daemon: daemon, WaitMs: waitMs, Confirm: confirm})
}

// RunCommandWith starts a shell command in the workspace and stops waiting if ctx is canceled.
// When ctx is canceled while waiting, the running process stays tracked as a background task so it
// can still be listed or killed via manage_task, /web, or KillAll.
func RunCommandWith(ctx context.Context, rt *Runtime, session *Session, command string, opt CommandOptions) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(command) == "" {
		return "", toolerr.New("CommandLine is required")
	}
	if err := checkCommand(command); err != nil {
		return "", err
	}
	if err := rt.workspaceProblem(); err != nil {
		return "", err
	}
	workspace, err := ensureWorkspace(rt.Workspace)
	if err != nil {
		return "", err
	}
	tool, shown, reason := "run_command", command, "run_command: "+clip(rt.ForLog(oneLine(command)), 200)
	if opt.Check != nil {
		tool, shown = "check", "check: "+opt.Check.Label
		reason = shown
	}
	if text, done, err := rt.serverPush(ctx, session, command, opt); done {
		return text, err
	}
	asked := rt.Effective()
	var approval Approval
	var later question
	if asked != Look { // In look, the sandbox keeps the command from everything that needs a question.
		if approval, later, err = approveOrLater(ctx, rt, session, command, opt.Confirm); err != nil {
			return "", err
		}
	}
	started := false
	defer func() {
		if !started {
			rt.giveBack(ctx, approval, tool)
		}
	}()
	text := command
	if asked == Look { // Then it changes nothing.
		text = ""
	}
	if err := rt.beforeCommand(session.ID, reason, text); err != nil && asked != Look { // Look needs no checkpoint.
		return "", err
	}
	if approval.ID == "" { // The checkpoint knows what it holds only now.
		if approval, err = approveLater(ctx, rt, session, command, later); err != nil {
			return "", err
		}
	}
	clamped := opt.WaitMs
	if clamped < 500 {
		clamped = 500
	}
	if clamped > 10_000 {
		clamped = 10_000
	}
	hold := clamped
	if !opt.Daemon && opt.WaitMs > 500 && rt.HoldMs > hold {
		hold = rt.HoldMs
	}
	client, step, known, err := rt.nextTask(session)
	if err != nil {
		return "", err
	}
	defer known()
	// From here on, a step down of the level waits until the command is in the list
	// of those that it stops. The lower level of the two moments counts.
	may, begun, err := rt.beginChange(tool)
	if err != nil {
		return "", err
	}
	defer begun()
	may.level = min(may.level, asked)
	if may.level == Look && !rt.SandboxActive() {
		return "", rt.MayUse(tool)
	}
	if err := cmp.Or(ctx.Err(), rt.Gone(ctx)); err != nil { // The client has gone, for example during a wait for the owner.
		return "", err
	}
	if may.level != Look && rt.fell(approval) { // During the checkpoint. In look, the command needs no approval.
		_, where := rt.WebApproval()
		if approval, err = askOwner(ctx, rt, session, command, approval.Reason, where); err != nil {
			return "", err
		}
	}
	taskID := fmt.Sprintf("%s/task-%d", session.ID, step)
	cmd := shellCommand(command)
	mark := secret(9)
	if opt.Check != nil {
		cmd = checkShell(command)
	}
	var box *sandbox
	var sandboxEnv map[string]string
	var run, taskName census.Name
	if rt.SandboxActive() {
		if cmd, box, err = rt.sandboxCommand(cmd, workspace, mark, may); err != nil {
			return "", toolerr.Newf("run_command sandbox failed: %s", err.Error())
		}
		sandboxEnv = box.env
		if censusWorks() {
			run, taskName = census.For(runService(box.dirs.root)), census.For(taskService(mark))
		}
	}
	cmd.Dir = workspace
	cmd.Env = commandEnv(workspace, rt.Policy(), sandboxEnv)
	setSysProcAttr(cmd)
	cmd.Env = append(cmd.Env, markerEnv+"="+mark)
	if opt.Check != nil {
		cmd.Env = append(cmd.Env, freshGo(cmd.Env))
	}
	// Without input a program gets "end of file" at once. With an open pipe that
	// nobody writes to, a program that reads its input, such as cat or rg without
	// a path, waits until the time limit. A daemon keeps the pipe, because some
	// watch tools stop when their input ends.
	var stdin io.WriteCloser
	if opt.Daemon || opt.NeedsInput {
		if stdin, err = cmd.StdinPipe(); err != nil {
			return "", toolerr.Newf("run_command failed: %s", err.Error())
		}
	}
	closeInput := func() {
		if stdin != nil {
			_ = stdin.Close()
		}
	}
	// Our own pipe, not a writer in cmd: cmd.Wait would then hide that the shell
	// has ended while a program in the background still holds the output.
	output, childEnd, err := os.Pipe()
	if err != nil {
		closeInput()
		return "", toolerr.Newf("run_command failed: %s", err.Error())
	}
	cmd.Stdout = childEnd
	cmd.Stderr = childEnd
	startTime := time.Now()
	report, err := opt.Check.start(cmd, taskID)
	_ = childEnd.Close()
	if err != nil {
		closeInput()
		_ = output.Close()
		return "", err
	}
	started = true
	task := &Task{
		ID:       taskID,
		Command:  shown,
		seq:      step,
		rt:       rt,
		client:   client,
		session:  session.ID,
		box:      box,
		asks:     opt.NeedsInput,
		Status:   "RUNNING",
		detached: make(chan struct{}),
		canceled: make(chan struct{}),
		done:     make(chan struct{}),
		cmd:      cmd,
		stdin:    stdin,
		family:   &family{mark: mark, group: cmd.Process.Pid, rights: may, task: taskName},
		started:  startTime,
		full:     rt.outputs.open(),
		check:    opt.Check,
		report:   report,
	}
	task.full.keep = opt.Check != nil
	rt.noteRun(ctx, task, approval.ID != "")
	rt.ownCommand(cmd.Process.Pid)
	rt.procs.add(task.family, run)
	rt.remember(task)
	go task.wait(output)
	if err := rt.Gone(ctx); err != nil { // Just now, and EndClient did not find the task in the list.
		task.kill()
		task.full.drop()
		return "", err
	}
	if may.beyond(rt.rights()) { // A step down waits only for some time, and it can be over.
		rt.stopBeyond()
	}
	begun()
	known()
	waitErr := task.waitPause(ctx, callOf(ctx).leftOf(hold), task.detached, 0)
	task.mu.Lock()
	result, keep := task.result, task.keep
	task.background = result == ""
	task.mu.Unlock()
	if result != "" {
		if !keep {
			rt.forget(task)
		}
		return result, nil
	}
	if waitErr != nil {
		return "", waitErr
	}
	intro := "Tool is running as a background task with task id: " + task.ID
	select {
	case <-task.detached:
		intro = "The command itself has ended, but a program that it started is still running as a background task with task id: " + task.ID
	default:
	}
	text, ended := task.progress(0)
	if ended { // Just now.
		return text, nil
	}
	text = intro + "\nLog output:\n" + text
	if !task.asks {
		text += fmt.Sprintf("\nCall manage_task with Action \"status\" and TaskId \"%s\" to wait for it.", task.ID)
	}
	return text, nil
}

// NoTasks is the answer to the action "list" without any task.
const NoTasks = "No tasks"

// ManageTask lists, waits on, writes to, or kills a background command.
func ManageTask(rt *Runtime, session *Session, action, taskID string, data *string) (string, error) {
	return ManageTaskContext(context.Background(), rt, session, action, taskID, data)
}

// ManageTaskContext lists, waits on, writes to, or kills a background command, respecting ctx cancellation while waiting.
func ManageTaskContext(ctx context.Context, rt *Runtime, session *Session, action, taskID string, data *string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if action == "list" {
		var rows []string
		for _, task := range rt.clientTasks(session) {
			status, command := task.state()
			rows = append(rows, fmt.Sprintf("%s %s %s", task.ID, status, rt.brief(command)))
		}
		if len(rows) == 0 {
			return NoTasks, nil
		}
		return strings.Join(rows, "\n"), nil
	}
	task, err := rt.taskFor(session, taskID)
	if err != nil {
		return "", err
	}
	// Numbers start again with the server, so an old "task-3" can be a new
	// command now. Reading the wrong one is harmless, stopping it is not.
	if taskID != task.ID && (action == "kill" || action == "send_input") {
		_, command := task.state()
		return "", toolerr.Newf("%s is not a full task id. If you mean %s (%s), send that id.", taskID, task.ID, rt.brief(command))
	}
	switch action {
	case "kill":
		killed, left := task.kill()
		if !killed && !task.finished() {
			return task.ID + " is already being stopped", nil
		}
		if !killed {
			return task.ID + " had already ended", nil
		}
		rt.noteKill(ctx, session.ID)
		_ = task.waitDone(ctx, 2000, nil)
		if left != "" {
			return "", toolerr.Newf("could not stop all of %s. Still running: %s. Tell the owner.", task.ID, left)
		}
		return "Killed " + task.ID, nil
	case "send_input":
		if data == nil {
			return "", toolerr.New("Input is required for send_input")
		}
		if err := checkInput(*data); err != nil {
			return "", err
		}
		task.mu.Lock()
		running := task.Status == "RUNNING"
		stdin, box := task.stdin, task.box
		task.mu.Unlock()
		if !running {
			return "", toolerr.Newf("%s has ended, so it cannot take input. Call manage_task with Action \"status\" for its result.", task.ID)
		}
		if stdin == nil {
			return "", toolerr.Newf("%s was started without input. Kill it and call run_command again with NeedsInput true.", task.ID)
		}
		// Input for a shell is a command too. This check sees one input at a time,
		// so the sandbox and the checkpoint carry most of the weight.
		var approval Approval
		ask := func() (err error) {
			if err = rt.Gone(ctx); err != nil { // A script can still send this.
				return err
			}
			var needs *ownerNeeded
			if approval, err = approveCommand(rt, session, *data, false); errors.As(err, &needs) {
				return needs.refused // The program can end or ask something else, so this never waits for him.
			}
			return err
		}
		if required, _ := rt.WebApproval(); required && (box == nil || !box.look) {
			if err := ask(); err != nil {
				return "", err
			}
		}
		begun := false
		defer func() {
			if !begun {
				rt.giveBack(ctx, approval, "manage_task")
			}
		}()
		logged := rt.InputForLog(session, task.ID, *data)
		if err := rt.beforeCommand(session.ID, "send_input: "+clip(rt.ForLog(oneLine(logged)), 200), *data); err != nil {
			return "", err
		}
		task.mu.Lock()
		task.noteQuestionLocked() // It may have come while the checkpoint was saved.
		before, shown := task.output.total, task.shown
		task.answered = before
		task.mu.Unlock()
		if err := task.mayRead(); err != nil {
			return "", err
		}
		if err := cmp.Or(ctx.Err(), rt.Gone(ctx)); err != nil { // During the checkpoint. The same call can come again.
			return "", err
		}
		if rt.fell(approval) { // As for a command.
			if err := rt.MayUse("manage_task"); err != nil {
				return "", err
			}
			if err := ask(); err != nil {
				return "", err
			}
		}
		begun = true // An error can come after a part of the input.
		if err := task.writeInput(stdin, *data); err != nil {
			return "", err
		}
		rt.Changed(ctx, session.ID) // The program can do anything with it.
		sent := "Sent input to " + task.ID
		if !task.asks {
			return sent, nil
		}
		// The next question comes with this reply, so that Gemini saves a call. The
		// input is in, so an end of ctx is no error here.
		_ = task.waitPause(ctx, min(replyMs, rt.HoldMs), nil, before)
		text, _ := task.progress(shown)
		return sent + "\n" + text, nil
	case "status":
		task.mu.Lock()
		shown := task.shown
		task.mu.Unlock()
		if err := task.waitPause(ctx, rt.HoldMs, nil, shown); err != nil {
			return "", err
		}
		text, ended := task.progress(0)
		if !ended {
			text = task.ID + " is still running\n" + text
		}
		return text, nil
	default:
		return "", toolerr.Newf("unknown Action %s. Use list, status, output, send_input, or kill.", action)
	}
}

// writeInput gives text to the program. The pipe is full when the program does
// not read, so the write has a time limit and can end after a part of text.
func (t *Task) writeInput(stdin io.Writer, text string) error {
	if pipe, ok := stdin.(*os.File); ok {
		_ = pipe.SetWriteDeadline(time.Now().Add(inputWait)) // Windows cannot do this for a pipe.
	}
	sent, err := io.WriteString(stdin, text)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return toolerr.Newf("%s took only %d of %d bytes, because it does not read its input now. Look at it with manage_task Action \"status\". Send the rest when it reads again, or stop it with Action \"kill\".", t.ID, sent, len(text))
	}
	if err != nil {
		return toolerr.Newf("%s has closed its input. Call manage_task with Action \"status\" for its output.", t.ID)
	}
	return nil
}

var secretWords = regexp.MustCompile(`(?i)pass(word|phrase|code|wd)|secret|token|credential|(^|[^a-z])(pin|otp|code|key)([^a-z]|$)`)

// asksSecret reports whether output ends with a question for a password or
// something like it. A line that only mentions one is not enough: the next input
// can be a command for a shell, and the log of commands has to be complete.
func asksSecret(output []byte) bool {
	text := strings.TrimSpace(string(output))
	above, last := "", text
	if cut := strings.LastIndexByte(text, '\n'); cut >= 0 {
		above, last = strings.TrimSpace(text[:cut]), text[cut+1:]
	}
	switch {
	case last == "" || strings.ContainsAny(last[len(last)-1:], "$%#"): // the prompt of a shell
		return false
	case last == ">" || last == ":": // The question is in the line above.
		return secretWords.MatchString(above[strings.LastIndexByte(above, '\n')+1:])
	case output[len(output)-1] == '\n' && !strings.ContainsAny(last[len(last)-1:], ":?>"):
		return false
	}
	return secretWords.MatchString(last)
}

// wantsSecret looks at the output after the last input. Without new output the
// last question is still open.
func (t *Task) wantsSecret() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.noteQuestionLocked()
	return t.secret
}

func (t *Task) noteQuestionLocked() {
	if fresh := t.output.total - t.answered; fresh > 0 {
		t.secret = asksSecret(t.output.last(min(fresh, 500)))
	}
}

// InputForLog is what logs may keep of an input: only its length when the task
// has asked for a secret. Call it before the input is sent, because the task
// prints more after that. For an unknown task, every task of the client counts.
func (rt *Runtime) InputForLog(session *Session, taskID, input string) string {
	tasks := rt.clientTasks(session)
	if task := rt.findTask(session, taskID); task != nil {
		tasks = []*Task{task}
	}
	if !slices.ContainsFunc(tasks, (*Task).wantsSecret) {
		return input
	}
	return fmt.Sprintf("[%d bytes, not stored because the task asked for a secret]", len(input))
}

// KillAll stops every command this runtime started and everything those
// commands left running, and invokes registered close hooks. It is final: no
// command can start after it, and one that is just starting is stopped too.
func (rt *Runtime) KillAll() int {
	rt.mu.Lock()
	rt.stopping = true
	rt.wakeLocked()
	closers := make([]func(), len(rt.closers))
	copy(closers, rt.closers)
	rt.mu.Unlock()
	rt.starting.Wait()
	var killed []*Task
	for _, task := range rt.allTasks() {
		if task.cancel() {
			killed = append(killed, task)
		}
	}
	rt.procs.kill()
	// Before the hooks: the last look at the project must be after the last program.
	left := rt.endRun()
	for _, task := range killed {
		close(task.canceled)
	}
	// The hooks after a command get a moment to run before the server exits.
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	for _, task := range killed {
		_ = task.waitDone(ctx, 2000, nil)
	}
	for _, fn := range slices.Backward(closers) { // Like defer: the watch of the project came first, and looks last.
		fn()
	}
	rt.procs.close()
	if left != nil {
		// The folder of this run stays, because its name is needed to find them. The
		// lock on it ends with this process, so the next start tries again.
		fmt.Fprintf(os.Stderr, "WARNING: programs of Gemini still run after the stop, and they can change your project: %v. The next start of the server tries again.\n", left)
		return len(killed)
	}
	rt.closeSandbox()
	return len(killed)
}

// enter is the gate for every program that starts in the sandbox. KillAll waits
// until each caller has left, and nobody enters after that, so no program can
// start that the stop of the server does not find. The caller leaves when the
// program is in the list of tasks, or has ended. Leaving twice is harmless.
func (rt *Runtime) enter() (leave func(), err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.enterLocked()
}

func (rt *Runtime) enterLocked() (leave func(), err error) {
	if rt.stopping {
		return nil, errStopping()
	}
	rt.starting.Add(1)
	return sync.OnceFunc(rt.starting.Done), nil
}

func errStopping() error {
	return toolerr.New("The server is stopping. Ask the owner to start it again.")
}

// nextTask returns the client of session and the number of its next task. The
// caller must leave when the task is known or did not start.
func (rt *Runtime) nextTask(session *Session) (c *client, number int, leave func(), err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if leave, err = rt.enterLocked(); err != nil {
		return nil, 0, nil, err
	}
	c = rt.clientLocked(session.ClaimOwner())
	if running := c.running(); len(running) >= maxRunning {
		leave()
		return nil, 0, nil, toolerr.Newf("%d commands are still running, and that is the maximum. Wait for one with manage_task Action \"status\", or stop one with Action \"kill\". They are: %s", len(running), strings.Join(running, ", "))
	}
	c.lastTask++
	c.did.commands++
	return c, c.lastTask, leave, nil
}

func (rt *Runtime) remember(task *Task) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	task.client.tasks[task.ID] = task
	task.client.pruneDone()
}

func (rt *Runtime) forget(task *Task) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	delete(task.client.tasks, task.ID)
	task.full.drop()
}

// running lists the ids of the commands that have not ended.
func (c *client) running() []string {
	var ids []string
	for _, task := range c.sorted() {
		if !task.finished() {
			ids = append(ids, task.ID)
		}
	}
	return ids
}

// pruneDone keeps the newest finished tasks. Each one holds its result text of
// about 10 KB, and its output until other commands need the memory.
func (c *client) pruneDone() {
	finished := slices.DeleteFunc(c.sorted(), func(t *Task) bool { return !t.finished() })
	for _, task := range finished[:max(0, len(finished)-maxDoneTasks)] {
		delete(c.tasks, task.ID)
		task.full.drop()
	}
}

// sorted returns the tasks in the order in which they started.
func (c *client) sorted() []*Task {
	return slices.SortedFunc(maps.Values(c.tasks), func(a, b *Task) int { return a.seq - b.seq })
}

// find returns the task with this full id, or for a bare "task-3" the task with
// this number. A full id never falls back to its number: it would name a
// different task after a restart of the server.
func (c *client) find(taskID string) *Task {
	if task := c.tasks[taskID]; task != nil {
		return task
	}
	for _, task := range c.tasks {
		if taskID == fmt.Sprintf("task-%d", task.seq) {
			return task
		}
	}
	return nil
}

// taskFor is findTask with the error for Gemini.
func (rt *Runtime) taskFor(session *Session, taskID string) (*Task, error) {
	if taskID == "" {
		return nil, toolerr.New("TaskId is required for this action")
	}
	task := rt.findTask(session, taskID)
	if task == nil {
		return nil, toolerr.Newf("task %s was not found. It may have ended, or the server was started again. Call manage_task with Action \"list\" to see the tasks that exist.", taskID)
	}
	return task, nil
}

func (rt *Runtime) findTask(session *Session, taskID string) *Task {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.clientLocked(session.ClaimOwner()).find(taskID)
}

func (rt *Runtime) clientTasks(session *Session) []*Task {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.clientLocked(session.ClaimOwner()).sorted()
}

func (rt *Runtime) allTasks() []*Task {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var out []*Task
	for _, owner := range slices.Sorted(maps.Keys(rt.clients)) {
		out = append(out, rt.clients[owner].sorted()...)
	}
	return out
}

func (t *Task) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.output.write(p)
	t.full.write(p)
	if t.asks {
		t.printed = time.Now()
		if t.more != nil {
			close(t.more)
			t.more = nil
		}
	}
	return len(p), nil
}

// wait follows a command until it has ended and nobody uses its output.
func (t *Task) wait(output *os.File) {
	if t.check != nil {
		t.waitCheck(output)
		return
	}
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(t, output)
		close(copied)
	}()
	err := t.cmd.Wait()
	code := exitCode(err)
	select {
	case <-copied:
	case <-t.canceled:
	case <-time.After(detachGrace):
		close(t.detached)
		select {
		case <-copied:
		case <-t.canceled:
		}
	}
	// After a kill, a program that could not be found may keep the pipe open.
	select {
	case <-copied:
	case <-time.After(time.Second):
	}
	_ = output.Close()
	<-copied
	t.mu.Lock()
	t.silent = true
	canceled := t.Status == "CANCELED"
	t.mu.Unlock()

	advice := t.hints(outcome{ended: true, failed: code != 0 && !canceled})
	note := joinNotes(advice, t.rt.AfterCommand(t.session, t.Command))
	left, gone, err := t.rt.procs.leftBehind(t.family)
	switch {
	case len(left) > 0 || err == nil && !gone:
		note = joinNotes(note, t.rt.adopt(t, left))
	case err != nil:
		note = joinNotes(note, "Could not check whether this command left programs running: "+err.Error())
		go t.rt.procs.release(t.family)
	default:
		t.rt.procs.remove(t.family)
	}
	t.finish(code, note)
}

// adopt gives the programs that a finished command left running their own entry
// in the task list, and returns the text that says so.
func (rt *Runtime) adopt(from *Task, left []proc) string {
	names := rt.describe(left)
	rt.mu.Lock()
	c := from.client
	c.lastTask++
	task := &Task{
		ID:         fmt.Sprintf("%s/task-%d", from.session, c.lastTask),
		Command:    fmt.Sprintf("left running by task-%d: %s", from.seq, names),
		seq:        c.lastTask,
		rt:         rt,
		client:     c,
		session:    from.session,
		canceled:   make(chan struct{}),
		done:       make(chan struct{}),
		Status:     "RUNNING",
		background: true,
		leftover:   true,
		family:     from.family,
	}
	c.tasks[task.ID] = task
	rt.mu.Unlock()
	go func() {
		rt.procs.release(task.family)
		task.finish(0, rt.AfterCommand(task.session, task.Command))
	}()
	return fmt.Sprintf("This command left a program running as a background task with task id: %s\nProgram: %s. Its output is not captured here. Call manage_task with Action \"kill\" and this TaskId to stop it.", task.ID, names)
}

// finish stores the result, tells the client about a background task, and frees
// everything that only a running task needs.
func (t *Task) finish(code int, note string) {
	t.mu.Lock()
	if t.Status == "RUNNING" {
		t.Status = "DONE"
		t.ExitCode = code
	}
	body := ""
	if !t.leftover {
		body, t.keep = t.outputText()
		t.full.end()
	}
	if body == "" {
		body = "No output from the command."
	}
	head, news := "", ""
	switch {
	case t.Status == "CANCELED":
		head, news = "Command was canceled.", fmt.Sprintf("Task %s was canceled.", t.ID)
	case t.leftover:
		head, news = "The program has ended.", fmt.Sprintf("Task %s has ended (%s).", t.ID, clip(t.Command, 200))
	default:
		head, news = fmt.Sprintf("Command exited with code %d.", code), fmt.Sprintf("Task %s finished with code %d.", t.ID, code)
	}
	if t.leftover {
		body = ""
	}
	if t.own != "" {
		first, _, _ := strings.Cut(t.own, "\n")
		head, body, news = t.own, "", fmt.Sprintf("Task %s has ended. %s", t.ID, first)
		t.keep = true
	}
	t.result = joinNotes(head, body, note)
	t.noteQuestionLocked()
	t.output = outputLog{}
	t.Command = t.rt.brief(t.Command)
	t.cmd, t.stdin, t.family, t.box, t.check, t.report, t.own = nil, nil, nil, nil, nil, nil, ""
	background := t.background
	t.mu.Unlock()

	t.rt.mu.Lock()
	defer t.rt.mu.Unlock()
	if background {
		t.client.addNotice(t.ID, joinNotes(news, note))
	}
	close(t.done)
	t.client.pruneDone()
	t.rt.dropOrphanLocked(t.client.owner)
}

// cancel marks a running task as canceled. The caller stops its processes.
func (t *Task) cancel() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Status != "RUNNING" {
		return false
	}
	t.Status = "CANCELED"
	if !hasProcList {
		killProcess(t.cmd)
	}
	return true
}

// kill stops a running task and names the programs that would not stop.
func (t *Task) kill() (killed bool, left string) {
	t.mu.Lock()
	target := t.family
	t.mu.Unlock()
	if !t.cancel() {
		return false, ""
	}
	alive, gone := t.rt.procs.kill(target)
	close(t.canceled)
	if gone {
		return true, ""
	}
	return true, t.rt.describe(alive)
}

// waitDone waits until the task has ended, early is closed, or ms have passed.
// It returns an error only when ctx ended first.
func (t *Task) waitDone(ctx context.Context, ms int, early <-chan struct{}) error {
	return t.waitPause(ctx, ms, early, math.MaxInt)
}

// waitPause is waitDone, but for a command with NeedsInput it also ends when
// there was output after byte from and then a pause.
func (t *Task) waitPause(ctx context.Context, ms int, early <-chan struct{}, from int) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	for {
		paused, more, again := t.pausedAfter(from)
		if paused {
			return nil
		}
		select {
		case <-more:
		case <-again:
		case <-t.done:
			return nil
		case <-early:
			return nil
		case <-timer.C:
			return nil
		case <-ctx.Done():
			if t.finished() {
				return nil
			}
			return ctx.Err()
		}
	}
}

// pausedAfter reports whether there was output after byte from and then a pause.
// If not, one of the channels says when to look again. Both are nil when silence
// means nothing: the command asks no questions, or it has ended.
func (t *Task) pausedAfter(from int) (paused bool, more <-chan struct{}, again <-chan time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.asks || t.silent {
		return false, nil, nil
	}
	if t.output.total <= from {
		if t.more == nil {
			t.more = make(chan struct{})
		}
		return false, t.more, nil
	}
	rest := pauseTime - time.Since(t.printed)
	return rest <= 0, nil, time.After(rest)
}

// describe names processes for the model and the owner.
func (rt *Runtime) describe(list []proc) string {
	if len(list) == 0 {
		return "a program that starts itself again all the time"
	}
	var out []string
	for _, p := range list {
		out = append(out, fmt.Sprintf("pid %d (%s)", p.pid, clip(rt.values().Hide(oneLine(commandLine(p.pid))), 80)))
	}
	if len(out) > 3 {
		out = append(out[:3], fmt.Sprintf("and %d more", len(list)-3))
	}
	return strings.Join(out, ", ")
}

func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

func joinNotes(parts ...string) string {
	parts = slices.DeleteFunc(parts, func(s string) bool { return strings.TrimSpace(s) == "" })
	return strings.Join(parts, "\n\n")
}

// approveCommand decides whether a command may run. In remote mode only an
// approval from the web console counts, and confirm, which the model sets, does
// not matter. In local mode there is no console for the owner.
func approveCommand(rt *Runtime, session *Session, command string, confirm bool) (Approval, error) {
	if rt.Yolo() {
		return Approval{}, nil
	}
	required, where := rt.WebApproval()
	if !required {
		if rt.SandboxActive() {
			return Approval{}, nil
		}
		return Approval{}, guard.Refuse(command, confirm, rt.Workspace)
	}
	reason := guard.DestructiveReason(command, rt.Workspace, rt.SandboxHome())
	if reason == "" {
		reason = guard.JudgeInput(command, rt.Workspace, rt.SandboxHome())
	}
	return askOwner(context.Background(), rt, session, command, reason, where)
}

// RunningTask describes an in-flight background command shown on the web console.
type RunningTask struct {
	ID      string
	Command string
}

// RunningTasks lists active background commands, without secrets.
func (rt *Runtime) RunningTasks() []RunningTask {
	var out []RunningTask
	for _, task := range rt.allTasks() {
		if status, command := task.state(); status == "RUNNING" {
			out = append(out, RunningTask{ID: task.ID, Command: rt.ForLog(command)})
		}
	}
	return out
}

// KillByID stops a background command of any client. The audit page uses this.
func KillByID(rt *Runtime, id string) bool {
	for _, task := range rt.allTasks() {
		if task.ID == id {
			killed, _ := task.kill()
			return killed
		}
	}
	return false
}

// StopCommands stops every running command and every program that one of them
// left behind.
func (rt *Runtime) StopCommands() {
	for _, task := range rt.RunningTasks() {
		KillByID(rt, task.ID)
	}
	_ = rt.endRun() // The task list names what is left.
}

func ensureWorkspace(path string) (string, error) {
	info, err := os.Stat(path)
	if err == nil && !info.IsDir() {
		return "", toolerr.Newf("Workspace is not a directory: %s", path)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return "", toolerr.Newf("run_command failed: %s", err.Error())
	}
	return path, nil
}
