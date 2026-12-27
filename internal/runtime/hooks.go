package runtime

import (
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"gemfingers/internal/config"
	"gemfingers/internal/guard"
	"gemfingers/internal/toolerr"
)

// ChangeHooks lets other packages act around anything that can change files.
type ChangeHooks struct {
	// Before runs before a file tool or a command changes the workspace. An
	// error stops the change: without a checkpoint nothing may be changed.
	Before func(sessionID, reason string) error
	// Coming gets the text of a command, or of input for a running one, before Before
	// runs, and end is called after it. The text is not masked: it is not for a log.
	Coming func(command string) (end func())
	// After runs when a command has ended. A non-empty text is added to its result.
	After func(sessionID, command string) string
	// Uncovered says what a command can take away that the checkpoint from Before
	// cannot bring back, or "". Without this hook the owner is always asked.
	Uncovered func(guard.Loss) string
}

// SetChangeHooks registers the hooks. The zero value removes them.
func (rt *Runtime) SetChangeHooks(h ChangeHooks) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.hooks = h
}

// BeforeChange runs the Before hook, if there is one.
func (rt *Runtime) BeforeChange(sessionID, reason string) error {
	rt.mu.Lock()
	before := rt.hooks.Before
	rt.mu.Unlock()
	if before == nil {
		return nil
	}
	start := time.Now()
	err := before(sessionID, reason)
	rt.mu.Lock()
	rt.waits.saved = time.Since(start) // A call that waits for the owner keeps room for the next one.
	rt.mu.Unlock()
	return err
}

// beforeCommand is BeforeChange for the text of a command or of input.
func (rt *Runtime) beforeCommand(sessionID, reason, command string) error {
	rt.mu.Lock()
	coming := rt.hooks.Coming
	rt.mu.Unlock()
	if coming != nil {
		defer coming(command)()
	}
	return rt.BeforeChange(sessionID, reason)
}

// AfterCommand runs the After hook, if there is one.
func (rt *Runtime) AfterCommand(sessionID, command string) string {
	rt.mu.Lock()
	after := rt.hooks.After
	rt.mu.Unlock()
	if after == nil {
		return ""
	}
	return after(sessionID, command)
}

const maxBlockedHosts = 64

var configMu sync.Mutex

// LockConfig makes the caller the only one that changes config.json, until it
// calls unlock. Load the file after this call, or an older copy can remove a host
// that a click or "gemfingers allow" has just added.
func LockConfig() (unlock func(), err error) {
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return nil, err
	}
	configMu.Lock()
	// The terminal is another process, so a mutex is not enough. config.json itself
	// cannot be the lock, because each change puts a new file in its place.
	file, err := lockFile(config.Path()+".lock", true)
	if err != nil && !errors.Is(err, errors.ErrUnsupported) {
		configMu.Unlock()
		return nil, err
	}
	return func() {
		_ = file.Close() // Without file locks on this system, file is nil.
		configMu.Unlock()
	}, nil
}

// BlockedHost is an internet address that a command tried and did not get.
type BlockedHost struct {
	Host  string
	Tries int
	Last  time.Time
}

// NoteBlockedHost records a refused address so that the owner can allow it.
func (rt *Runtime) NoteBlockedHost(host string) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || len(host) > 253 {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for i := range rt.blockedHosts {
		if rt.blockedHosts[i].Host == host {
			rt.blockedHosts[i].Tries++
			rt.blockedHosts[i].Last = time.Now()
			return
		}
	}
	if len(rt.blockedHosts) >= maxBlockedHosts {
		rt.blockedHosts = rt.blockedHosts[1:]
	}
	rt.blockedHosts = append(rt.blockedHosts, BlockedHost{Host: host, Tries: 1, Last: time.Now()})
}

// BlockedHosts lists the refused addresses, oldest first.
func (rt *Runtime) BlockedHosts() []BlockedHost {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return slices.Clone(rt.blockedHosts)
}

// AllowHost lets commands reach host from now on and stores the choice. Only
// the owner may cause this call: the web console or the command line, never a tool.
//
// The file has what the owner decided, and the list in memory can be older. So
// only this host is added to the list in the file, and the server uses the
// result. The other settings in the file still need a new start.
func (rt *Runtime) AllowHost(host string) error {
	notSaved := func(err error) error {
		return toolerr.Newf("%s is still blocked, because %s cannot be changed: %v. Repair this file, then try again.", host, config.Path(), err)
	}
	unlock, err := LockConfig()
	if err != nil {
		return notSaved(err)
	}
	defer unlock()
	cfg, err := config.Load()
	if err != nil {
		return notSaved(err)
	}
	cfg.Policy.AllowHosts = append(cfg.Policy.AllowHosts, host)
	if cfg.Policy, err = cfg.Policy.Normalize(); err != nil {
		return toolerr.New(err.Error())
	}
	if _, err := config.Write(cfg); err != nil {
		return notSaved(err)
	}
	policy := rt.Policy()
	policy.AllowHosts = cfg.Policy.AllowHosts
	rt.SetPolicy(policy)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.blockedHosts = slices.DeleteFunc(rt.blockedHosts, func(b BlockedHost) bool { return b.Host == strings.ToLower(host) })
	return nil
}
