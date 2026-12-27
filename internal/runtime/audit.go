package runtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"gemfingers/internal/sharedfile"
)

const (
	approvalTTL       = 5 * time.Minute
	maxApprovals      = 128
	maxAuditFileBytes = 5 * 1024 * 1024
)

// Activity is one row on the audit page.
type Activity struct {
	At, SessionID, Tool, Args, Output string
	IsError                           bool
}

// The kinds of an approval.
const (
	KindCommand = "command" // One run of a destructive command.
	KindFile    = "file"    // A change of a file that starts programs. It is not good for a command.
	KindHost    = "host"    // An internet address that commands may reach from then on.
	KindRole    = "role"    // The text or the use of a role.
)

// Approval is something that waits for the owner, such as a destructive command.
// It is good for one use of exactly this text in this workspace, from any session
// of the client that asked. Text is what the owner decides about, and it is never
// redacted: he must see all of it. Command is the same text for KindCommand and KindFile.
type Approval struct {
	ID, SessionID, Command, Reason, Created string
	Kind, Text                              string
	Expires                                 time.Time
	Approved                                bool
	owner, workspace                        string
	draft                                   string // The name of the role that this is a draft of.
	brief                                   Brief
	falls                                   int // How often less was allowed, until the owner approved this.
}

// RequireWebApproval makes destructive commands wait for the audit page.
func (rt *Runtime) SetWebApproval(required bool, approvalURL string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.requireWeb = required
	rt.approvalURL = approvalURL
}

// WebApproval reports whether remote approval is required.
func (rt *Runtime) WebApproval() (bool, string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.requireWeb, rt.approvalURL
}

// SetAuditLog enables or disables appending JSONL audit records to path.
func (rt *Runtime) SetAuditLog(path string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.auditPath = strings.TrimSpace(path)
}

// Record appends an audit row for a call inside of another one: one of several
// files, or a call of a script.
func (rt *Runtime) Record(sessionID, tool, args, output string, isError bool) {
	rt.record(auditRecord{Session: sessionID, Tool: tool, Args: args, Output: output, IsError: isError})
}

// RecordClientCall appends the one row of a call that a client made. took and size
// belong to the whole answer, before anything is cut for the log.
func (rt *Runtime) RecordClientCall(sessionID, tool, args, output string, isError bool, took time.Duration, size int) {
	ms := float64(took.Microseconds()) / 1000
	rt.record(auditRecord{Session: sessionID, Tool: tool, Args: args, Output: output, IsError: isError, MS: &ms, Bytes: &size})
}

// record removes secrets before the text is cut, because the first half of a key
// would not be recognized. The client chooses the name of the tool too.
func (rt *Runtime) record(row auditRecord) {
	row.Tool = clip(rt.ForLog(row.Tool), 100)
	row.Args = clip(rt.ForLog(row.Args), 500)
	row.Output = clip(rt.ForLog(row.Output), 1500)
	rt.mu.Lock()
	rt.activity = append(rt.activity, Activity{
		At: time.Now().Format("15:04:05"), SessionID: row.Session, Tool: row.Tool,
		Args: row.Args, Output: row.Output, IsError: row.IsError,
	})
	if len(rt.activity) > 200 {
		rt.activity = rt.activity[len(rt.activity)-200:]
	}
	auditPath := rt.auditPath
	rt.mu.Unlock()
	if auditPath != "" {
		rt.appendAuditLine(auditPath, row)
	}
}

type auditRecord struct {
	TS      string `json:"ts"`
	Session string `json:"session"`
	Tool    string `json:"tool"`
	Args    string `json:"args"`
	Output  string `json:"output"`
	IsError bool   `json:"isError"`
	// Only the row of a client call has these two. So nothing counts twice.
	MS    *float64 `json:"ms,omitempty"`
	Bytes *int     `json:"bytes,omitempty"`
}

func (rt *Runtime) appendAuditLine(path string, row auditRecord) {
	row.TS = time.Now().Format("2006-01-02T15:04:05.000Z07:00")
	line, err := json.Marshal(row)
	if err != nil {
		return
	}
	line = append(line, '\n')
	rt.auditFileMu.Lock()
	defer rt.auditFileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() >= maxAuditFileBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := sharedfile.Open(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(line)
	_ = f.Close()
}

// Activity returns the newest calls last.
func (rt *Runtime) Activity() []Activity {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]Activity, len(rt.activity))
	copy(out, rt.activity)
	return out
}

func (a Approval) covers(owner, workspace, kind, text string) bool {
	return a.owner == owner && a.workspace == workspace && a.Kind == kind && a.Text == text
}

// RequestApproval stores a command the owner must approve.
func (rt *Runtime) RequestApproval(sessionID, command, reason string) Approval {
	return rt.RequestKind(sessionID, KindCommand, command, reason)
}

// RequestKind stores a text that the owner must approve. A request that is still
// waiting is used again and gets the full time and the new reason. When the reason is
// another one, a tap on the old one does not count any more.
func (rt *Runtime) RequestKind(sessionID, kind, text, reason string) Approval {
	item, _ := rt.request(context.Background(), sessionID, kind, text, reason)
	return item
}

// request is RequestKind for the call in ctx, or for a script of it. When its connection
// has ended, nobody can use the answer of the owner, so he is not asked.
func (rt *Runtime) request(ctx context.Context, sessionID, kind, text, reason string) (Approval, error) {
	rt.lookForPhone()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.goneLocked(callFor(ctx)) {
		return Approval{}, context.Canceled
	}
	rt.pruneApprovalsLocked()
	owner, _ := rt.scopeKeyLocked(sessionID)
	workspace := rt.Root()
	expires := wallClock().Add(rt.waitTimeLocked())
	for key, item := range rt.approvals {
		if !item.Approved && item.covers(owner, workspace, kind, text) {
			item.Expires, item.Reason = expires, reason
			rt.approvals[key] = item
			return item, nil
		}
	}
	item := Approval{
		ID: secret(9), SessionID: sessionID, Kind: kind, Text: text, Reason: reason,
		Created: time.Now().Format("15:04:05"), Expires: expires,
		owner: owner, workspace: workspace, brief: rt.briefFor(text),
	}
	if kind == KindCommand || kind == KindFile {
		item.Command = text
		if rt.phonePage && rt.waits.onRequest != nil {
			go rt.waits.onRequest()
		}
	}
	if rt.approvals == nil {
		rt.approvals = map[string]Approval{}
	}
	for len(rt.approvals) >= maxApprovals {
		var oldestKey string
		var oldestExp time.Time
		for key, existing := range rt.approvals {
			if oldestKey == "" || existing.Expires.Before(oldestExp) {
				oldestKey = key
				oldestExp = existing.Expires
			}
		}
		if oldestKey == "" {
			break
		}
		delete(rt.approvals, oldestKey)
	}
	rt.approvals[item.ID] = item
	return item, nil
}

// ConsumeApproval uses up the owner's approval of this command, if there is one.
func (rt *Runtime) ConsumeApproval(sessionID, command string) (Approval, bool) {
	return rt.ConsumeKind(sessionID, KindCommand, command)
}

// ConsumeKind uses up the owner's approval of this text, if there is one.
func (rt *Runtime) ConsumeKind(sessionID, kind, text string) (Approval, bool) {
	return rt.useApproval(context.Background(), sessionID, kind, text, "")
}

// useApproval is ConsumeKind for the call in ctx. From the same moment on, the same
// call belongs to this one and does not ask the owner again. With a reason, only an
// approval counts for which he read this reason; another one is over.
func (rt *Runtime) useApproval(ctx context.Context, sessionID, kind, text, reason string) (Approval, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	owner, _ := rt.scopeKeyLocked(sessionID)
	workspace := rt.Root()
	for key, item := range rt.approvals {
		if item.Approved && item.covers(owner, workspace, kind, text) {
			delete(rt.approvals, key)
			if reason != "" && reason != item.Reason {
				return Approval{}, false
			}
			if c := callOf(ctx); c != nil {
				c.asked = true
			}
			return item, true
		}
	}
	return Approval{}, false
}

// returnApproval puts back an approval whose command did not start.
func (rt *Runtime) returnApproval(item Approval) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if item.Approved {
		rt.approvals[item.ID] = item
	}
}

// giveBack is returnApproval for the command of the call in ctx. When its connection
// has ended, or less was allowed since then, his approval is over.
func (rt *Runtime) giveBack(ctx context.Context, item Approval, tool string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if item.Approved && !rt.fellLocked(item) && !rt.goneLocked(callFor(ctx)) && rt.mayUseLocked(tool, nil) == nil {
		rt.approvals[item.ID] = item
	}
}

// fell reports whether less was allowed after the owner approved item, also when more
// is allowed again now.
func (rt *Runtime) fell(item Approval) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.fellLocked(item)
}

func (rt *Runtime) fellLocked(item Approval) bool {
	return item.Approved && item.falls != rt.waits.falls && (item.Kind == KindCommand || item.Kind == KindFile)
}

// PendingApprovals lists what is still waiting.
func (rt *Runtime) PendingApprovals() []Approval {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	var out []Approval
	for _, item := range rt.approvals {
		if !item.Approved {
			out = append(out, item)
		}
	}
	return out
}

// DecideApproval approves or deletes a request. Decide does the same and says why
// it did not work.
func (rt *Runtime) DecideApproval(id string, approve bool) bool {
	_, err := rt.Decide(id, approve)
	return err == nil
}

func (rt *Runtime) decideRequest(id string, read *string, approve bool) (waits bool, err error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	item, ok := rt.approvals[id]
	if !ok {
		return false, ErrRequestGone
	}
	if read != nil && *read != item.Reason {
		return false, ErrRequestChanged
	}
	if approve {
		item.Approved, item.falls = true, rt.waits.falls
		item.Expires = wallClock().Add(approvalTTL)
		rt.approvals[id] = item
	} else {
		delete(rt.approvals, id)
		if item.Kind == KindCommand || item.Kind == KindFile {
			rt.denyLocked(item)
		}
	}
	rt.wakeLocked()
	return rt.callWaitsLocked(id) || rt.comesLocked(id), nil
}

// pruneApprovalsLocked drops what is over: by its time, or because less was allowed
// after the owner approved a command or a file change. A click for a role stays,
// because the change of the role can still fail and give it back.
func (rt *Runtime) pruneApprovalsLocked() {
	rt.levelTimeLocked()
	now := wallClock()
	for key, item := range rt.approvals {
		if rt.fellLocked(item) || item.Expires.Before(now) {
			delete(rt.approvals, key)
		}
	}
	for key, item := range rt.waits.denied {
		if item.Expires.Before(now) {
			delete(rt.waits.denied, key)
		}
	}
}

func clip(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
