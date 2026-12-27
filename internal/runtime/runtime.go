// Package runtime holds workspace checks, session claims, and background commands.
package runtime

import (
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/guard"
	"gemfingers/internal/netproxy"
	"gemfingers/internal/pathid"
	"gemfingers/internal/toolerr"
)

const (
	sessionIdle = 2 * time.Hour
	maxNotices  = 50
)

// Runtime is the process-wide tool state for one workspace.
type Runtime struct {
	HoldMs    int
	Workspace string

	mu                 sync.Mutex
	sessions           map[string]*Session
	clients            map[string]*client
	procs              *procWatch
	stopping           bool
	starting           sync.WaitGroup // commands between nextTask and remember
	locks              map[string]*pathLock
	requireWeb         bool
	approvalURL        string
	phonePage          bool // The owner can approve from the phone.
	onLevel            func()
	yolo               bool
	sandboxEnabled     bool
	sandboxHideSecrets bool
	sandboxRO          []string
	activity           []Activity
	approvals          map[string]Approval
	closers            []func()
	auditPath          string
	auditFileMu        sync.Mutex
	claimOwnerLookup   func(token string) string
	policy             config.Policy
	hooks              ChangeHooks
	hide               atomic.Pointer[HideFunc]
	outputs            outStore
	blockedHosts       []BlockedHost
	planMu             sync.Mutex // For the file with the plan.
	levels             levels
	roles              roles
	waits              waits
	projects           Projects
	stepsMu            sync.Mutex
	steps              []*Step
	pusher             Pusher // Nil: no push by the server.

	sandboxMu   sync.Mutex
	dirs        *sandboxDirs
	proxy       *netproxy.Proxy
	commandPIDs map[int]struct{}
}

// Session is one MCP connection. A path it writes is claimed against other
// sessions, unless those sessions belong to the same OAuth client.
type Session struct {
	ID       string
	claims   map[string]string // canonical paths, by pathKey
	owner    string
	watched  bool // ReleaseOnClose waits for its end
	closed   bool
	lastSeen time.Time
}

// client is what all sessions of one claim owner share. Gemini opens a new
// session for each batch of calls, so none of this may belong to a session.
// Without OAuth every session is its own client.
type client struct {
	owner    string
	tasks    map[string]*Task
	lastTask int
	did      steps
	notices  []notice
	memory   map[string]MemoryEntry
	pace     pace
}

type pathLock struct {
	mu   sync.Mutex
	refs int
}

type notice struct {
	taskID string
	text   string
}

// New returns a runtime for workspace. holdMs is how long a non-daemon command may block.
func New(holdMs int, workspace string) *Runtime {
	if holdMs <= 0 {
		holdMs = 45_000
	}
	rt := &Runtime{
		HoldMs:             holdMs,
		Workspace:          workspace,
		sessions:           make(map[string]*Session),
		clients:            make(map[string]*client),
		procs:              newProcWatch(),
		locks:              make(map[string]*pathLock),
		yolo:               os.Getenv("GEMFINGERS_YOLO") == "1",
		sandboxEnabled:     sandboxAvailable(),
		sandboxHideSecrets: os.Getenv("GEMFINGERS_SANDBOX_HIDE_SECRETS") == "1",
		levels:             newLevels(),
	}
	rt.procs.tick = func() { rt.Level() }
	return rt
}

// Yolo reports whether YOLO mode (no approval step in this server) is active.
func (rt *Runtime) Yolo() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.yolo
}

// SetYolo enables or disables YOLO mode while preserving OS sandboxing and workspace limits.
func (rt *Runtime) SetYolo(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.yolo = enabled
}

// SandboxActive reports whether OS-level command sandboxing (e.g. macOS Seatbelt) is enabled.
func (rt *Runtime) SandboxActive() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxEnabled
}

// CheckSandbox returns an error if this platform has a sandbox that does not
// work and the owner did not turn it off. Without this check, the server would
// start and give commands the access that the owner has.
func CheckSandbox() error {
	if !platformHasSandbox || os.Getenv("GEMFINGERS_NO_SANDBOX") == "1" || sandboxAvailable() {
		return nil
	}
	return errors.New(noSandboxHelp)
}

const noSandboxHelp = `The sandbox for commands does not work on this computer, so the server does not start.
On Linux, install bubblewrap (bwrap). On macOS, look at: sandbox-exec -p '(version 1)(allow default)' /bin/sh -c true
It also fails when you start the server from a program that has its own sandbox.
To start without a sandbox, add --no-sandbox. Commands can then read and change all your files.`

// SetSandbox enables or disables OS-level command sandboxing when supported on this platform.
func (rt *Runtime) SetSandbox(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxEnabled = enabled && sandboxAvailable()
}

// HomeHidden reports whether sandboxed commands cannot read the home folder. This
// is the default.
func (rt *Runtime) HomeHidden() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxHideSecrets || !rt.policy.ShowHome
}

// SandboxHideSecrets reports whether the owner asked for a hidden home folder
// with the old --sandbox-hide-secrets flag.
func (rt *Runtime) SandboxHideSecrets() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxHideSecrets
}

// SetSandboxHideSecrets hides the home folder from later commands even when the
// policy shows it. The old --sandbox-hide-secrets flag sets this.
func (rt *Runtime) SetSandboxHideSecrets(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxHideSecrets = enabled
}

// SandboxMode returns the active sandbox backend name ("seatbelt" or "none").
func (rt *Runtime) SandboxMode() string {
	if rt.SandboxActive() {
		return sandboxName()
	}
	return "none"
}

func (rt *Runtime) auditDeniedPaths() []string {
	rt.mu.Lock()
	p := rt.auditPath
	rt.mu.Unlock()
	if p == "" {
		return nil
	}
	return []string{p, p + ".1"}
}

// SetSandboxReadOnly replaces the list of extra host paths mounted or allowed read-only inside the sandbox.
func (rt *Runtime) SetSandboxReadOnly(paths []string) {
	norm := normalizeReadOnlyPaths(paths)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxRO = norm
}

// SandboxReadOnly returns a copy of extra read-only host paths configured for the sandbox.
func (rt *Runtime) SandboxReadOnly() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]string, len(rt.sandboxRO))
	copy(out, rt.sandboxRO)
	return out
}

// SetPolicy replaces what commands may reach. It applies to later commands.
func (rt *Runtime) SetPolicy(p config.Policy) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.policy = p.Clone()
}

// Policy returns what commands may reach.
func (rt *Runtime) Policy() config.Policy {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.policy.Clone()
}

// OnClose registers a callback invoked when KillAll shuts down the runtime.
func (rt *Runtime) OnClose(fn func()) {
	if fn == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.closers = append(rt.closers, fn)
}

// Root is the canonical workspace directory file tools are confined to.
func (rt *Runtime) Root() string {
	return Canonical(rt.Workspace)
}

// Session returns the session for an MCP session id, creating it when needed.
// owner, when non-empty, names the authenticated OAuth client behind the
// request. Sessions with the same owner share write claims. An empty owner
// leaves claims on this session alone, which is how local and stdio behave.
func (rt *Runtime) Session(id string, owner ...string) *Session {
	if id == "" {
		id = "stateless"
	}
	now := wallClock()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.dropIdle(now, id)
	found := rt.sessions[id]
	if found == nil {
		found = &Session{
			ID:     id,
			claims: make(map[string]string),
		}
		rt.sessions[id] = found
	}
	if len(owner) > 0 {
		if name := strings.TrimSpace(owner[0]); name != "" && name != found.owner {
			found.owner = name
		}
	}
	found.lastSeen = now
	return found
}

// SetClaimOwnerLookup registers how an OAuth access token maps to a claim owner.
// The HTTP server sets this. Local and stdio leave it unset, so claims stay per session.
func (rt *Runtime) SetClaimOwnerLookup(fn func(token string) string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.claimOwnerLookup = fn
}

// ClaimOwnerForToken returns the OAuth claim owner for a bearer token.
// It is empty when the token is not an OAuth access token, including static
// bearer tokens and requests with no lookup registered.
func (rt *Runtime) ClaimOwnerForToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" || rt == nil {
		return ""
	}
	rt.mu.Lock()
	fn := rt.claimOwnerLookup
	rt.mu.Unlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn(token))
}

// ClaimOwner is who a write claim belongs to.
// An OAuth client owner is returned as stored. A missing owner is namespaced
// by session id so it cannot match a client owner or another session.
func (s *Session) ClaimOwner() string {
	if s == nil {
		return ""
	}
	if s.owner != "" {
		return s.owner
	}
	return "session:" + s.ID
}

// SessionScope returns the state/claim scope key for sessionID ("client:<id>"
// for OAuth sessions, or "session:<id>" for local, stdio, and static-bearer sessions).
func (rt *Runtime) SessionScope(sessionID string) string {
	if rt == nil {
		if sessionID == "" {
			sessionID = "stateless"
		}
		return "session:" + sessionID
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	scope, _ := rt.scopeKeyLocked(sessionID)
	return scope
}

// ReleaseOnClose gives up the claims of a session when wait returns, which is
// when its connection ends. Only the first call for a session has an effect.
func (rt *Runtime) ReleaseOnClose(id string, wait func() error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[id]
	if session == nil || session.watched {
		return
	}
	session.watched = true
	go func() {
		_ = wait()
		rt.mu.Lock()
		defer rt.mu.Unlock()
		// The session stays known until it is idle, because a script that it
		// started can still run. It cannot claim new paths.
		session.closed = true
		clear(session.claims)
	}()
}

// dropIdle forgets sessions without a call for two hours, and with them their
// claims. What an OAuth client shares stays, so a new session finds it.
func (rt *Runtime) dropIdle(now time.Time, keep string) {
	for id, session := range rt.sessions {
		if id != keep && now.Sub(session.lastSeen) > sessionIdle {
			delete(rt.sessions, id)
			rt.dropOrphanLocked("session:" + id)
		}
	}
}

// dropOrphanLocked forgets a client without OAuth when its session is gone,
// because nobody can reach it again. It stays while a command runs, so that the
// web console can still stop that command.
func (rt *Runtime) dropOrphanLocked(owner string) {
	id, local := strings.CutPrefix(owner, "session:")
	c := rt.clients[owner]
	if !local || c == nil || rt.sessions[id] != nil {
		return
	}
	for _, task := range c.tasks {
		if !task.finished() {
			return
		}
	}
	for _, task := range c.tasks {
		task.full.drop()
	}
	delete(rt.clients, owner)
}

// clientLocked returns what the sessions of owner share, creating it when needed.
func (rt *Runtime) clientLocked(owner string) *client {
	c := rt.clients[owner]
	if c == nil {
		c = &client{owner: owner, tasks: make(map[string]*Task), memory: make(map[string]MemoryEntry)}
		rt.clients[owner] = c
	}
	return c
}

// wallClock is the time without the monotonic part. That part stands still while
// the Mac sleeps, so an approval would be good for longer than it should be.
func wallClock() time.Time { return time.Now().Round(0) }

// Allowed reports whether path is inside the workspace and not sensitive.
func (rt *Runtime) Allowed(path string) bool {
	_, err := rt.EnsureAllowed(path)
	return err == nil
}

// EnsureAllowed returns the canonical path or a tool error.
func (rt *Runtime) EnsureAllowed(path string) (string, error) {
	if err := rt.workspaceProblem(); err != nil {
		return "", err
	}
	cleaned := Canonical(path)
	if guard.IsSensitive(cleaned) || guard.IsSensitive(path) {
		return "", toolerr.Newf("Access to sensitive path %s is denied", path)
	}
	root := rt.Root()
	if !SamePath(cleaned, root) && !Within(cleaned, root) {
		return "", toolerr.Newf("Path %s is outside the configured workspace (%s)", path, root)
	}
	return cleaned, nil
}

// workspaceProblem refuses a workspace that would expose the whole home folder
// or a folder with credentials. The command line checks this too; this check
// covers every other way to build a Runtime.
func (rt *Runtime) workspaceProblem() error {
	if err := config.CheckWorkspace(rt.Workspace); err != nil {
		return toolerr.New(err.Error())
	}
	if guard.IsSensitive(rt.Workspace) {
		return toolerr.Newf("The workspace %s holds credentials. Choose a project folder.", rt.Workspace)
	}
	return nil
}

// WithPath runs fn while holding the lock for a canonical path.
func (rt *Runtime) WithPath(path string, fn func() error) error {
	key := pathKey(path)
	rt.mu.Lock()
	lk := rt.locks[key]
	if lk == nil {
		lk = &pathLock{}
		rt.locks[key] = lk
	}
	lk.refs++
	rt.mu.Unlock()
	lk.mu.Lock()
	defer func() {
		lk.mu.Unlock()
		rt.mu.Lock()
		lk.refs--
		if lk.refs == 0 && rt.locks[key] == lk {
			delete(rt.locks, key)
		}
		rt.mu.Unlock()
	}()
	return fn()
}

// EnsureClaim records path for this session, or refuses it when another session owns it or a parent or child.
// Sessions of the same OAuth client do not conflict. Sessions with no owner stay isolated from each other.
func (rt *Runtime) EnsureClaim(session *Session, path string) error {
	target := Canonical(path)
	info, _ := os.Stat(target) // nil for a new file
	rt.mu.Lock()
	defer rt.mu.Unlock()
	owner := session.ClaimOwner()
	for _, other := range rt.sessions {
		if other.ID == session.ID || other.ClaimOwner() == owner {
			continue
		}
		for _, claimed := range other.claims {
			if pathid.MaybeSame(target, claimed) || pathid.MaybeWithin(target, claimed) || pathid.MaybeWithin(claimed, target) || isLinked(info, claimed) {
				return toolerr.Newf(
					"%s is claimed by another Gemini session (%s). Work in a different directory, or wait until that session finishes.",
					path, other.ID,
				)
			}
		}
	}
	if !session.closed {
		session.claims[pathKey(target)] = target
	}
	return nil
}

// isLinked reports whether path is another name (a hard link) of the file info.
// It looks at the disk each time, because a save can give a file a new inode.
func isLinked(info os.FileInfo, path string) bool {
	if info == nil {
		return false
	}
	other, err := os.Stat(path)
	return err == nil && os.SameFile(info, other)
}

// TakeNotices returns pending background-task notices of the client once.
// A notice for skipTask is dropped because the caller is already returning that task.
func (rt *Runtime) TakeNotices(sessionID, skipTask string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	owner, _ := rt.scopeKeyLocked(sessionID)
	c := rt.clients[owner]
	if c == nil {
		return ""
	}
	skip := c.find(skipTask)
	var lines []string
	for _, item := range c.notices {
		if skip == nil || item.taskID != skip.ID {
			lines = append(lines, item.text)
		}
	}
	c.notices = nil
	if len(lines) == 0 {
		return ""
	}
	return "\n\n" + strings.Join(lines, "\n\n")
}

func (c *client) addNotice(taskID, text string) {
	c.notices = append(c.notices, notice{taskID: taskID, text: text})
	c.notices = c.notices[max(0, len(c.notices)-maxNotices):]
}
