package runtime

import (
	"cmp"
	"errors"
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
// a call of Gemini waits for this answer and goes on by itself.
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
	return &ownerNeeded{
		id:        id,
		refused:   toolerr.Newf("%s Ask the owner to %s. Then send exactly the same %s again within 5 minutes.%s", refused, how, call, end),
		undecided: toolerr.Newf("The owner has not decided yet about %s. Tell him in one sentence what it is for. Tell him to %s, and then to write \"go on\". Then send exactly the same %s again.", what, how, call),
	}
}

// SetApproveInApp says whether the owner can also approve in the app on this computer.
func (rt *Runtime) SetApproveInApp(on bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.waits.app = on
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
