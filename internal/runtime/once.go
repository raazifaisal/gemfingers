package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"gemfingers/internal/toolerr"
)

// What was measured with Gemini on the web: a call may take 44 seconds. Gemini
// sends the same call twice within half a second, in two sessions, and once it
// repeated a command 2 seconds after it had run. A call that was refused it does not
// send again by itself. Tests shorten these times.
var (
	runTime    = 5 * time.Second // What a command gets after a wait for the owner.
	saveTime   = 3 * time.Second // What the checkpoint before it gets, at least.
	doubleTime = 3 * time.Second // Between two calls that Gemini meant as one.
	soonTime   = time.Second     // So soon after the first call, Gemini has not seen its result. The next one is its double.
	lineTime   = 3 * time.Second // So soon after an answer, Gemini has written no line in the chat.
	keepTime   = 8 * time.Second // How long a decision answers the same call again.
	saidTime   = time.Minute     // The same for a denial, when Gemini still writes that it waits.
	lookTime   = time.Second     // Between two looks whether the owner still has a phone.

	answerTime = (MaxWebHoldMs + AfterHoldMs) * time.Millisecond // When Gemini on the web gets an answer in every case.
	fetchTime  = 5 * time.Minute                                 // How long the result waits then, for the same call to get it.
)

// MaxWebHoldMs is the longest HoldMs for Gemini on the web. A longer call than 44
// seconds was never seen to work, and the answer needs time too.
const MaxWebHoldMs = 43_000

// AfterHoldMs is what a call may need after HoldMs until its answer is complete.
const AfterHoldMs = 700

// leastMs is what a command gets when a slow checkpoint has used up the time of the
// call. Then it goes on in the background.
const leastMs = 500

const (
	joinedLine  = "[GemFingers] The same call came twice at the same time. It ran once, and this is its result."
	againLine   = "[GemFingers] Not run again: the owner approved one run, and that was %d s ago. This is its result."
	fetchedLine = "[GemFingers] The same call came before. It ran once, and this is its result."
)

// LateText is what Once returns when a call needs more time than Gemini gives it.
const LateText = "Not finished yet, and it goes on by itself. To get the result, send exactly the same call again."

// waits is the part of the Runtime that belongs to this file. rt.mu guards it.
type waits struct {
	calls     map[callKey][]*call
	denied    map[string]Approval // What the owner denied a short time ago.
	news      chan struct{}       // Closed at the next change that a waiting call must see.
	ending    bool                // The server stops, so nothing waits any more.
	saved     time.Duration       // What the last checkpoint took.
	ends      map[string]int      // How often the connection of a client has ended. An empty name: of all.
	falls     int                 // How often the owner or a role has allowed less than before.
	onRequest func()
	look      func() // Calls SetPhonePage with what is true now.
	says      bool   // Gemini writes in the chat that a request waits. See SayWaiting.
	app       bool
	said      map[string]said // What Gemini knows of a request, by its ID.
}

// steps counts what the sessions of one client did. Reading is not in it.
type steps struct {
	commands int // That it started.
	kills    int // Of programs that ran.
	changes  int // Of files, by its tools.
}

// Call names what a client sent. The same tool and text from the same connection
// are the same call. A short summary that Gemini adds is not in the text.
type Call struct {
	Tool, Text string
	Join       bool // Two at the same time are one. Not for a command that stays, or that reads input.
}

// changeTools are the tools whose call changes something. A script is one of them from
// its start, because it can change files later, also after its first answer. manage_task
// is here only for send_input: its other actions do not come to Once.
var changeTools = []string{"write_file", "edit_file", "manage_task", "execute"}

type callKey struct{ owner, tool, text string }

// call is a Call that runs, waits for the owner, or whose result can still belong to
// the same call. rt.mu guards what changes; after done, text and err stay.
type call struct {
	key      callKey
	began    time.Time
	deadline time.Time
	join     bool
	callers  int // Clients that still wait for the answer.
	cancel   context.CancelFunc
	ends     int       // Of its client, when the call began.
	saw      steps     // Of its client: when the call began, and later when it ended.
	changes  bool      // Its tool is one of changeTools.
	double   time.Time // When it changes something: the same call is its double as long as it runs, and until then.
	asked    bool      // The owner decides or has decided, and one decision is for one run.
	waitsFor string    // The ID of the request, while the call waits.
	approved string    // The ID of the request that he approved during the wait.
	ran      bool      // It did its work with his approval.
	task     *Task
	late     bool // A client got LateText, and nobody has the result yet.
	over     bool
	finished time.Time
	ended    time.Time // The same, or for a late one, when a client got its result.
	text     string
	err      error
	done     chan struct{}
}

// staleLocked reports that c has ended, and that its answer is for nobody any more.
func (c *call) staleLocked() bool {
	keep := keepTime
	switch {
	case c.late:
		keep = fetchTime
	case c.ran:
	case c.changes:
		return c.over && !wallClock().Before(c.double)
	default: // Without the owner. The next question of a program can need the same answer.
		keep = doubleTime
	}
	return c.over && wallClock().Sub(c.ended) >= keep
}

type (
	callInContext struct{}
	scriptOfCall  struct{}
)

func callOf(ctx context.Context) *call {
	c, _ := ctx.Value(callInContext{}).(*call)
	return c
}

// callFor is callOf, and also finds the call that started the script in ctx.
func callFor(ctx context.Context) *call {
	if c := callOf(ctx); c != nil {
		return c
	}
	c, _ := ctx.Value(scriptOfCall{}).(*call)
	return c
}

func (rt *Runtime) endsLocked(owner string) int { return rt.waits.ends[owner] + rt.waits.ends[""] }

// goneLocked reports whether the connection of c has ended for good since c began.
func (rt *Runtime) goneLocked(c *call) bool {
	return c != nil && c.ends != rt.endsLocked(c.key.owner)
}

// Gone returns an error when the connection of the call in ctx has ended for good.
// Then nothing starts and no file changes for it any more, also not from a script,
// whose ctx does not end.
func (rt *Runtime) Gone(ctx context.Context) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.goneLocked(callFor(ctx)) {
		return context.Canceled
	}
	return nil
}

// InScript returns the context for what a script does, when ctx is of the call that
// started it. The files that it changes make its own call no other one. It does not
// end with this call, and nothing in it waits for the owner.
func InScript(ctx context.Context) context.Context {
	return context.WithValue(context.Background(), scriptOfCall{}, callOf(ctx))
}

// Changed notes that a tool has changed files, or gave input to a program. After
// that, the same command can do something else, so it is a new call. The call that
// did it stays the same one for its double.
func (rt *Runtime) Changed(ctx context.Context, sessionID string) {
	rt.note(ctx, sessionID, func(did *steps) { did.changes++ })
}

// noteKill notes that a tool has stopped a program. After that, an approved command
// can do something else too. But it is no reason to run a double again, or a late call.
func (rt *Runtime) noteKill(ctx context.Context, sessionID string) {
	rt.note(ctx, sessionID, func(did *steps) { did.kills++ })
}

func (rt *Runtime) note(ctx context.Context, sessionID string, add func(*steps)) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	owner, _ := rt.scopeKeyLocked(sessionID)
	add(&rt.clientLocked(owner).did)
	c := callFor(ctx)
	if c == nil {
		return
	}
	add(&c.saw)
	// A call that came before Gemini had the late answer of another one is of the same
	// step. What it does makes that result not old.
	for key, list := range rt.waits.calls {
		for _, other := range list {
			if key.owner == owner && other != c && other.over && other.late && c.began.Before(other.began.Add(answerTime)) {
				add(&other.saw)
			}
		}
	}
}

func (rt *Runtime) stepsLocked(owner string) steps {
	if c := rt.clients[owner]; c != nil {
		return c.did
	}
	return steps{}
}

// Once runs one call of a client. When run needs the owner and he has a phone that
// can approve, the call waits here for his decision, and then run starts again from
// its beginning: all that it checks can be new by then. While a call waits, it holds
// nothing. When all clients that wait for the answer have gone, the context of run
// ends, and nothing starts any more.
func (rt *Runtime) Once(ctx context.Context, sessionID string, want Call, run func(context.Context) (string, error)) (string, error) {
	text, err := rt.once(ctx, sessionID, want, run)
	if note := (*waitingNote)(nil); errors.As(err, &note) {
		return note.text, nil
	}
	return text, err
}

func (rt *Runtime) once(ctx context.Context, sessionID string, want Call, run func(context.Context) (string, error)) (string, error) {
	began := time.Now()
	limit := time.NewTimer(answerTime)
	defer limit.Stop()
	for {
		rt.mu.Lock()
		owner, _ := rt.scopeKeyLocked(sessionID)
		key := callKey{owner, want.Tool, want.Text}
		same := rt.sameCallLocked(key, want.Join, nil)
		if same == nil {
			return rt.leadLocked(ctx, &call{key: key, began: began, join: want.Join, done: make(chan struct{})}, limit.C, run)
		}
		if text, ok, err := rt.followLocked(ctx, same, limit.C); ok {
			return text, err
		}
	}
}

// sameCallLocked finds the call whose answer also belongs to a new one: Gemini did not
// mean two. A change must not happen twice, so there only one thing counts: whether
// Gemini can have seen the result. For all others, when it did something else in between,
// it means a new run. A late result is also good after another command, but not after a
// file change that Gemini sent when it had the late answer. asks is a call that
// comes to the question for the owner. It does not follow one that is only late, because
// that one can come to the question too, and then each would wait for the other. A call
// of a connection that has ended is for nobody: the same client can connect again.
func (rt *Runtime) sameCallLocked(key callKey, join bool, asks *call) *call {
	now := rt.stepsLocked(key.owner)
	for _, c := range rt.waits.calls[key] {
		switch {
		case c == asks || c.staleLocked() || rt.goneLocked(c):
		case join && c.changes && (!c.over || wallClock().Before(c.double)),
			c.over && (c.saw == now || c.late && c.saw.changes == now.changes),
			!c.over && (c.asked || c.late && asks == nil),
			!c.over && join && c.join && c.saw.changes == now.changes && time.Since(c.began) < doubleTime:
			return c
		}
	}
	return nil
}

func (rt *Runtime) dropCallLocked(c *call) {
	list := slices.DeleteFunc(rt.waits.calls[c.key], func(other *call) bool { return other == c })
	if rt.waits.calls[c.key] = list; len(list) == 0 {
		delete(rt.waits.calls, c.key)
	}
}

// attachLocked counts one more client that waits for c, until its ctx ends.
func (rt *Runtime) attachLocked(ctx context.Context, c *call) (detach func() bool) {
	c.callers++
	return context.AfterFunc(ctx, func() {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if c.callers--; c.callers == 0 {
			c.cancel()
		}
	})
}

// followLocked unlocks rt.mu and gives the answer of c to one more client. It is
// not ok when c has no answer for it, and then the caller looks again. limit is the
// end of the time of this client; nil when somebody else looks at it.
func (rt *Runtime) followLocked(ctx context.Context, c *call, limit <-chan time.Time) (text string, ok bool, err error) {
	if c.over {
		rt.fetchedLocked(c)
		rt.mu.Unlock()
		if text, ok = c.again(); !ok {
			rt.mu.Lock()
			rt.dropCallLocked(c)
			rt.mu.Unlock()
		}
		return text, ok, nil
	}
	left := c.callers == 0 // All its clients have gone, so it ends soon and does nothing more.
	detach := func() bool { return true }
	if !left {
		detach = rt.attachLocked(ctx, c)
	}
	rt.mu.Unlock()
	defer detach()
	select {
	case <-ctx.Done():
		return "", true, ctx.Err()
	case <-limit:
		if required, _ := rt.WebApproval(); left && required { // It does not go on, so it is not late.
			return "", true, toolerr.New("This call did not run, because an earlier one that was given up is still ending. Send exactly the same call again.")
		}
		if rt.leaveLate(c, detach) {
			return LateText, true, nil
		}
		<-c.done
	case <-c.done:
	}
	rt.mu.Lock()
	rt.fetchedLocked(c)
	rt.mu.Unlock()
	switch {
	case left && c.err != nil: // When it was too late to give it up, its result is good.
		return "", false, nil
	case c.err != nil:
		return "", true, c.err
	}
	return joinNotes(c.text, joinedLine), true, nil
}

// leaveLate reports whether a client goes without the result, because its time is
// over. The work goes on, as if this client still waited, and the same call gets the
// result. A checkpoint can need any time, and it must not be cut. A client on this
// computer waits as long as it takes.
func (rt *Runtime) leaveLate(c *call, detach func() bool) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c.over || !rt.requireWeb {
		return false
	}
	c.late = detach() || c.late // Else the client has gone at this moment.
	return true
}

// fetchedLocked notes that a client gets the result of c. When it is the first one,
// because all others got LateText or have gone, the result is from now on only for a
// double, and nobody needs the result of another late call like it.
func (rt *Runtime) fetchedLocked(c *call) {
	if !c.over || !c.late && (!c.changes || c.callers > 0) {
		return
	}
	for _, same := range rt.waits.calls[c.key] {
		same.late = same.late && !same.over
	}
	c.late, c.ended, c.saw = false, wallClock(), rt.stepsLocked(c.key.owner)
	c.callers, c.double = max(c.callers, 1), c.ended.Add(soonTime)
}

// again is the answer for the same call after the run. A command that was stopped since
// then has none: Gemini wants a new run.
func (c *call) again() (text string, ok bool) {
	text = c.text
	if c.task != nil {
		if c.task.wasStopped() {
			return "", false
		}
		var ended bool
		if text, ended = c.task.progress(0); !ended {
			text = fmt.Sprintf("It still runs as a background task with task id: %s\n%s", c.task.ID, text)
		}
	}
	if !c.ran { // Without the owner.
		return joinNotes(text, fetchedLine), true
	}
	return joinNotes(text, fmt.Sprintf(againLine, int(wallClock().Sub(c.finished).Seconds()))), true
}

// leadLocked unlocks rt.mu and does the work of c, for all who follow it too.
func (rt *Runtime) leadLocked(ctx context.Context, c *call, limit <-chan time.Time, run func(context.Context) (string, error)) (string, error) {
	if rt.waits.calls == nil {
		rt.waits.calls = map[callKey][]*call{}
	}
	for _, list := range rt.waits.calls {
		for _, old := range slices.Clone(list) {
			if old.staleLocked() {
				rt.dropCallLocked(old)
			}
		}
	}
	rt.waits.calls[c.key] = append(rt.waits.calls[c.key], c)
	c.saw, c.ends = rt.stepsLocked(c.key.owner), rt.endsLocked(c.key.owner)
	c.changes, c.double = slices.Contains(changeTools, c.key.tool), wallClock().Add(soonTime)
	c.deadline = c.began.Add(time.Duration(rt.HoldMs) * time.Millisecond)
	work, cancel := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), callInContext{}, c))
	c.cancel = cancel
	detach := rt.attachLocked(ctx, c)
	rt.mu.Unlock()
	defer detach()
	go rt.work(work, c, run)
	select {
	case <-limit:
		if rt.leaveLate(c, detach) {
			return LateText, nil
		}
		<-c.done
	case <-c.done:
	}
	return c.text, c.err
}

// work does the work of c, and waits for the owner in between.
func (rt *Runtime) work(ctx context.Context, c *call, run func(context.Context) (string, error)) {
	var text string
	var err error
	defer func() {
		c.cancel()
		rt.mu.Lock()
		c.text, c.err, c.over, c.saw = text, err, true, rt.stepsLocked(c.key.owner)
		c.finished = wallClock()
		c.ended = c.finished
		if c.changes && c.callers == 0 { // Nobody has the result, so it waits for the same call.
			c.double = c.finished.Add(doubleTime)
		}
		keep := err == nil && (c.late || c.ran || c.changes)
		if err != nil && c.task != nil { // It started, and then its clients went. It still runs, so the same call does not start it again.
			keep = c.ran || c.join
		}
		if !keep || c.staleLocked() || rt.goneLocked(c) {
			rt.dropCallLocked(c)
		}
		rt.mu.Unlock()
		close(c.done)
	}()
	defer toolerr.Caught(c.key.tool, &err)
	for {
		start := time.Now()
		var needs *ownerNeeded
		if text, err = run(ctx); !errors.As(err, &needs) {
			if err == nil {
				rt.finishApproval(c)
			}
			return
		}
		var again bool
		if text, again, err = rt.awaitOwner(ctx, c, needs, time.Since(start)); !again {
			return
		}
	}
}

// finishApproval ends the approval that this call has waited for, also when the
// work did not need it any more: one approval is good for one run.
func (rt *Runtime) finishApproval(c *call) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c.approved != "" {
		delete(rt.approvals, c.approved)
		c.ran = true
	}
}

// noteRun tells the call in ctx that its work begins, and whether with the approval of
// the owner. task is nil when it is no command.
func (rt *Runtime) noteRun(ctx context.Context, task *Task, approved bool) {
	if c := callOf(ctx); c != nil {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		c.ran, c.task = c.ran || approved, task
	}
}

// leftOf is how long a command may take before it goes on in the background: a call
// has one time limit for everything.
func (c *call) leftOf(holdMs int) int {
	if c == nil {
		return holdMs
	}
	return min(holdMs, max(leastMs, int(time.Until(c.deadline).Milliseconds())))
}

// ownerNeeded refuses something that only the owner can allow. A call that cannot
// wait for him gets the text of refused.
type ownerNeeded struct {
	id        string
	refused   error
	undecided error // After a wait.
	waiting   error // Before the first wait. Nil: Gemini is not told.
	pressing  error // The same, when Gemini did not tell the owner.
}

func (e *ownerNeeded) Error() string { return e.refused.Error() }
func (e *ownerNeeded) Unwrap() error { return e.refused }

// awaitOwner decides what follows when c needs the owner: a refusal, or a wait and
// then the same work again. took is how long the work needed to find this out, and
// it needs that time once more after the decision. When the question came before the
// checkpoint, the time of the last one says what is still to come. But after a very slow
// one there is still a wait. When the next one is as slow, the call gets LateText.
func (rt *Runtime) awaitOwner(ctx context.Context, c *call, needs *ownerNeeded, took time.Duration) (text string, again bool, err error) {
	rt.mu.Lock()
	if rt.goneLocked(c) { // While it was on the way to the question.
		defer rt.mu.Unlock()
		delete(rt.approvals, needs.id)
		return "", false, ctx.Err()
	}
	if other := rt.sameCallLocked(c.key, false, c); other != nil {
		// It was faster, and one decision is for one run.
		if item := rt.approvals[needs.id]; !item.Approved && other.waitsFor != needs.id {
			delete(rt.approvals, needs.id) // This call made it after his decision.
		}
		c.asked = false // Else the other one could wait for this one too.
		text, ok, err := rt.followLocked(ctx, other, nil)
		if ok { // With the answer comes its task: when that is stopped, the answer is old.
			rt.mu.Lock()
			c.task = other.task
			rt.mu.Unlock()
		}
		return text, !ok, err
	}
	defer rt.mu.Unlock()
	if !rt.phonePage {
		return "", false, needs
	}
	if note := rt.noteLocked(needs); note != nil {
		return "", false, note
	}
	hold := time.Duration(rt.HoldMs) * time.Millisecond
	room := time.Until(c.deadline) - runTime - max(took, min(rt.waits.saved, hold/2), saveTime)
	if room <= 0 {
		return "", false, needs.undecided
	}
	c.asked, c.waitsFor = true, needs.id
	if s, ok := rt.waits.said[needs.id]; ok {
		s.waited = true
		rt.waits.said[needs.id] = s
	}
	defer func() { c.waitsFor = "" }()
	before := rt.rightsLocked()
	look := time.NewTicker(lookTime)
	defer look.Stop()
	timer := time.NewTimer(room)
	defer timer.Stop()
	for over := false; ; {
		item, open := rt.approvals[needs.id]
		no, denied := rt.waits.denied[needs.id]
		switch less := rt.lessLocked(c.key.tool, before); {
		case rt.stopping || rt.waits.ending:
			return "", false, errStopping()
		case ctx.Err() != nil:
			return "", false, ctx.Err()
		case less != nil:
			delete(rt.approvals, needs.id) // Else his approval would count when more is allowed again.
			return "", false, less
		case item.Approved:
			c.approved = needs.id
			return "", true, nil
		case denied:
			return "", false, no.denial()
		case !open, !rt.phonePage: // Its time was over, it made room for others, or he has no phone now.
			return "", true, nil
		case over:
			return "", false, needs.undecided
		}
		news := rt.newsLocked()
		rt.mu.Unlock()
		select {
		case <-news:
		case <-look.C:
			rt.lookForPhone()
		case <-timer.C:
			over = true
		case <-ctx.Done():
		}
		rt.mu.Lock()
	}
}

// lessLocked is why a call that began to wait with the rights before must not go on.
func (rt *Runtime) lessLocked(tool string, before rights) error {
	if err := rt.mayUseLocked(tool, nil); err != nil {
		return err
	}
	now := rt.rightsLocked()
	switch {
	case now.level == Look && before.level != Look:
		return rt.levelErrorLocked(tool, "what waited for the owner does not run")
	case now.level < before.level || before.beyond(now):
		return toolerr.Newf("%s did not run: the level or the role changed while it waited for the owner, and less is allowed now. Ask him how to go on.", tool)
	}
	return nil
}

func (rt *Runtime) newsLocked() <-chan struct{} {
	if rt.waits.news == nil {
		rt.waits.news = make(chan struct{})
	}
	return rt.waits.news
}

// wakeLocked lets every call that waits look again.
func (rt *Runtime) wakeLocked() {
	if rt.waits.news != nil {
		close(rt.waits.news)
		rt.waits.news = nil
	}
}

// endCalls ends the calls of a client whose connection has ended: also one that goes
// on after its client got LateText. Its requests, approvals and results go too, because
// nothing can run from them any more. The owner can still accept the draft of a role.
func (rt *Runtime) endCalls(owner string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.waits.ends == nil {
		rt.waits.ends = map[string]int{}
	}
	rt.waits.ends[owner]++
	for key, list := range rt.waits.calls {
		if owner != "" && key.owner != owner {
			continue
		}
		for _, c := range slices.Clone(list) {
			c.cancel()
			if c.over {
				rt.dropCallLocked(c)
			}
		}
	}
	of := func(_ string, item Approval) bool { return (owner == "" || item.owner == owner) && !item.IsDraft() }
	maps.DeleteFunc(rt.approvals, of)
	maps.DeleteFunc(rt.waits.denied, of)
}

// StopWaiting ends every wait for the owner. The server calls it when it begins to
// stop, because it first gives the open requests time to end by themselves.
func (rt *Runtime) StopWaiting() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.waits.ending = true
	rt.wakeLocked()
}

// OnLook sets a function that calls SetPhonePage with what is true now. A phone can
// go at any moment, because "gemfingers phone remove" is another program.
func (rt *Runtime) OnLook(look func()) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.waits.look = look
}

func (rt *Runtime) lookForPhone() {
	rt.mu.Lock()
	look := rt.waits.look
	rt.mu.Unlock()
	if look != nil {
		look()
	}
}

// OnRequest calls f after each new command or file change that waits for the owner
// while he can approve from the phone.
func (rt *Runtime) OnRequest(f func()) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.waits.onRequest = f
}

// denyLocked keeps a denial for a moment. Gemini sends a call twice, and the owner
// must not have to say no each time.
func (rt *Runtime) denyLocked(item Approval) {
	if rt.waits.denied == nil {
		rt.waits.denied = map[string]Approval{}
	}
	keep := keepTime
	if rt.comesLocked(item.ID) {
		keep = saidTime // Gemini is about to send the call that waits.
	}
	item.Expires = wallClock().Add(keep)
	rt.waits.denied[item.ID] = item
}

// denial is the answer when the owner has just denied exactly this.
func (rt *Runtime) denial(sessionID, kind, text string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	owner, _ := rt.scopeKeyLocked(sessionID)
	for _, item := range rt.waits.denied {
		if item.covers(owner, rt.Root(), kind, text) {
			return item.denial()
		}
	}
	return nil
}

func (a Approval) denial() error {
	what := "command"
	if a.Kind == KindFile {
		what = "change"
	}
	return toolerr.Newf("The owner denied this %s. Do not send it again unless the owner asks.", what)
}

// callWaitsLocked reports whether a client waits now for the decision about id.
func (rt *Runtime) callWaitsLocked(id string) bool {
	for _, list := range rt.waits.calls {
		if slices.ContainsFunc(list, func(c *call) bool { return c.waitsFor == id && c.callers > 0 }) {
			return true
		}
	}
	return false
}
