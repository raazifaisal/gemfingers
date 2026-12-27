package runtime

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"gemfingers/internal/toolerr"
)

// phoneWait is how long a request waits while the approval page for the phone is
// on: the owner is not at the desk and must first take the phone.
const phoneWait = 30 * time.Minute

// ErrRequestGone means that nothing with this ID waits any more.
var ErrRequestGone = errors.New("This request has expired. Ask Gemini to send it again.")

// ErrRequestChanged means that the reason is not the one that the owner has read.
var ErrRequestChanged = errors.New("The reason of this request has changed. Load the page again and read it.")

const hostRequest = "host:" // Starts the ID of a host. The other IDs have no colon.

// SetPhonePage says whether the owner can approve from the phone now: the page is on,
// and it knows a phone.
func (rt *Runtime) SetPhonePage(on bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.phonePage != on {
		rt.phonePage = on
		rt.wakeLocked()
	}
}

// waitTimeLocked is how long a new request waits for the owner.
func (rt *Runtime) waitTimeLocked() time.Duration {
	if rt.phonePage {
		return phoneWait
	}
	return approvalTTL
}

// Waiting lists everything that the owner can decide now: first the requests,
// then the blocked hosts, each with the newest first. The hosts are not in the
// table of requests, because a command can try many of them, and they must not
// push out a request.
func (rt *Runtime) Waiting() []Approval {
	list := rt.PendingApprovals()
	slices.SortFunc(list, func(a, b Approval) int {
		return cmp.Or(b.Expires.Compare(a.Expires), strings.Compare(a.ID, b.ID))
	})
	for _, blocked := range slices.Backward(rt.BlockedHosts()) {
		list = append(list, Approval{ID: hostRequest + blocked.Host, Kind: KindHost, Text: blocked.Host})
	}
	return list
}

// Decide does what the owner chose about one thing in Waiting. waits is true when
// a call of Gemini waits for this answer and goes on by itself, or comes in a moment.
func (rt *Runtime) Decide(id string, approve bool) (waits bool, err error) {
	return rt.decide(id, nil, approve)
}

// DecideRead is Decide for a page that showed the owner this reason. A request keeps its
// ID when it gets a new reason, so with another one nothing is decided: ErrRequestChanged.
func (rt *Runtime) DecideRead(id, reason string, approve bool) (waits bool, err error) {
	return rt.decide(id, &reason, approve)
}

func (rt *Runtime) decide(id string, read *string, approve bool) (waits bool, err error) {
	if host, ok := strings.CutPrefix(id, hostRequest); ok {
		return false, rt.decideHost(host, approve)
	}
	if approve {
		rt.mu.Lock()
		item := rt.approvals[id]
		rt.mu.Unlock()
		if item.IsDraft() { // Accepted as it is. The console also lets the owner correct it.
			return false, rt.AcceptRole(id, item.Text)
		}
	}
	return rt.decideRequest(id, read, approve)
}

func (rt *Runtime) decideHost(host string, approve bool) error {
	switch {
	case !slices.ContainsFunc(rt.BlockedHosts(), func(b BlockedHost) bool { return b.Host == host }):
		return ErrRequestGone
	case approve:
		return rt.AllowHost(host)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.blockedHosts = slices.DeleteFunc(rt.blockedHosts, func(b BlockedHost) bool { return b.Host == host })
	return nil
}

// needsOwner is the error for something that waits for the owner as the request id.
// call is what Gemini sends again. what and refused name the thing, and end comes
// after everything else.
func (rt *Runtime) needsOwner(id, where, call, what, refused, end string) error {
	how := rt.howToApprove(id, where)
	if rt.saysWaiting() {
		return &ownerNeeded{
			id:        id,
			refused:   toolerr.Newf(refusedText, refused, how, call, end),
			waiting:   &waitingNote{fmt.Sprintf(waitingText, call)},
			pressing:  &waitingNote{fmt.Sprintf(pressingText, call)},
			undecided: toolerr.Newf(undecidedText, what, how, call),
		}
	}
	return &ownerNeeded{
		id:        id,
		refused:   toolerr.Newf("%s Ask the owner to %s. Then send exactly the same %s again within 5 minutes.%s", refused, how, call, end),
		undecided: toolerr.Newf("The owner has not decided yet about %s. Tell him in one sentence what it is for. Tell him to %s, and then to write \"go on\". Then send exactly the same %s again.", what, how, call),
	}
}

// waitingLine is how the line in the chat looks: first what Gemini wants to do, and then
// what for, in the words of its task.
const waitingLine = `"⏳ **Waiting for your approval:** WHAT. **For:** WHY." WHAT is what you want to do, in a few plain words. WHY is what that is good for in this task. Example: "⏳ **Waiting for your approval:** push 2 commits to GitHub. **For:** the export fix, which is done and tested."`

// waitingText is the first answer to a call that needs the owner. While a call waits,
// Gemini writes nothing, so he would see nothing in the chat for half a minute.
const waitingText = `[GemFingers] This %[1]s waits for the owner, and he does not know that yet. He sees only what you write in the chat. So your next output must begin with text and not with a tool call. Write a blank line, and then this line: ` + waitingLine + `
Then, in the same output, send exactly the same %[1]s again. That call waits for his decision and gives you the result.`

// pressingText is for Gemini when it has sent the call again without that line. It did so
// 1.3 seconds after the answer. It gets this once, and then the call waits in every case.
const pressingText = `[GemFingers] The same %[1]s came again at once, so the owner has probably read nothing from you. It still waits, and he must know what for. Now begin with text and not with a tool call. Write a blank line, and then this line: ` + waitingLine + `
Then send exactly the same %[1]s again. This time it waits for his decision.`

// refusedText is for a call that cannot wait.
const refusedText = `%s Write a blank line, and then this line: ` + waitingLine + ` Ask the owner to %s, and then to write "go on". Then send exactly the same %s again within 5 minutes.%s`

// undecidedText is for a call that has waited long enough.
const undecidedText = `The owner has not decided yet about %s. Write a blank line, and then this line: ` + waitingLine + ` Tell him to %s, and then to write "go on". Then send exactly the same %s again.`

// waitingNote is waitingText on its way through a call. It is an answer and no error, but
// the call did not run, so nothing may keep it as a result.
type waitingNote struct{ text string }

func (w *waitingNote) Error() string { return w.text }

// SayWaiting lets Gemini write in the chat that a request waits, before a call waits for
// it. app says that the owner can also approve in the app on this computer.
func (rt *Runtime) SayWaiting(app bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.waits.says, rt.waits.app = true, app
}

func (rt *Runtime) saysWaiting() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.waits.says
}

// said is when Gemini heard that a request waits, whether it heard that twice, and
// whether a call has waited since then.
type said struct {
	at            time.Time
	twice, waited bool
}

// comesLocked reports whether Gemini is about to send the call that waits for id: it has
// heard of the request a moment ago, and now writes that in the chat.
func (rt *Runtime) comesLocked(id string) bool {
	s, ok := rt.waits.said[id]
	return ok && !s.waited && time.Since(s.at) < saidTime
}

// noteLocked is what Gemini must hear about a request before a call waits for it, or nil.
// The double of a call, which Gemini sends at the same moment, gets the same note.
func (rt *Runtime) noteLocked(needs *ownerNeeded) error {
	if needs.waiting == nil || rt.approvals[needs.id].Approved {
		return nil
	}
	maps.DeleteFunc(rt.waits.said, func(old string, _ said) bool { _, open := rt.approvals[old]; return !open })
	if rt.waits.said == nil {
		rt.waits.said = map[string]said{}
	}
	s, known := rt.waits.said[needs.id]
	age := time.Since(s.at)
	switch {
	case !known:
		rt.waits.said[needs.id] = said{at: time.Now()}
		return needs.waiting
	case s.waited:
		return nil
	case !s.twice && age < soonTime:
		return needs.waiting
	case !s.twice && age < lineTime:
		rt.waits.said[needs.id] = said{at: time.Now(), twice: true}
		return needs.pressing
	case s.twice && age < soonTime:
		return needs.pressing
	}
	return nil
}

// howToApprove tells Gemini what to ask of the owner.
func (rt *Runtime) howToApprove(id, where string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.phonePage || rt.waits.app {
		return "approve request " + id + " " + rt.pagesLocked(where)
	}
	return "press Approve once for request " + id + " " + rt.pagesLocked(where)
}

// pagesLocked never holds the address of the approval page: the owner must open
// his own bookmark, because a link in a chat could lead to a false page.
func (rt *Runtime) pagesLocked(where string) string {
	app := ""
	if rt.waits.app {
		app = "in the GemFingers app, "
	}
	if rt.phonePage {
		return app + "on the approval page (saved on the owner's phone) or at " + where
	}
	if app != "" {
		app = "in the GemFingers app or "
	}
	return app + "on the audit page (" + where + ")"
}
